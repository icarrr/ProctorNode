package agent

import (
	"image"
	"image/color"
	"io"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/icarrr/proctornode/internal/helperipc"
	"github.com/icarrr/proctornode/internal/protocol"
)

// fakeDesktop produces a frame whose top-left block changes on demand and
// records injected input and banner text.
type fakeDesktop struct {
	mu      sync.Mutex
	shade   uint8
	fail    string
	inputs  []protocol.InputEvent
	banner  string
	locked  bool
	closeCh chan struct{}
	titles  []string
}

func (d *fakeDesktop) BrowserTitles() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.titles
}

func (d *fakeDesktop) setTitles(t ...string) { d.mu.Lock(); d.titles = t; d.mu.Unlock() }

func (d *fakeDesktop) Caps() helperipc.Caps {
	return helperipc.Caps{Lock: true, Screen: true, Input: true}
}
func (d *fakeDesktop) Lock(string) error { d.mu.Lock(); d.locked = true; d.mu.Unlock(); return nil }
func (d *fakeDesktop) Unlock() error     { d.mu.Lock(); d.locked = false; d.mu.Unlock(); return nil }
func (d *fakeDesktop) Close() error      { return nil }
func (d *fakeDesktop) Capture() (*image.RGBA, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.fail != "" {
		return nil, errString(d.fail)
	}
	img := image.NewRGBA(image.Rect(0, 0, 1920, 1080))
	// A 32×32 block: a single pixel can disappear when scaled down.
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			img.SetRGBA(x, y, color.RGBA{d.shade, 0, 0, 255})
		}
	}
	return img, nil
}
func (d *fakeDesktop) Inject(ev protocol.InputEvent) error {
	d.mu.Lock()
	d.inputs = append(d.inputs, ev)
	d.mu.Unlock()
	return nil
}
func (d *fakeDesktop) Banner(t string) error { d.mu.Lock(); d.banner = t; d.mu.Unlock(); return nil }

type errString string

func (e errString) Error() string { return string(e) }

// helperUnderTest runs RunSessionHelper over in-memory pipes.
type helperUnderTest struct {
	toHelper *helperipc.Writer
	frames   chan helperipc.Frame
	in       *io.PipeWriter
}

func startHelper(t *testing.T, d *fakeDesktop) *helperUnderTest {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	h := &helperUnderTest{toHelper: helperipc.NewWriter(inW), frames: make(chan helperipc.Frame, 1024), in: inW}
	done := make(chan struct{})
	go func() { RunSessionHelper(inR, outW, d, "student"); outW.Close(); close(done) }()
	go func() {
		r := helperipc.NewReader(outR)
		for {
			f, err := r.Next()
			if err != nil {
				close(h.frames)
				return
			}
			h.frames <- f
		}
	}()
	t.Cleanup(func() { inW.Close(); <-done })
	return h
}

// expect returns the next frame matching match.
func (h *helperUnderTest) expect(t *testing.T, what string, match func(helperipc.Frame) bool) helperipc.Frame {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case f, ok := <-h.frames:
			if !ok {
				t.Fatalf("helper exited while waiting for %s", what)
			}
			if match(f) {
				return f
			}
		case <-timeout:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func isType(typ string) func(helperipc.Frame) bool {
	return func(f helperipc.Frame) bool { return f.Type == typ }
}

func isTile(f helperipc.Frame) bool { return f.Kind == helperipc.KindBinary }

func TestHelperStreamsScaledTilesAndHandlesRemote(t *testing.T) {
	d := &fakeDesktop{}
	h := startHelper(t, d)
	hello := h.expect(t, "hello", isType(helperipc.THello))
	var hi helperipc.Hello
	hello.Decode(&hi)
	if !hi.Caps.Screen || hi.User != "student" {
		t.Fatalf("hello: %+v", hi)
	}

	h.toHelper.JSON(helperipc.TScreenStart, protocol.ScreenParams{Width: 640, FPS: 20, Quality: 50})
	info := h.expect(t, "screen.info", isType(helperipc.TScreenInfo))
	var si protocol.ScreenInfo
	info.Decode(&si)
	if si.Width != 640 || si.Height != 360 {
		t.Fatalf("scaled size: %+v", si)
	}
	// First frame is a keyframe: (640/64) * ceil(360/64) = 10*6 tiles.
	for i := 0; i < 60; i++ {
		f := h.expect(t, "keyframe tile", isTile)
		hdr, _, err := protocol.ParseFrame(f.Bin)
		if err != nil || hdr.Kind != protocol.FrameScreenTile {
			t.Fatalf("tile %d: %+v %v", i, hdr, err)
		}
	}
	// Change one pixel: only that tile is sent.
	d.mu.Lock()
	d.shade = 200
	d.mu.Unlock()
	f := h.expect(t, "diff tile", isTile)
	hdr, _, _ := protocol.ParseFrame(f.Bin)
	if hdr.X != 0 || hdr.Y != 0 {
		t.Fatalf("diff tile at %d,%d", hdr.X, hdr.Y)
	}

	// Capture failure is reported once as screen.info with an error.
	d.mu.Lock()
	d.fail = "screen not available (secure desktop)"
	d.mu.Unlock()
	errInfo := h.expect(t, "error info", func(f helperipc.Frame) bool {
		var si protocol.ScreenInfo
		return f.Type == helperipc.TScreenInfo && f.Decode(&si) == nil && si.Error != ""
	})
	_ = errInfo
	d.mu.Lock()
	d.fail = ""
	d.mu.Unlock()
	h.toHelper.JSON(helperipc.TScreenStop, nil)

	// Remote session: banner and input.
	h.toHelper.JSON(helperipc.TRemoteBegin, protocol.RemoteParams{Operator: "admin"})
	h.toHelper.JSON(helperipc.TInput, protocol.InputEvent{Kind: protocol.InputKey, Code: "KeyA", Down: true})
	h.toHelper.JSON(helperipc.TLock, helperipc.LockRequest{Locked: true}) // sync point: reply means earlier messages ran
	h.expect(t, "lock state", isType(helperipc.TLockState))
	d.mu.Lock()
	banner, inputs := d.banner, len(d.inputs)
	d.mu.Unlock()
	if banner != "Remote assistance active · Operator: admin" || inputs != 1 {
		t.Fatalf("banner=%q inputs=%d", banner, inputs)
	}

	// Closing stdin cleans up: banner hidden, unlocked.
	h.in.Close()
	for range h.frames {
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.banner != "" || d.locked {
		t.Fatalf("not cleaned up: banner=%q locked=%v", d.banner, d.locked)
	}
}

func TestHelperRefreshesIdleScreen(t *testing.T) {
	old := refreshEvery
	refreshEvery = 300 * time.Millisecond
	t.Cleanup(func() { refreshEvery = old })

	h := startHelper(t, &fakeDesktop{})
	h.expect(t, "hello", isType(helperipc.THello))
	h.toHelper.JSON(helperipc.TScreenStart, protocol.ScreenParams{Width: 640, FPS: 20, Quality: 50})
	for i := 0; i < 60; i++ {
		h.expect(t, "first keyframe tile", isTile)
	}
	// Nothing changes on screen, yet a full frame follows: the heartbeat that
	// repaints dropped tiles and tells the console the stream is alive.
	start := time.Now()
	for i := 0; i < 60; i++ {
		h.expect(t, "refresh tile", isTile)
	}
	if d := time.Since(start); d < 200*time.Millisecond {
		t.Fatalf("refresh came after %v; an idle screen should send nothing in between", d)
	}
}

func TestHelperMessageBannerRestoresRemoteText(t *testing.T) {
	old := notifyFor
	notifyFor = 50 * time.Millisecond
	t.Cleanup(func() { notifyFor = old })
	d := &fakeDesktop{}
	h := startHelper(t, d)
	h.expect(t, "hello", isType(helperipc.THello))
	bannerIs := func(want string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for {
			d.mu.Lock()
			got := d.banner
			d.mu.Unlock()
			if got == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("banner = %q, want %q", got, want)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}

	h.toHelper.JSON(helperipc.TNotify, protocol.NotifyParams{Text: "PC-023 — 10 minutes left"})
	bannerIs("PC-023 — 10 minutes left")
	bannerIs("") // gone after notifyFor

	h.toHelper.JSON(helperipc.TRemoteBegin, helperipc.RemoteRequest{Operator: "admin"})
	bannerIs("Remote assistance active · Operator: admin")
	h.toHelper.JSON(helperipc.TNotify, protocol.NotifyParams{Text: "Save your work"})
	bannerIs("Save your work")
	bannerIs("Remote assistance active · Operator: admin") // remote text comes back
}

func TestHelperReportsBlockedSitesOnlyWhileWatching(t *testing.T) {
	d := &fakeDesktop{}
	d.setTitles("www.google.com - Google Chrome", "www.google.com - Microsoft Edge", "Kuis - Google Chrome")
	h := startHelper(t, d)
	h.expect(t, "hello", isType(helperipc.THello))
	sites := func(want ...string) {
		t.Helper()
		var s helperipc.Sites
		h.expect(t, "sites", isType(helperipc.TSites)).Decode(&s)
		if !slices.Equal(s.Hosts, want) {
			t.Fatalf("sites = %q, want %q", s.Hosts, want)
		}
	}
	h.toHelper.JSON(helperipc.TWatchSites, helperipc.WatchSites{On: true})
	sites("www.google.com")
	d.setTitles("Kuis - Google Chrome")
	sites()
	h.toHelper.JSON(helperipc.TWatchSites, helperipc.WatchSites{On: false})
	time.Sleep(100 * time.Millisecond)
	d.setTitles("www.google.com - Google Chrome")
	select {
	case f := <-h.frames:
		t.Fatalf("reported %s while not watching", f.Type)
	case <-time.After(1500 * time.Millisecond):
	}
}
