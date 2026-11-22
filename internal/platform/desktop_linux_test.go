//go:build desktoptest && linux

// Real-desktop tests: run on an Xorg session, or headless with
//
//	xvfb-run -s "-noreset -screen 0 1280x800x24" go test -tags desktoptest ./internal/platform/
//
// -noreset matters: each test opens and closes its own X connection, and Xvfb
// otherwise resets when its last client leaves, so the next test gets EOF.
package platform

import (
	"math"
	"os"
	"testing"
	"time"

	"github.com/jezek/xgb/xproto"

	"github.com/icarrr/proctornode/internal/protocol"
)

func newTestDesktop(t *testing.T) *x11Desktop {
	t.Helper()
	if os.Getenv("DISPLAY") == "" {
		t.Skip("no DISPLAY")
	}
	d, err := newX11Desktop()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d.(*x11Desktop)
}

func TestDesktopCapture(t *testing.T) {
	d := newTestDesktop(t)
	img, err := d.Capture()
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() != int(d.screen.WidthInPixels) || img.Bounds().Dy() != int(d.screen.HeightInPixels) {
		t.Fatalf("captured %v, screen %dx%d", img.Bounds(), d.screen.WidthInPixels, d.screen.HeightInPixels)
	}
}

func TestDesktopLockCoversScreenAndGrabs(t *testing.T) {
	d := newTestDesktop(t)
	if err := d.Lock("desktoptest"); err != nil {
		t.Fatal(err)
	}
	geo, err := xproto.GetGeometry(d.conn, xproto.Drawable(d.win)).Reply()
	if err != nil {
		t.Fatal(err)
	}
	if geo.Width != d.screen.WidthInPixels || geo.Height != d.screen.HeightInPixels {
		t.Fatalf("lock window %dx%d, screen %dx%d", geo.Width, geo.Height, d.screen.WidthInPixels, d.screen.HeightInPixels)
	}
	attrs, err := xproto.GetWindowAttributes(d.conn, d.win).Reply()
	if err != nil || attrs.MapState != xproto.MapStateViewable || !attrs.OverrideRedirect {
		t.Fatalf("lock window not mapped override-redirect: %+v %v", attrs, err)
	}
	// Another client must not be able to grab the keyboard while we hold it.
	other, err := newX11Desktop()
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	o := other.(*x11Desktop)
	reply, err := xproto.GrabKeyboard(o.conn, false, o.screen.Root, xproto.TimeCurrentTime,
		xproto.GrabModeAsync, xproto.GrabModeAsync).Reply()
	if err != nil || reply.Status == xproto.GrabStatusSuccess {
		t.Fatalf("keyboard grab by another client succeeded during lock (reply %+v, err %v)", reply, err)
	}

	win := d.win
	if err := d.Unlock(); err != nil {
		t.Fatal(err)
	}
	if _, err := xproto.GetGeometry(d.conn, xproto.Drawable(win)).Reply(); err == nil {
		t.Fatal("lock window still exists after unlock")
	}
}

func TestDesktopInputMovesPointer(t *testing.T) {
	d := newTestDesktop(t)
	if !d.inputOK {
		t.Fatal("XTEST not available")
	}
	for _, p := range [][2]float64{{0.25, 0.25}, {0.75, 0.6}} {
		if err := d.Inject(protocol.InputEvent{Kind: protocol.InputMove, X: p[0], Y: p[1]}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
		x, y, err := d.CursorPos()
		if err != nil {
			t.Fatal(err)
		}
		if math.Abs(x-p[0]) > 0.01 || math.Abs(y-p[1]) > 0.01 {
			t.Fatalf("pointer at %.3f,%.3f, wanted %.2f,%.2f", x, y, p[0], p[1])
		}
	}
}

func TestCoreKeysHaveKeycodes(t *testing.T) {
	d := newTestDesktop(t)
	core := []string{"KeyA", "KeyZ", "Digit0", "Digit9", "Enter", "Escape", "Backspace", "Tab", "Space",
		"ShiftLeft", "ControlLeft", "AltLeft", "ArrowLeft", "ArrowRight", "F1", "F12"}
	for _, code := range core {
		if _, ok := d.keycodes[keysymByCode[code]]; !ok {
			t.Errorf("%s has no keycode on this keyboard map", code)
		}
	}
	missing := 0
	for code, sym := range keysymByCode {
		if _, ok := d.keycodes[sym]; !ok {
			missing++
			t.Logf("unmapped on this keyboard: %s", code)
		}
	}
	t.Logf("%d of %d key codes unmapped", missing, len(keysymByCode))
}

func TestDesktopBanner(t *testing.T) {
	d := newTestDesktop(t)
	if err := d.Banner("desktoptest banner"); err != nil {
		t.Fatal(err)
	}
	if d.banner == 0 {
		t.Fatal("no banner window")
	}
	d.Banner("")
	if d.banner != 0 {
		t.Fatal("banner not removed")
	}
}
