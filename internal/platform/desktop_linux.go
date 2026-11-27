//go:build linux

package platform

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"sync"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"

	"github.com/icarrr/proctornode/internal/helperipc"
)

// x11Desktop draws the lock overlay as a fullscreen override-redirect window
// with keyboard and pointer grabs. Grabs are strong on X11: other clients
// receive no input while they are held.
type x11Desktop struct {
	conn   *xgb.Conn
	screen *xproto.ScreenInfo

	mu      sync.Mutex
	win     xproto.Window
	gc      xproto.Gcontext
	message string
	stop    chan struct{}
	closed  bool

	inputOK  bool
	keycodes map[uint32]byte

	banner     xproto.Window
	bannerGC   xproto.Gcontext
	bannerImg  *image.RGBA
	bannerStop chan struct{}

	awakeStop chan struct{} // keep-awake ticker (SetAwake); guarded by mu
	dpmsWasOn bool
}

func newX11Desktop() (Desktop, error) {
	conn, err := xgb.NewConn()
	if err != nil {
		return nil, fmt.Errorf("connect to X display: %w", err)
	}
	d := &x11Desktop{conn: conn, screen: xproto.Setup(conn).DefaultScreen(conn)}
	d.initInput()
	go d.events()
	return d, nil
}

func (d *x11Desktop) Caps() helperipc.Caps {
	return helperipc.Caps{Lock: true, Screen: true, Input: d.inputOK}
}

// events redraws on Expose; it ends when the connection closes.
func (d *x11Desktop) events() {
	for {
		ev, err := d.conn.WaitForEvent()
		if ev == nil && err == nil {
			return
		}
		if e, ok := ev.(xproto.ExposeEvent); ok {
			d.mu.Lock()
			if e.Window == d.banner {
				d.drawBanner()
			} else {
				d.redraw()
			}
			d.mu.Unlock()
		}
	}
}

func (d *x11Desktop) Lock(message string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.message = message
	if d.win != 0 {
		d.redraw()
		return nil
	}
	win, err := xproto.NewWindowId(d.conn)
	if err != nil {
		return err
	}
	s := d.screen
	// Value order must follow mask bit order: BackPixel, OverrideRedirect, EventMask.
	err = xproto.CreateWindowChecked(d.conn, s.RootDepth, win, s.Root, 0, 0, s.WidthInPixels, s.HeightInPixels, 0,
		xproto.WindowClassInputOutput, s.RootVisual,
		xproto.CwBackPixel|xproto.CwOverrideRedirect|xproto.CwEventMask,
		[]uint32{s.BlackPixel, 1, xproto.EventMaskExposure | xproto.EventMaskKeyPress | xproto.EventMaskButtonPress}).Check()
	if err != nil {
		return fmt.Errorf("create lock window: %w", err)
	}
	gc, err := xproto.NewGcontextId(d.conn)
	if err != nil {
		return err
	}
	xproto.CreateGC(d.conn, gc, xproto.Drawable(win), xproto.GcForeground, []uint32{s.WhitePixel})
	xproto.MapWindow(d.conn, win)
	d.win, d.gc = win, gc
	d.stop = make(chan struct{})
	d.raiseAndGrab()
	go d.keepOnTop(d.stop)
	return nil
}

// keepOnTop re-raises the window and re-takes the grabs, which another
// client (a menu, a screensaver) may have taken while we were locked.
func (d *x11Desktop) keepOnTop(stop chan struct{}) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			d.mu.Lock()
			if d.win != 0 {
				d.raiseAndGrab()
			}
			d.mu.Unlock()
		}
	}
}

func (d *x11Desktop) raiseAndGrab() {
	xproto.ConfigureWindow(d.conn, d.win, xproto.ConfigWindowStackMode, []uint32{xproto.StackModeAbove})
	xproto.GrabKeyboard(d.conn, false, d.win, xproto.TimeCurrentTime, xproto.GrabModeAsync, xproto.GrabModeAsync)
	xproto.GrabPointer(d.conn, false, d.win, 0, xproto.GrabModeAsync, xproto.GrabModeAsync,
		d.win, xproto.CursorNone, xproto.TimeCurrentTime)
}

func (d *x11Desktop) Unlock() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.win == 0 {
		return nil
	}
	close(d.stop)
	xproto.UngrabKeyboard(d.conn, xproto.TimeCurrentTime)
	xproto.UngrabPointer(d.conn, xproto.TimeCurrentTime)
	xproto.FreeGC(d.conn, d.gc)
	err := xproto.DestroyWindowChecked(d.conn, d.win).Check()
	d.win, d.gc = 0, 0
	return err
}

func (d *x11Desktop) Close() error {
	d.Unlock()
	d.Banner("")
	d.SetAwake(false)
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.closed {
		d.closed = true
		d.conn.Close()
	}
	return nil
}

// redraw paints the two text lines centred on the screen. Caller holds mu.
func (d *x11Desktop) redraw() {
	if d.win == 0 {
		return
	}
	msg := d.message
	if msg == "" {
		msg = "Please wait..."
	}
	w, h := int(d.screen.WidthInPixels), int(d.screen.HeightInPixels)
	title := renderText("COMPUTER LOCKED", 6)
	sub := renderText(msg, 3)
	d.putImage(title, (w-title.Bounds().Dx())/2, h/2-title.Bounds().Dy()-20)
	d.putImage(sub, (w-sub.Bounds().Dx())/2, h/2+20)
}

func (d *x11Desktop) putImage(img *image.RGBA, x, y int) {
	d.putImageOn(d.win, d.gc, img, x, y)
}

// putImageOn uploads img as 32bpp BGRX, in row chunks small enough for a
// single X request without BIG-REQUESTS.
func (d *x11Desktop) putImageOn(win xproto.Window, gc xproto.Gcontext, img *image.RGBA, x, y int) {
	b := img.Bounds()
	rowBytes := b.Dx() * 4
	rowsPerChunk := max(1, 200_000/rowBytes)
	for y0 := 0; y0 < b.Dy(); y0 += rowsPerChunk {
		rows := min(rowsPerChunk, b.Dy()-y0)
		data := make([]byte, 0, rows*rowBytes)
		for yy := y0; yy < y0+rows; yy++ {
			for xx := 0; xx < b.Dx(); xx++ {
				c := img.RGBAAt(xx, yy)
				data = append(data, c.B, c.G, c.R, 0)
			}
		}
		xproto.PutImage(d.conn, xproto.ImageFormatZPixmap, xproto.Drawable(win), gc,
			uint16(b.Dx()), uint16(rows), int16(x), int16(y+y0), 0, d.screen.RootDepth, data)
	}
}

// renderText draws s in the built-in bitmap font, scaled up by an integer
// factor (white on black).
func renderText(s string, scale int) *image.RGBA {
	return renderTextOn(s, scale, color.RGBA{0, 0, 0, 0xFF})
}

// renderTextOn draws white text on the given background colour.
func renderTextOn(s string, scale int, bg color.RGBA) *image.RGBA {
	face := basicfont.Face7x13
	width := font.MeasureString(face, s).Ceil()
	small := image.NewRGBA(image.Rect(0, 0, max(width, 1), 13))
	draw.Draw(small, small.Bounds(), image.NewUniform(bg), image.Point{}, draw.Src)
	dr := font.Drawer{Dst: small, Src: image.NewUniform(color.White), Face: face, Dot: fixed.P(0, 11)}
	dr.DrawString(s)

	big := image.NewRGBA(image.Rect(0, 0, small.Bounds().Dx()*scale, 13*scale))
	for y := 0; y < big.Bounds().Dy(); y++ {
		for x := 0; x < big.Bounds().Dx(); x++ {
			big.SetRGBA(x, y, small.RGBAAt(x/scale, y/scale))
		}
	}
	return big
}
