//go:build windows

package platform

import (
	"errors"
	"fmt"
	"image"
	"runtime"
	"sync"
	"unsafe"

	"github.com/icarrr/proctornode/internal/protocol"
)

var (
	procGetDC              = user32.NewProc("GetDC")
	procReleaseDC          = user32.NewProc("ReleaseDC")
	procSendInput          = user32.NewProc("SendInput")
	procGetCursorPos       = user32.NewProc("GetCursorPos")
	procCreateCompatibleDC = gdi32.NewProc("CreateCompatibleDC")
	procCreateDIBSection   = gdi32.NewProc("CreateDIBSection")
	procBitBlt             = gdi32.NewProc("BitBlt")
	procGdiFlush           = gdi32.NewProc("GdiFlush")
	procDeleteDC           = gdi32.NewProc("DeleteDC")
	procCreateSolidBrush   = gdi32.NewProc("CreateSolidBrush")
)

const (
	srcCopy    = 0x00CC0020
	captureBlt = 0x40000000
	dibRGB     = 0

	inputMouse    = 0
	inputKeyboard = 1

	mouseMove       = 0x0001
	mouseLeftDown   = 0x0002
	mouseLeftUp     = 0x0004
	mouseRightDown  = 0x0008
	mouseRightUp    = 0x0010
	mouseMiddleDown = 0x0020
	mouseMiddleUp   = 0x0040
	mouseWheel      = 0x0800
	mouseVirtual    = 0x4000
	mouseAbsolute   = 0x8000

	keyExtended = 0x0001
	keyUp       = 0x0002

	wsExNoActivate = 0x08000000
	swpNoActivate  = 0x0010
	dtEndEllipsis  = 0x8000
)

type bitmapInfoHeader struct {
	Size          uint32
	Width         int32
	Height        int32
	Planes        uint16
	BitCount      uint16
	Compression   uint32
	SizeImage     uint32
	XPelsPerMeter int32
	YPelsPerMeter int32
	ClrUsed       uint32
	ClrImportant  uint32
}

// mouseInputT and keybdInputT are INPUT structs (40 bytes on 64-bit).
type mouseInputT struct {
	Type      uint32
	_         uint32
	Dx, Dy    int32
	MouseData uint32
	Flags     uint32
	Time      uint32
	_         uint32
	ExtraInfo uintptr
}

type keybdInputT struct {
	Type      uint32
	_         uint32
	Vk        uint16
	Scan      uint16
	Flags     uint32
	Time      uint32
	_         uint32
	ExtraInfo uintptr
	_         [8]byte
}

// gdiCapturer keeps DCs and the bitmap between frames.
type gdiCapturer struct {
	mu     sync.Mutex
	w, h   int32
	memDC  uintptr
	bitmap uintptr
	buf    []byte // the bitmap's own pixels (BGRA), owned by GDI
}

var capturer gdiCapturer

func (d *winDesktop) Capture() (*image.RGBA, error) {
	c := &capturer
	c.mu.Lock()
	defer c.mu.Unlock()
	// ReleaseDC must run on the thread that called GetDC, and GDI batches per thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	x, y, w, h := virtualScreen()
	if w <= 0 || h <= 0 {
		return nil, errors.New("no screen")
	}
	screen, _, _ := procGetDC.Call(0)
	if screen == 0 {
		return nil, errors.New("screen not available")
	}
	defer procReleaseDC.Call(0, screen)

	if c.memDC == 0 || c.w != w || c.h != h {
		c.release()
		if err := c.alloc(screen, w, h); err != nil {
			c.release()
			return nil, err
		}
	}
	if r, _, _ := procBitBlt.Call(c.memDC, 0, 0, uintptr(w), uintptr(h), screen, uintptr(x), uintptr(y), srcCopy|captureBlt); r == 0 {
		// Happens on the secure desktop (UAC prompt, Ctrl+Alt+Del, lock screen).
		c.release() // the next attempt starts with new GDI objects
		return nil, errors.New("screen not available (secure desktop or locked workstation)")
	}
	procGdiFlush.Call() // finish drawing before reading the pixels

	img := image.NewRGBA(image.Rect(0, 0, int(w), int(h)))
	src, dst := c.buf, img.Pix
	for i := 0; i < len(src); i += 4 {
		dst[i], dst[i+1], dst[i+2], dst[i+3] = src[i+2], src[i+1], src[i], 0xFF // BGRA → RGBA
	}
	return img, nil
}

// alloc creates the memory DC and a DIB section, a bitmap whose pixels are
// readable at c.buf. That avoids GetDIBits, which may fail on a bitmap that is
// selected into a DC. On error the caller releases what was created.
func (c *gdiCapturer) alloc(screen uintptr, w, h int32) error {
	if c.memDC, _, _ = procCreateCompatibleDC.Call(screen); c.memDC == 0 {
		return errors.New("CreateCompatibleDC failed")
	}
	bi := struct {
		H      bitmapInfoHeader
		Colors [1]uint32
	}{H: bitmapInfoHeader{Width: w, Height: -h /* top-down */, Planes: 1, BitCount: 32}}
	bi.H.Size = uint32(unsafe.Sizeof(bi.H))
	var bits unsafe.Pointer
	var err error
	c.bitmap, _, err = procCreateDIBSection.Call(screen, uintptr(unsafe.Pointer(&bi)), dibRGB, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if c.bitmap == 0 || bits == nil {
		return fmt.Errorf("CreateDIBSection %dx%d: %v", w, h, err)
	}
	if r, _, _ := procSelectObject.Call(c.memDC, c.bitmap); r == 0 {
		return errors.New("SelectObject failed for the capture bitmap")
	}
	c.w, c.h = w, h
	c.buf = unsafe.Slice((*byte)(bits), int(w)*int(h)*4)
	return nil
}

func (c *gdiCapturer) release() {
	c.buf = nil // freed with the bitmap
	// DC first: a bitmap must not be deleted while selected into one.
	if c.memDC != 0 {
		procDeleteDC.Call(c.memDC)
		c.memDC = 0
	}
	if c.bitmap != 0 {
		procDeleteObject.Call(c.bitmap)
		c.bitmap = 0
	}
}

func (d *winDesktop) Inject(ev protocol.InputEvent) error {
	switch ev.Kind {
	case protocol.InputMove, protocol.InputDown, protocol.InputUp:
		flags := uint32(mouseMove | mouseAbsolute | mouseVirtual)
		if ev.Kind != protocol.InputMove {
			down := ev.Kind == protocol.InputDown
			switch ev.Button {
			case 0:
				flags |= pick(down, mouseLeftDown, mouseLeftUp)
			case 1:
				flags |= pick(down, mouseMiddleDown, mouseMiddleUp)
			case 2:
				flags |= pick(down, mouseRightDown, mouseRightUp)
			default:
				return fmt.Errorf("unknown button %d", ev.Button)
			}
		}
		in := mouseInputT{Type: inputMouse, Dx: norm(ev.X), Dy: norm(ev.Y), Flags: flags}
		return sendInput(unsafe.Pointer(&in), unsafe.Sizeof(in))
	case protocol.InputWheel:
		in := mouseInputT{Type: inputMouse, MouseData: uint32(int32(ev.Delta * 120)), Flags: mouseWheel}
		return sendInput(unsafe.Pointer(&in), unsafe.Sizeof(in))
	case protocol.InputKey:
		k, ok := vkByCode[ev.Code]
		if !ok {
			return fmt.Errorf("unmapped key %q", ev.Code)
		}
		in := keybdInputT{Type: inputKeyboard, Vk: k.vk}
		if k.extended {
			in.Flags |= keyExtended
		}
		if !ev.Down {
			in.Flags |= keyUp
		}
		return sendInput(unsafe.Pointer(&in), unsafe.Sizeof(in))
	}
	return fmt.Errorf("unknown input kind %q", ev.Kind)
}

// fontHeight returns -px as a uintptr argument: a negative CreateFontW height
// selects by character height. Converting a variable sign-extends, and the
// API reads the low 32 bits.
func fontHeight(px int32) uintptr {
	h := -px
	return uintptr(h)
}

func pick(c bool, a, b uint32) uint32 {
	if c {
		return a
	}
	return b
}

// norm maps 0..1 to the 0..65535 absolute coordinate space of the virtual desktop.
func norm(v float64) int32 {
	v = min(max(v, 0), 1)
	return int32(v * 65535)
}

func sendInput(in unsafe.Pointer, size uintptr) error {
	if n, _, err := procSendInput.Call(1, uintptr(in), size); n != 1 {
		return fmt.Errorf("SendInput: %v", err)
	}
	return nil
}

// Banner shows a red, non-activating, always-on-top strip at the top of the
// primary screen while a remote session is active (PRD §7).
func (d *winDesktop) Banner(text string) error {
	return d.do(func() error {
		d.bannerText = text
		if text == "" {
			if d.banner != 0 {
				procDestroyWindow.Call(d.banner)
				d.banner = 0
			}
			return nil
		}
		cx, _, _ := procGetSystemMetrics.Call(smCXScreen)
		// shortcut: width estimated at ~11 px per character of Segoe UI 20 (too-long text ends in "…"); measure with DT_CALCRECT if it looks off on high-DPI screens.
		bw := uintptr(len([]rune(text)))*11 + 48
		bw = min(max(bw, 560), cx)
		const bh = 44
		if d.banner == 0 {
			inst, _, _ := procGetModuleHandleW.Call(0)
			hwnd, _, err := procCreateWindowExW.Call(wsExTopmost|wsExToolWindow|wsExNoActivate,
				uintptr(unsafe.Pointer(className)), 0, wsPopup|wsVisible,
				(cx-bw)/2, 0, bw, bh, 0, 0, inst, 0)
			if hwnd == 0 {
				return err
			}
			d.banner = hwnd
		} else {
			procSetWindowPos.Call(d.banner, hwndTopmost, (cx-bw)/2, 0, bw, bh, swpShowWindow|swpNoActivate)
		}
		procInvalidateRect.Call(d.banner, 0, 1)
		return nil
	})
}

// paintBanner draws the banner; called from WM_PAINT on the UI thread.
func (d *winDesktop) paintBanner(hwnd uintptr) {
	var ps paintStruct
	hdc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	defer procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	var rc rect
	procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
	brush, _, _ := procCreateSolidBrush.Call(0x002626DC) // COLORREF is 0x00BBGGRR
	procFillRect.Call(hdc, uintptr(unsafe.Pointer(&rc)), brush)
	procDeleteObject.Call(brush)
	procSetBkMode.Call(hdc, transparent)
	procSetTextColor.Call(hdc, 0x00FFFFFF)
	face := stringPtr("Segoe UI")
	f, _, _ := procCreateFontW.Call(fontHeight(20), 0, 0, 0, 600, 0, 0, 0, 1, 0, 0, 5, 0, uintptr(unsafe.Pointer(face)))
	old, _, _ := procSelectObject.Call(hdc, f)
	t := stringPtr(d.bannerText)
	procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(t)), ^uintptr(0), uintptr(unsafe.Pointer(&rc)), dtCenter|dtVCenter|dtSingleLine|dtEndEllipsis)
	procSelectObject.Call(hdc, old)
	procDeleteObject.Call(f)
}

// CursorPos reports the pointer position relative to the virtual screen.
func (d *winDesktop) CursorPos() (float64, float64, error) {
	var pt struct{ X, Y int32 }
	if r, _, err := procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt))); r == 0 {
		return 0, 0, fmt.Errorf("GetCursorPos: %v", err)
	}
	x, y, w, h := virtualScreen()
	return float64(pt.X-x) / float64(w-1), float64(pt.Y-y) / float64(h-1), nil
}
