//go:build linux

package platform

import (
	"errors"
	"fmt"
	"image"
	"image/color"
	"time"

	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"

	"github.com/icarrr/proctornode/internal/protocol"
)

// X11 core event codes used with XTest FakeInput.
const (
	xKeyPress      = 2
	xKeyRelease    = 3
	xButtonPress   = 4
	xButtonRelease = 5
	xMotionNotify  = 6
)

// initInput enables XTest and builds the keysym → keycode table.
func (d *x11Desktop) initInput() {
	if err := xtest.Init(d.conn); err != nil {
		return
	}
	setup := xproto.Setup(d.conn)
	count := byte(setup.MaxKeycode - setup.MinKeycode + 1)
	reply, err := xproto.GetKeyboardMapping(d.conn, setup.MinKeycode, count).Reply()
	if err != nil || reply.KeysymsPerKeycode == 0 {
		return
	}
	d.keycodes = map[uint32]byte{}
	per := int(reply.KeysymsPerKeycode)
	for i := 0; i < int(count); i++ {
		for j := 0; j < per; j++ {
			sym := uint32(reply.Keysyms[i*per+j])
			if _, seen := d.keycodes[sym]; sym != 0 && !seen {
				d.keycodes[sym] = byte(int(setup.MinKeycode) + i)
			}
		}
	}
	d.inputOK = true
}

func (d *x11Desktop) Capture() (*image.RGBA, error) {
	s := d.screen
	w, h := int(s.WidthInPixels), int(s.HeightInPixels)
	reply, err := xproto.GetImage(d.conn, xproto.ImageFormatZPixmap, xproto.Drawable(s.Root),
		0, 0, uint16(w), uint16(h), 0xFFFFFFFF).Reply()
	if err != nil {
		return nil, fmt.Errorf("GetImage: %w", err)
	}
	if len(reply.Data) < w*h*4 {
		return nil, errors.New("unsupported screen format (expected 32 bits per pixel)")
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	src, dst := reply.Data, img.Pix
	for i := 0; i < w*h*4; i += 4 {
		dst[i], dst[i+1], dst[i+2], dst[i+3] = src[i+2], src[i+1], src[i], 0xFF // BGRX → RGBA
	}
	return img, nil
}

func (d *x11Desktop) Inject(ev protocol.InputEvent) error {
	if !d.inputOK {
		return ErrUnsupported
	}
	root := d.screen.Root
	x := int16(min(max(ev.X, 0), 1) * float64(d.screen.WidthInPixels-1))
	y := int16(min(max(ev.Y, 0), 1) * float64(d.screen.HeightInPixels-1))
	fake := func(typ, detail byte) {
		xtest.FakeInput(d.conn, typ, detail, 0, root, x, y, 0)
	}
	switch ev.Kind {
	case protocol.InputMove:
		fake(xMotionNotify, 0)
	case protocol.InputDown, protocol.InputUp:
		button := map[int]byte{0: 1, 1: 2, 2: 3}[ev.Button]
		if button == 0 {
			return fmt.Errorf("unknown button %d", ev.Button)
		}
		fake(xMotionNotify, 0)
		if ev.Kind == protocol.InputDown {
			fake(xButtonPress, button)
		} else {
			fake(xButtonRelease, button)
		}
	case protocol.InputWheel:
		button := byte(4) // up
		n := ev.Delta
		if n < 0 {
			button, n = 5, -n
		}
		for i := 0; i < min(n, 10); i++ {
			fake(xButtonPress, button)
			fake(xButtonRelease, button)
		}
	case protocol.InputKey:
		sym, ok := keysymByCode[ev.Code]
		if !ok {
			return fmt.Errorf("unmapped key %q", ev.Code)
		}
		code, ok := d.keycodes[sym]
		if !ok {
			return fmt.Errorf("no keycode for %q on this keyboard", ev.Code)
		}
		if ev.Down {
			fake(xKeyPress, code)
		} else {
			fake(xKeyRelease, code)
		}
	default:
		return fmt.Errorf("unknown input kind %q", ev.Kind)
	}
	d.conn.Sync()
	return nil
}

// Banner shows a red strip at the top centre of the screen; "" hides it.
func (d *x11Desktop) Banner(text string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if text == "" {
		if d.banner != 0 {
			close(d.bannerStop)
			xproto.DestroyWindow(d.conn, d.banner)
			d.banner = 0
		}
		return nil
	}
	img := renderTextOn(text, 2, color.RGBA{0xDC, 0x26, 0x26, 0xFF})
	const pad = 12
	bw, bh := img.Bounds().Dx()+2*pad, img.Bounds().Dy()+2*pad
	s := d.screen
	x := max((int(s.WidthInPixels)-bw)/2, 0)
	if d.banner != 0 {
		// New text (a message replacing remote assistance or back): refit the strip.
		xproto.ConfigureWindow(d.conn, d.banner, xproto.ConfigWindowX|xproto.ConfigWindowWidth|xproto.ConfigWindowHeight,
			[]uint32{uint32(x), uint32(bw), uint32(bh)})
	}
	if d.banner == 0 {
		win, err := xproto.NewWindowId(d.conn)
		if err != nil {
			return err
		}
		err = xproto.CreateWindowChecked(d.conn, s.RootDepth, win, s.Root, int16(x), 0, uint16(bw), uint16(bh), 0,
			xproto.WindowClassInputOutput, s.RootVisual,
			xproto.CwBackPixel|xproto.CwOverrideRedirect|xproto.CwEventMask,
			[]uint32{0xDC2626, 1, xproto.EventMaskExposure}).Check()
		if err != nil {
			return fmt.Errorf("create banner: %w", err)
		}
		xproto.MapWindow(d.conn, win)
		d.banner = win
		d.bannerStop = make(chan struct{})
		go d.keepBannerOnTop(d.bannerStop)
	}
	d.bannerImg = img
	d.drawBanner()
	return nil
}

func (d *x11Desktop) keepBannerOnTop(stop chan struct{}) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			d.mu.Lock()
			if d.banner != 0 {
				xproto.ConfigureWindow(d.conn, d.banner, xproto.ConfigWindowStackMode, []uint32{xproto.StackModeAbove})
				d.drawBanner()
			}
			d.mu.Unlock()
		}
	}
}

// drawBanner paints the banner text. Caller holds mu.
func (d *x11Desktop) drawBanner() {
	if d.banner == 0 || d.bannerImg == nil {
		return
	}
	if d.bannerGC == 0 {
		gc, err := xproto.NewGcontextId(d.conn)
		if err != nil {
			return
		}
		xproto.CreateGC(d.conn, gc, xproto.Drawable(d.banner), 0, nil)
		d.bannerGC = gc
	}
	d.putImageOn(d.banner, d.bannerGC, d.bannerImg, 12, 12)
}

// CursorPos reports the pointer position relative to the root window.
func (d *x11Desktop) CursorPos() (float64, float64, error) {
	r, err := xproto.QueryPointer(d.conn, d.screen.Root).Reply()
	if err != nil {
		return 0, 0, err
	}
	return float64(r.RootX) / float64(d.screen.WidthInPixels-1), float64(r.RootY) / float64(d.screen.HeightInPixels-1), nil
}
