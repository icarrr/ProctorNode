//go:build windows

package platform

import (
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/icarrr/proctornode/internal/helperipc"
)

var (
	user32 = windows.NewLazySystemDLL("user32.dll")
	gdi32  = windows.NewLazySystemDLL("gdi32.dll")
	kern32 = windows.NewLazySystemDLL("kernel32.dll")

	procRegisterClassExW    = user32.NewProc("RegisterClassExW")
	procCreateWindowExW     = user32.NewProc("CreateWindowExW")
	procDefWindowProcW      = user32.NewProc("DefWindowProcW")
	procDestroyWindow       = user32.NewProc("DestroyWindow")
	procSetWindowPos        = user32.NewProc("SetWindowPos")
	procPeekMessageW        = user32.NewProc("PeekMessageW")
	procTranslateMessage    = user32.NewProc("TranslateMessage")
	procDispatchMessageW    = user32.NewProc("DispatchMessageW")
	procGetSystemMetrics    = user32.NewProc("GetSystemMetrics")
	procSetWindowsHookExW   = user32.NewProc("SetWindowsHookExW")
	procUnhookWindowsHookEx = user32.NewProc("UnhookWindowsHookEx")
	procCallNextHookEx      = user32.NewProc("CallNextHookEx")
	procBeginPaint          = user32.NewProc("BeginPaint")
	procEndPaint            = user32.NewProc("EndPaint")
	procFillRect            = user32.NewProc("FillRect")
	procDrawTextW           = user32.NewProc("DrawTextW")
	procGetClientRect       = user32.NewProc("GetClientRect")
	procInvalidateRect      = user32.NewProc("InvalidateRect")
	procSetForegroundWindow = user32.NewProc("SetForegroundWindow")
	procLoadCursorW         = user32.NewProc("LoadCursorW")
	procSetProcessDPIAware  = user32.NewProc("SetProcessDPIAware")

	procCreateFontW    = gdi32.NewProc("CreateFontW")
	procSelectObject   = gdi32.NewProc("SelectObject")
	procSetTextColor   = gdi32.NewProc("SetTextColor")
	procSetBkMode      = gdi32.NewProc("SetBkMode")
	procDeleteObject   = gdi32.NewProc("DeleteObject")
	procGetStockObject = gdi32.NewProc("GetStockObject")

	procGetModuleHandleW = kern32.NewProc("GetModuleHandleW")
)

const (
	wsPopup        = 0x80000000
	wsVisible      = 0x10000000
	wsExTopmost    = 0x00000008
	wsExToolWindow = 0x00000080

	wmPaint      = 0x000F
	wmClose      = 0x0010
	wmEraseBkgnd = 0x0014

	smXVirtual  = 76
	smYVirtual  = 77
	smCXVirtual = 78
	smCYVirtual = 79
	smCXScreen  = 0
	smCYScreen  = 1

	whKeyboardLL = 13
	pmRemove     = 0x0001

	swpShowWindow = 0x0040
	hwndTopmost   = ^uintptr(0) // (HWND)-1

	dtCenter     = 0x01
	dtVCenter    = 0x04
	dtSingleLine = 0x20
	dtWordBreak  = 0x10

	blackBrush  = 4
	transparent = 1
	idcArrow    = 32512
)

type rect struct{ Left, Top, Right, Bottom int32 }

type msg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	PtX     int32
	PtY     int32
	Private uint32
}

type paintStruct struct {
	Hdc         uintptr
	Erase       int32
	RcPaint     rect
	Restore     int32
	IncUpdate   int32
	RgbReserved [32]byte
}

type wndClassEx struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   uintptr
	Icon       uintptr
	Cursor     uintptr
	Background uintptr
	MenuName   *uint16
	ClassName  *uint16
	IconSm     uintptr
}

// The desktop is a process-wide singleton: callbacks are created once and
// find it through this pointer.
var activeDesktop atomic.Pointer[winDesktop]

var (
	wndProcCB  = windows.NewCallback(wndProc)
	kbdHookCB  = windows.NewCallback(keyboardHook)
	className  = windows.StringToUTF16Ptr("ProctorNodeLock")
	registered sync.Once
)

// winDesktop owns a UI thread (windows and hooks are thread-affine). All
// window work runs on that thread through do().
type winDesktop struct {
	cmds    chan func()
	locked  atomic.Bool
	hwnd    uintptr
	hook    uintptr
	message string

	banner     uintptr // remote-assistance strip, 0 when hidden
	bannerText string
	quit       chan struct{}

	awakeMu   sync.Mutex
	awakeStop chan struct{} // keep-awake display request (SetAwake)
}

func newWinDesktop() (Desktop, error) {
	d := &winDesktop{cmds: make(chan func(), 16), quit: make(chan struct{})}
	if !activeDesktop.CompareAndSwap(nil, d) {
		return nil, errors.New("desktop already initialised")
	}
	ready := make(chan error, 1)
	go d.uiThread(ready)
	if err := <-ready; err != nil {
		return nil, err
	}
	return d, nil
}

func (d *winDesktop) Caps() helperipc.Caps {
	return helperipc.Caps{Lock: true, Screen: true, Input: true}
}

func stringPtr(s string) *uint16 { return windows.StringToUTF16Ptr(s) }

func (d *winDesktop) uiThread(ready chan<- error) {
	runtime.LockOSThread()
	procSetProcessDPIAware.Call() // physical pixels, so the overlay covers high-DPI screens
	var regErr error
	registered.Do(func() {
		inst, _, _ := procGetModuleHandleW.Call(0)
		cursor, _, _ := procLoadCursorW.Call(0, idcArrow)
		wc := wndClassEx{WndProc: wndProcCB, Instance: inst, Cursor: cursor, ClassName: className}
		wc.Size = uint32(unsafe.Sizeof(wc))
		if r, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
			regErr = err
		}
	})
	ready <- regErr
	if regErr != nil {
		return
	}

	var m msg
	lastRaise := time.Time{}
	for {
		select {
		case <-d.quit:
			return
		case f := <-d.cmds:
			f()
		default:
		}
		for {
			r, _, _ := procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, pmRemove)
			if r == 0 {
				break
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
		// Stay above other topmost windows (taskbar, apps that set topmost).
		if time.Since(lastRaise) > 500*time.Millisecond {
			if d.locked.Load() && d.hwnd != 0 {
				x, y, w, h := virtualScreen()
				procSetWindowPos.Call(d.hwnd, hwndTopmost, uintptr(x), uintptr(y), uintptr(w), uintptr(h), swpShowWindow)
				procSetForegroundWindow.Call(d.hwnd)
			}
			if d.banner != 0 {
				procSetWindowPos.Call(d.banner, hwndTopmost, 0, 0, 0, 0, swpShowWindow|swpNoActivate|0x0001|0x0002) // NOSIZE|NOMOVE
			}
			lastRaise = time.Now()
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (d *winDesktop) do(f func() error) error {
	done := make(chan error, 1)
	select {
	case d.cmds <- func() { done <- f() }:
	case <-d.quit:
		return errors.New("desktop closed")
	}
	return <-done
}

func virtualScreen() (x, y, w, h int32) {
	gx, _, _ := procGetSystemMetrics.Call(smXVirtual)
	gy, _, _ := procGetSystemMetrics.Call(smYVirtual)
	gw, _, _ := procGetSystemMetrics.Call(smCXVirtual)
	gh, _, _ := procGetSystemMetrics.Call(smCYVirtual)
	return int32(gx), int32(gy), int32(gw), int32(gh)
}

func (d *winDesktop) Lock(message string) error {
	return d.do(func() error {
		d.message = message
		if d.hwnd == 0 {
			x, y, w, h := virtualScreen()
			inst, _, _ := procGetModuleHandleW.Call(0)
			hwnd, _, err := procCreateWindowExW.Call(wsExTopmost|wsExToolWindow, uintptr(unsafe.Pointer(className)), 0,
				wsPopup|wsVisible, uintptr(x), uintptr(y), uintptr(w), uintptr(h), 0, 0, inst, 0)
			if hwnd == 0 {
				return err
			}
			d.hwnd = hwnd
		}
		if d.hook == 0 {
			inst, _, _ := procGetModuleHandleW.Call(0)
			d.hook, _, _ = procSetWindowsHookExW.Call(whKeyboardLL, kbdHookCB, inst, 0)
		}
		d.locked.Store(true)
		procInvalidateRect.Call(d.hwnd, 0, 1)
		return nil
	})
}

func (d *winDesktop) Unlock() error {
	return d.do(func() error {
		d.locked.Store(false)
		if d.hook != 0 {
			procUnhookWindowsHookEx.Call(d.hook)
			d.hook = 0
		}
		if d.hwnd != 0 {
			procDestroyWindow.Call(d.hwnd)
			d.hwnd = 0
		}
		return nil
	})
}

func (d *winDesktop) Close() error {
	d.Unlock()
	d.Banner("")
	d.SetAwake(false)
	select {
	case <-d.quit:
	default:
		close(d.quit)
	}
	return nil
}

// keyboardHook swallows every key while locked (Win, Alt+Tab, Alt+F4…).
// Ctrl+Alt+Del is handled by the OS and cannot be blocked.
func keyboardHook(code, wparam, lparam uintptr) uintptr {
	if d := activeDesktop.Load(); d != nil && int32(code) >= 0 && d.locked.Load() {
		return 1
	}
	r, _, _ := procCallNextHookEx.Call(0, code, wparam, lparam)
	return r
}

func wndProc(hwnd, message, wparam, lparam uintptr) uintptr {
	switch uint32(message) {
	case wmClose:
		return 0 // ignore Alt+F4 / close requests
	case wmEraseBkgnd:
		return 1 // painted fully in WM_PAINT
	case wmPaint:
		if d := activeDesktop.Load(); d != nil {
			if hwnd == d.banner {
				d.paintBanner(hwnd)
			} else {
				d.paint(hwnd)
			}
			return 0
		}
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, message, wparam, lparam)
	return r
}

// paint fills black and centres the text on the primary monitor, which sits
// at (0,0) in virtual-screen coordinates.
func (d *winDesktop) paint(hwnd uintptr) {
	var ps paintStruct
	hdc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	defer procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))

	var rc rect
	procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
	brush, _, _ := procGetStockObject.Call(blackBrush)
	procFillRect.Call(hdc, uintptr(unsafe.Pointer(&rc)), brush)

	vx, vy, _, _ := virtualScreen()
	cx, _, _ := procGetSystemMetrics.Call(smCXScreen)
	cy, _, _ := procGetSystemMetrics.Call(smCYScreen)
	left, top := -vx, -vy
	right, bottom := left+int32(cx), top+int32(cy)
	mid := (top + bottom) / 2

	procSetBkMode.Call(hdc, transparent)
	procSetTextColor.Call(hdc, 0x00FFFFFF)
	face := windows.StringToUTF16Ptr("Segoe UI")

	drawLine := func(text string, height int32, weight int32, r rect) {
		f, _, _ := procCreateFontW.Call(fontHeight(height), 0, 0, 0, uintptr(weight), 0, 0, 0, 1, 0, 0, 5, 0, uintptr(unsafe.Pointer(face)))
		old, _, _ := procSelectObject.Call(hdc, f)
		t := windows.StringToUTF16Ptr(text)
		procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(t)), ^uintptr(0), uintptr(unsafe.Pointer(&r)), dtCenter|dtWordBreak)
		procSelectObject.Call(hdc, old)
		procDeleteObject.Call(f)
	}
	message := d.message
	if message == "" {
		message = "Please wait..."
	}
	drawLine("COMPUTER LOCKED", 72, 700, rect{left, mid - 110, right, mid - 10})
	drawLine(message, 32, 400, rect{left + 80, mid + 20, right - 80, bottom - 40})
}
