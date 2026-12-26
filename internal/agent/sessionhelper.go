package agent

import (
	"errors"
	"image"
	"io"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/icarrr/proctornode/internal/helperipc"
	"github.com/icarrr/proctornode/internal/platform"
	"github.com/icarrr/proctornode/internal/policy"
	"github.com/icarrr/proctornode/internal/protocol"
	"github.com/icarrr/proctornode/internal/remote"
)

// RunSessionHelper is the main loop of `proctornode-agent session-helper`,
// started by the service inside the user's session. It obeys the service
// over stdin/stdout and exits (unlocking, hiding the banner, stopping
// capture) when stdin closes, so a dead service never leaves state behind.
func RunSessionHelper(in io.Reader, out io.Writer, d platform.Desktop, user string) error {
	w := helperipc.NewWriter(out)
	r := helperipc.NewReader(in)
	st := &streamer{d: d, w: w}
	defer d.Close()
	defer d.Banner("")
	defer d.Unlock()
	defer st.stop()
	bn := &banner{d: d}
	defer bn.stop() // before Close: no timer may touch a closed desktop
	stopSites := func() {}
	defer func() { stopSites() }()

	if err := w.JSON(helperipc.THello, helperipc.Hello{Caps: d.Caps(), User: user, PID: os.Getpid()}); err != nil {
		return err
	}
	for {
		f, err := r.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		switch f.Type {
		case helperipc.TLock:
			var req helperipc.LockRequest
			if err := f.Decode(&req); err != nil {
				continue
			}
			var opErr error
			if req.Locked {
				opErr = d.Lock(req.Message)
			} else {
				opErr = d.Unlock()
			}
			ls := helperipc.LockState{Locked: req.Locked && opErr == nil}
			if opErr != nil {
				ls.Error = opErr.Error()
			}
			w.JSON(helperipc.TLockState, ls)

		case helperipc.TScreenStart:
			var p helperipc.ScreenRequest
			if f.Decode(&p) == nil {
				st.start(p)
			}
		case helperipc.TScreenStop:
			st.stop()
		case helperipc.TKeyframe:
			st.keyframe.Store(true)

		case helperipc.TInput:
			var ev protocol.InputEvent
			if f.Decode(&ev) == nil {
				if err := d.Inject(ev); err != nil {
					w.JSON(helperipc.TLog, helperipc.LogLine{Level: "debug", Msg: "inject: " + err.Error()})
				}
			}
		case helperipc.TRemoteBegin:
			var p helperipc.RemoteRequest
			if f.Decode(&p) == nil {
				bn.setRemote("Remote assistance active · Operator: " + p.Operator)
			}
		case helperipc.TRemoteEnd:
			bn.setRemote("")
		case helperipc.TNotify:
			var p protocol.NotifyParams
			if f.Decode(&p) == nil && p.Text != "" {
				if err := bn.notify(p.Text); err != nil {
					w.JSON(helperipc.TLog, helperipc.LogLine{Level: "warn", Msg: "message banner: " + err.Error()})
				}
			}

		case helperipc.TWatchSites:
			var p helperipc.WatchSites
			if f.Decode(&p) != nil {
				continue
			}
			stopSites()
			stopSites = func() {}
			if tr, ok := d.(platform.TitleReader); ok && p.On {
				quit := make(chan struct{})
				stopSites = func() { close(quit) }
				go watchSites(tr, w, quit)
			}

		case helperipc.TRefreshSites:
			if pr, ok := d.(platform.PolicyRefresher); ok {
				if err := pr.RefreshBrowserPolicies(); err != nil {
					w.JSON(helperipc.TLog, helperipc.LogLine{Level: "warn", Msg: "reload browser policies: " + err.Error()})
				}
			}

		case helperipc.TKeepAwake:
			var p protocol.KeepAwakeParams
			if f.Decode(&p) == nil {
				if sa, ok := d.(platform.ScreenAwake); ok {
					if err := sa.SetAwake(p.On); err != nil {
						w.JSON(helperipc.TLog, helperipc.LogLine{Level: "warn", Msg: "keep-awake: " + err.Error()})
					}
				}
			}

		default:
			w.JSON(helperipc.TLog, helperipc.LogLine{Level: "debug", Msg: "unhandled message " + f.Type})
		}
	}
}

// watchSites reports the hosts of blocked pages in open browser windows, once
// at the start and then on every change.
func watchSites(tr platform.TitleReader, w *helperipc.Writer, quit chan struct{}) {
	var last []string
	for first := true; ; first = false {
		var hosts []string
		for _, t := range tr.BrowserTitles() {
			if h := policy.BlockedPageHost(t); h != "" {
				hosts = append(hosts, h)
			}
		}
		slices.Sort(hosts)
		hosts = slices.Compact(hosts)
		if first || !slices.Equal(hosts, last) {
			w.JSON(helperipc.TSites, helperipc.Sites{Hosts: hosts})
			last = hosts
		}
		if wait(quit, time.Second) {
			return
		}
	}
}

// notifyFor is how long a console message stays on screen.
var notifyFor = 15 * time.Second

// banner shares the one on-screen strip between remote assistance (shown
// for the whole session) and console messages (shown for notifyFor, then the
// remote text, if any, comes back).
type banner struct {
	d      platform.Desktop
	mu     sync.Mutex
	remote string
	timer  *time.Timer
	gen    int // a timer only clears the message it was set for
}

func (b *banner) setRemote(text string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.remote = text
	if b.timer == nil {
		b.d.Banner(text)
	}
}

func (b *banner) notify(text string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.timer != nil {
		b.timer.Stop()
	}
	b.gen++
	gen := b.gen
	b.timer = time.AfterFunc(notifyFor, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.gen == gen {
			b.timer = nil
			b.d.Banner(b.remote)
		}
	})
	return b.d.Banner(text)
}

func (b *banner) stop() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.gen++
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
}

// refreshEvery forces a full frame even when nothing changed: it repaints
// tiles a slow viewer dropped and is the heartbeat the console uses to tell
// an idle screen from a dead stream.
var refreshEvery = 10 * time.Second

// streamer runs the capture loop while a viewer is watching.
type streamer struct {
	d platform.Desktop
	w *helperipc.Writer

	mu       sync.Mutex
	params   protocol.ScreenParams
	quit     chan struct{}
	done     chan struct{}
	keyframe atomic.Bool
}

func (s *streamer) start(p protocol.ScreenParams) {
	if p.FPS <= 0 || p.FPS > 30 {
		p.FPS = 5
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.params = p
	s.keyframe.Store(true) // new viewer or new profile: send everything
	if s.quit != nil {
		return // already running; the loop picks up new params
	}
	s.quit, s.done = make(chan struct{}), make(chan struct{})
	go s.loop(s.quit, s.done)
}

func (s *streamer) stop() {
	s.mu.Lock()
	quit, done := s.quit, s.done
	s.quit, s.done = nil, nil
	s.mu.Unlock()
	if quit != nil {
		close(quit)
		<-done
	}
}

func (s *streamer) loop(quit, done chan struct{}) {
	defer close(done)
	enc := &remote.Encoder{}
	var scaled *image.RGBA
	var lastW, lastH int
	lastErr := ""
	lastKey := time.Now()
	for {
		s.mu.Lock()
		p := s.params
		s.mu.Unlock()
		started := time.Now()

		img, err := s.d.Capture()
		if err != nil {
			if err.Error() != lastErr {
				lastErr = err.Error()
				s.w.JSON(helperipc.TScreenInfo, protocol.ScreenInfo{Error: lastErr})
			}
			if wait(quit, time.Second) {
				return
			}
			continue
		}
		if lastErr != "" {
			lastErr = ""
			lastW = 0 // force a fresh screen.info after recovering
		}
		frame := remote.Scale(img, p.Width, scaled)
		if frame != img {
			scaled = frame
		}
		b := frame.Bounds()
		if b.Dx() != lastW || b.Dy() != lastH {
			lastW, lastH = b.Dx(), b.Dy()
			s.w.JSON(helperipc.TScreenInfo, protocol.ScreenInfo{Width: lastW, Height: lastH})
			s.keyframe.Store(true)
		}
		enc.Quality = p.Quality
		key := s.keyframe.Swap(false) || time.Since(lastKey) >= refreshEvery
		tiles, err := enc.Encode(frame, key)
		if err == nil {
			for _, t := range tiles {
				if s.w.Binary(t) != nil {
					return // service gone
				}
			}
		}
		if key {
			// Counted from the end: on a slow link a full frame can take longer than
			// refreshEvery to send, and the next one would be full again, forever.
			lastKey = time.Now()
		}
		if wait(quit, time.Second/time.Duration(p.FPS)-time.Since(started)) {
			return
		}
	}
}

// wait sleeps for d (or not at all if d <= 0); it reports whether quit closed.
func wait(quit chan struct{}, d time.Duration) bool {
	if d <= 0 {
		select {
		case <-quit:
			return true
		default:
			return false
		}
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-quit:
		return true
	case <-t.C:
		return false
	}
}
