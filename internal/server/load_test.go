//go:build loadtest

package server

// Load harness: N simulated agents stream screen tiles to V operators who each
// watch every device (Screen Wall) and the live feed. Run with `make loadtest`
// or: LOAD_N=80 LOAD_V=3 LOAD_DURATION=60s go test -tags loadtest -run '^TestLoadHarness$' -count=1 -v ./internal/server
// CPU, heap and goroutines are for the whole test process: console and simulated clients together.

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/icarrr/proctornode/internal/protocol"
)

const (
	loadFullFrameEvery = 10 * time.Second // agent heartbeat frame (docs/MEMORY.md)
	loadTileSize       = 64
)

type loadStats struct {
	start, end        atomic.Int64 // measurement window, unix ns; tiles stamped outside it are ignored
	sent, recv        atomic.Int64
	keyframes         atomic.Int64 // screen.keyframe commands: a viewer joined or lagged
	agentDrops        atomic.Int64 // agent socket write failed
	agentOffline      atomic.Int64 // registry saw an agent go offline
	viewerDrops       atomic.Int64
	liveDrops, liveRx atomic.Int64
}

func (s *loadStats) inWindow(ts int64) bool {
	st, end := s.start.Load(), s.end.Load()
	return st != 0 && ts >= st && (end == 0 || ts < end)
}

// simAgent drives one fakeAgent (connectAgent) like the real capture loop.
type simAgent struct {
	fa                *fakeAgent
	st                *loadStats
	on, key, newStart atomic.Bool
	fps, width        atomic.Int64
}

func (a *simAgent) reply(c protocol.Command) *protocol.Result {
	switch c.Action {
	case protocol.ActionScreenStart:
		var p protocol.ScreenParams
		json.Unmarshal(c.Params, &p)
		a.width.Store(int64(max(p.Width, loadTileSize)))
		a.fps.Store(int64(max(p.FPS, 1)))
		a.newStart.Store(true)
		a.on.Store(true)
	case protocol.ActionScreenStop:
		a.on.Store(false)
	case protocol.ActionScreenKeyframe:
		a.key.Store(true)
		a.st.keyframes.Add(1)
	}
	return okReply(c)
}

func (a *simAgent) write(ctx context.Context, typ websocket.MessageType, b []byte) bool {
	if err := a.fa.conn.Write(ctx, typ, b); err != nil {
		if ctx.Err() == nil {
			a.st.agentDrops.Add(1)
		}
		return false
	}
	return true
}

// heartbeat sends telemetry at the production interval with a random phase.
func (a *simAgent) heartbeat(ctx context.Context) {
	time.Sleep(rand.N(HeartbeatInterval))
	t := time.NewTicker(HeartbeatInterval)
	defer t.Stop()
	for {
		b, _ := protocol.Encode(protocol.TypeHeartbeat, "", protocol.Telemetry{
			CPUPercent: 10 + rand.Float64()*30, MemPercent: 40, DiskPercent: 60, UptimeSeconds: 1000,
			User: "student", Helper: true, Time: time.Now().UnixMilli(),
		})
		if !a.write(ctx, websocket.MessageText, b) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// stream sends `changed` tiles per frame at the requested fps, and the whole
// screen on start, on screen.keyframe and at least every 10 s.
func (a *simAgent) stream(ctx context.Context, jpegs [][]byte, changed int) {
	var seq uint32
	var lastFull time.Time
	for ctx.Err() == nil {
		if !a.on.Load() {
			lastFull = time.Time{}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		time.Sleep(time.Second / time.Duration(a.fps.Load()))
		w := int(a.width.Load())
		cols, rows := w/loadTileSize, (w*9/16+loadTileSize-1)/loadTileSize
		if a.newStart.Swap(false) {
			b, _ := protocol.Encode(protocol.TypeEvent, "", protocol.NewEvent(protocol.EventScreenInfo, protocol.ScreenInfo{Width: w, Height: w * 9 / 16}))
			if !a.write(ctx, websocket.MessageText, b) {
				return
			}
		}
		var cells []int
		if a.key.Swap(false) || time.Since(lastFull) >= loadFullFrameEvery {
			lastFull = time.Now()
			cells = make([]int, cols*rows)
			for i := range cells {
				cells[i] = i
			}
		} else {
			for range changed {
				cells = append(cells, rand.N(cols*rows))
			}
		}
		for _, c := range cells {
			seq++
			hdr := protocol.FrameHeader{Kind: protocol.FrameScreenTile, Seq: seq,
				X: uint16(c % cols * loadTileSize), Y: uint16(c / cols * loadTileSize), W: loadTileSize, H: loadTileSize}
			ts := time.Now().UnixNano()
			// Body: 8-byte send timestamp, then the JPEG (the console relays bodies untouched).
			frame := binary.BigEndian.AppendUint64(hdr.MarshalBinary(), uint64(ts))
			frame = append(frame, jpegs[int(seq)%len(jpegs)]...)
			if !a.write(ctx, websocket.MessageBinary, frame) {
				return
			}
			if a.st.inWindow(ts) {
				a.st.sent.Add(1)
			}
		}
	}
}

// loadJPEGs encodes a few 64×64 tiles with text-like noise at the thumb quality.
func loadJPEGs() [][]byte {
	var out [][]byte
	for i := range 8 {
		img := image.NewGray(image.Rect(0, 0, loadTileSize, loadTileSize))
		for p := range img.Pix {
			img.Pix[p] = 235
			if rand.N(6) == 0 {
				img.Pix[p] = uint8(rand.N(80))
			}
		}
		img.Set(i, i, color.Black)
		var buf bytes.Buffer
		jpeg.Encode(&buf, img, &jpeg.Options{Quality: 55})
		out = append(out, buf.Bytes())
	}
	return out
}

// countingLog counts console log errors, SQLite busy/locked ones separately.
type countingLog struct {
	mu          sync.Mutex
	errors      int
	busy        int
	firstErrors []string
}

func (l *countingLog) Enabled(_ context.Context, lv slog.Level) bool { return lv >= slog.LevelWarn }
func (l *countingLog) WithAttrs([]slog.Attr) slog.Handler            { return l }
func (l *countingLog) WithGroup(string) slog.Handler                 { return l }
func (l *countingLog) Handle(_ context.Context, r slog.Record) error {
	line := r.Message
	r.Attrs(func(a slog.Attr) bool { line += " " + a.String(); return true })
	l.mu.Lock()
	defer l.mu.Unlock()
	l.errors++
	low := strings.ToLower(line)
	if strings.Contains(low, "busy") || strings.Contains(low, "locked") {
		l.busy++
	}
	if len(l.firstErrors) < 5 && !slices.Contains(l.firstErrors, line) {
		l.firstErrors = append(l.firstErrors, line)
	}
	return nil
}

func envInt(name string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil && n > 0 {
		return n
	}
	return def
}

func cpuTime() time.Duration {
	var ru syscall.Rusage
	syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}

func rssMB() (cur, peak float64) {
	var ru syscall.Rusage
	syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	peak = float64(ru.Maxrss) / 1024 // KB on Linux
	if runtime.GOOS == "darwin" {
		peak /= 1024 // bytes on macOS
	}
	out, _ := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(os.Getpid())).Output()
	kb, _ := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	return kb / 1024, peak
}

func TestLoadHarness(t *testing.T) {
	n, nv, changed := envInt("LOAD_N", 40), envInt("LOAD_V", 3), envInt("LOAD_TILES", 3)
	dur := 60 * time.Second
	if d, err := time.ParseDuration(os.Getenv("LOAD_DURATION")); err == nil && d > 0 {
		dur = d
	}

	// newHarness serves plain HTTP; the console serves TLS, so swap in a TLS server.
	h := newHarness(t)
	h.ts.Close()
	h.ts = httptest.NewTLSServer(h.srv.Handler())
	t.Cleanup(h.ts.Close)
	h.c.Transport = h.ts.Client().Transport
	prevClient := http.DefaultClient
	http.DefaultClient = h.ts.Client() // connectAgent dials with the default client
	t.Cleanup(func() { http.DefaultClient = prevClient })
	logs := &countingLog{}
	h.srv.Log = slog.New(logs)
	h.login()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go h.srv.Run(ctx)
	agentCtx, stopAgents := context.WithCancel(ctx)
	defer stopAgents()

	st := &loadStats{}
	jpegs := loadJPEGs()
	goStart := runtime.NumGoroutine()
	ids := make([]string, n)
	for i := range n {
		a := &simAgent{st: st}
		a.fa = h.connectAgent(t, fmt.Sprintf("load-%03d", i), protocol.Capabilities{Monitoring: true, Screen: true}, true, a.reply)
		ids[i] = a.fa.id
		go func() { // connectAgent's reader blocks once cmds is full
			for {
				select {
				case <-a.fa.cmds:
				case <-ctx.Done():
					return
				}
			}
		}()
		go a.heartbeat(agentCtx)
		go a.stream(agentCtx, jpegs, changed)
	}

	// Live feed (browser hub), one per operator.
	wsBase := "ws" + strings.TrimPrefix(h.ts.URL, "http")
	for range nv {
		c, _, err := websocket.Dial(ctx, wsBase+"/api/ws", &websocket.DialOptions{HTTPClient: h.c})
		if err != nil {
			t.Fatal("live ws:", err)
		}
		c.SetReadLimit(1 << 20)
		t.Cleanup(func() { c.CloseNow() })
		go func() {
			for {
				if _, _, err := c.Read(ctx); err != nil {
					if ctx.Err() == nil {
						st.liveDrops.Add(1)
					}
					return
				}
				st.liveRx.Add(1)
			}
		}()
	}

	// Screen Wall: each operator watches every device, maxScreenStreams per socket.
	var (
		delaysMu sync.Mutex
		delays   []time.Duration
		wg       sync.WaitGroup
	)
	drainCtx, stopDrain := context.WithCancel(context.Background())
	defer stopDrain()
	for range nv {
		for lo := 0; lo < n; lo += maxScreenStreams {
			vw := h.openViewer(t, strings.Join(ids[lo:min(lo+maxScreenStreams, n)], ","), "thumb")
			wg.Add(1)
			go func() {
				defer wg.Done()
				var local []time.Duration
				defer func() { delaysMu.Lock(); delays = append(delays, local...); delaysMu.Unlock() }()
				for {
					select {
					case <-drainCtx.Done():
						return
					case <-vw.text:
					case b := <-vw.bin:
						if len(b) < protocol.FrameHeaderSize+8 {
							continue
						}
						ts := int64(binary.BigEndian.Uint64(b[protocol.FrameHeaderSize:]))
						if st.inWindow(ts) {
							st.recv.Add(1)
							local = append(local, time.Duration(time.Now().UnixNano()-ts))
						}
					}
				}
			}()
			go func() { // openViewer's reader ends silently; a failed ping shows the drop
				for {
					select {
					case <-ctx.Done():
						return
					case <-time.After(5 * time.Second):
					}
					pctx, c := context.WithTimeout(ctx, 10*time.Second)
					err := vw.conn.Ping(pctx)
					c()
					if err != nil {
						if ctx.Err() == nil {
							st.viewerDrops.Add(1)
						}
						return
					}
				}
			}()
		}
	}

	// Let capture start everywhere, then measure.
	time.Sleep(2 * time.Second)
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	heapBefore := ms.HeapAlloc
	cpu0, wall0 := cpuTime(), time.Now()
	st.start.Store(wall0.UnixNano())
	var peakHeap, peakSys uint64
	peakG := 0
	online := map[string]bool{}
	for _, id := range ids {
		online[id] = true
	}
	tick := time.NewTicker(time.Second)
	for deadline := wall0.Add(dur); time.Now().Before(deadline); {
		<-tick.C
		runtime.ReadMemStats(&ms)
		peakHeap, peakSys, peakG = max(peakHeap, ms.HeapAlloc), max(peakSys, ms.Sys), max(peakG, runtime.NumGoroutine())
		for _, id := range ids {
			now := h.srv.Registry.IsOnline(id)
			if online[id] && !now {
				st.agentOffline.Add(1)
			}
			online[id] = now
		}
	}
	tick.Stop()
	st.end.Store(time.Now().UnixNano())
	cpu, wall := cpuTime()-cpu0, time.Since(wall0)
	curRSS, peakRSS := rssMB()
	runtime.ReadMemStats(&ms)
	gEnd := runtime.NumGoroutine()
	stopAgents()
	time.Sleep(3 * time.Second) // tiles still queued in the console
	stopDrain()
	wg.Wait()

	slices.Sort(delays)
	pct := func(p float64) time.Duration {
		if len(delays) == 0 {
			return 0
		}
		return delays[min(len(delays)-1, int(float64(len(delays))*p))].Round(10 * time.Microsecond)
	}
	maxDelay := time.Duration(0)
	if len(delays) > 0 {
		maxDelay = delays[len(delays)-1].Round(10 * time.Microsecond)
	}
	sent, recv := st.sent.Load(), st.recv.Load()
	want := sent * int64(nv)
	lost := 0.0
	if want > 0 {
		lost = 100 * float64(want-recv) / float64(want)
	}
	mb := func(b uint64) string { return fmt.Sprintf("%.1f MB", float64(b)/(1<<20)) }

	var b strings.Builder
	fmt.Fprintf(&b, "\n=== load results: N=%d agents, V=%d operators, %s, %d changed tiles/frame, tile %d B ===\n", n, nv, wall.Round(time.Second), changed, len(jpegs[0])+protocol.FrameHeaderSize+8)
	row := func(k string, v any) { fmt.Fprintf(&b, "  %-34s %v\n", k, v) }
	row("heap alloc before / peak / end", mb(heapBefore)+" / "+mb(peakHeap)+" / "+mb(ms.HeapAlloc))
	row("Go Sys peak", mb(peakSys))
	row("process RSS now / peak", fmt.Sprintf("%.1f MB / %.1f MB", curRSS, peakRSS))
	row("CPU time (user+sys)", fmt.Sprintf("%s = %.2f cores", cpu.Round(time.Millisecond), cpu.Seconds()/wall.Seconds()))
	row("goroutines start / peak / end", fmt.Sprintf("%d / %d / %d", goStart, peakG, gEnd))
	row("tiles sent by agents", fmt.Sprintf("%d (%.0f/s)", sent, float64(sent)/wall.Seconds()))
	row("tiles expected at viewers (x V)", want)
	row("tiles received by viewers", fmt.Sprintf("%d (%.0f/s, %.2f%% lost)", recv, float64(recv)/wall.Seconds(), lost))
	row("tile delay p50 / p95 / p99 / max", fmt.Sprintf("%s / %s / %s / %s", pct(.50), pct(.95), pct(.99), maxDelay))
	row("keyframe requests (join + lag)", st.keyframes.Load())
	row("live feed messages received", st.liveRx.Load())
	row("disconnects agent write / offline", fmt.Sprintf("%d / %d", st.agentDrops.Load(), st.agentOffline.Load()))
	row("disconnects viewer / live feed", fmt.Sprintf("%d / %d", st.viewerDrops.Load(), st.liveDrops.Load()))
	logs.mu.Lock()
	row("console warn+error logs / busy", fmt.Sprintf("%d / %d", logs.errors, logs.busy))
	for _, e := range logs.firstErrors {
		row("  log", e)
	}
	logs.mu.Unlock()
	fmt.Print(b.String())
}
