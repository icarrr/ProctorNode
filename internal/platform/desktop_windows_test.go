//go:build desktoptest && windows

// Real-desktop tests: go test -tags desktoptest ./internal/platform/
// Run in an interactive Windows session (not as a service).
package platform

import (
	"math"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/icarrr/proctornode/internal/protocol"
)

var procGetWindowRect = user32.NewProc("GetWindowRect")
var procIsWindow = user32.NewProc("IsWindow")
var procGetGuiResources = user32.NewProc("GetGuiResources")

func newTestDesktop(t *testing.T) *winDesktop {
	t.Helper()
	d, err := NewDesktop()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		d.Close()
		activeDesktop.Store(nil)
	})
	return d.(*winDesktop)
}

func TestDesktopCaptureIsNotBlack(t *testing.T) {
	d := newTestDesktop(t)
	img, err := d.Capture()
	if err != nil {
		t.Fatal(err)
	}
	_, _, w, h := virtualScreen()
	if img.Bounds().Dx() != int(w) || img.Bounds().Dy() != int(h) {
		t.Fatalf("captured %v, virtual screen %dx%d", img.Bounds(), w, h)
	}
	lit := 0
	for i := 0; i < len(img.Pix); i += 4 * 97 {
		if int(img.Pix[i])+int(img.Pix[i+1])+int(img.Pix[i+2]) > 30 {
			lit++
		}
	}
	if lit == 0 {
		t.Fatal("captured image is entirely black")
	}
}

// A resolution change or a failed frame rebuilds the capture bitmap; that must
// keep working and must not leak GDI objects.
func TestDesktopCaptureRebuild(t *testing.T) {
	d := newTestDesktop(t)
	gdiObjects := func() int {
		n, _, _ := procGetGuiResources.Call(uintptr(windows.CurrentProcess()), 0 /* GR_GDIOBJECTS */)
		return int(n)
	}
	var before int
	for i := range 30 {
		if _, err := d.Capture(); err != nil {
			t.Fatalf("capture %d: %v", i, err)
		}
		if i == 0 {
			before = gdiObjects()
		}
		if i < 29 {
			capturer.mu.Lock()
			capturer.release()
			capturer.mu.Unlock()
		}
	}
	// A little slack for objects the UI thread may create meanwhile.
	if after := gdiObjects(); before == 0 || after > before+5 {
		t.Fatalf("GDI objects went from %d to %d over 29 rebuilds", before, after)
	}
}

func TestDesktopLockCoversVirtualScreen(t *testing.T) {
	d := newTestDesktop(t)
	if err := d.Lock("desktoptest"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(700 * time.Millisecond) // let the UI thread re-assert topmost once
	var r rect
	var hwnd uintptr
	d.do(func() error { hwnd = d.hwnd; return nil })
	procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&r)))
	x, y, w, h := virtualScreen()
	if r.Left != x || r.Top != y || r.Right-r.Left != w || r.Bottom-r.Top != h {
		t.Fatalf("lock window %+v, virtual screen %d,%d %dx%d", r, x, y, w, h)
	}
	if err := d.Unlock(); err != nil {
		t.Fatal(err)
	}
	if ok, _, _ := procIsWindow.Call(hwnd); ok != 0 {
		t.Fatal("lock window still exists after unlock")
	}
}

func TestDesktopInputMovesPointer(t *testing.T) {
	d := newTestDesktop(t)
	for _, p := range [][2]float64{{0.25, 0.25}, {0.75, 0.6}} {
		if err := d.Inject(protocol.InputEvent{Kind: protocol.InputMove, X: p[0], Y: p[1]}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond)
		x, y, err := d.CursorPos()
		if err != nil {
			t.Fatal(err)
		}
		if math.Abs(x-p[0]) > 0.02 || math.Abs(y-p[1]) > 0.02 {
			t.Fatalf("pointer at %.3f,%.3f, wanted %.2f,%.2f", x, y, p[0], p[1])
		}
	}
}

func TestDesktopBanner(t *testing.T) {
	d := newTestDesktop(t)
	if err := d.Banner("desktoptest banner"); err != nil {
		t.Fatal(err)
	}
	var hwnd uintptr
	d.do(func() error { hwnd = d.banner; return nil })
	if hwnd == 0 {
		t.Fatal("no banner window")
	}
	d.Banner("")
	if ok, _, _ := procIsWindow.Call(hwnd); ok != 0 {
		t.Fatal("banner still exists after hiding")
	}
}
