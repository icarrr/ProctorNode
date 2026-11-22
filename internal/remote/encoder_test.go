package remote

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"testing"

	"github.com/icarrr/proctornode/internal/protocol"
)

func solid(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), image.NewUniform(c), image.Point{}, draw.Src)
	return img
}

// compose decodes frames onto a canvas, like the browser does.
func compose(t *testing.T, canvas *image.RGBA, frames [][]byte) {
	t.Helper()
	for _, f := range frames {
		h, body, err := protocol.ParseFrame(f)
		if err != nil {
			t.Fatal(err)
		}
		tile, err := jpeg.Decode(bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if tile.Bounds().Dx() != int(h.W) || tile.Bounds().Dy() != int(h.H) {
			t.Fatalf("tile size %v vs header %dx%d", tile.Bounds(), h.W, h.H)
		}
		draw.Draw(canvas, image.Rect(int(h.X), int(h.Y), int(h.X+h.W), int(h.Y+h.H)), tile, image.Point{}, draw.Src)
	}
}

func near(a, b color.RGBA) bool {
	d := func(x, y uint8) int {
		if x > y {
			return int(x - y)
		}
		return int(y - x)
	}
	return d(a.R, b.R) < 12 && d(a.G, b.G) < 12 && d(a.B, b.B) < 12
}

func TestEncoderSendsOnlyChangedTiles(t *testing.T) {
	const w, h = 200, 130 // not multiples of 64: edge tiles are partial
	tilesX, tilesY := (w+TileSize-1)/TileSize, (h+TileSize-1)/TileSize
	enc := &Encoder{Quality: 90}
	blue := color.RGBA{20, 40, 200, 255}
	frame := solid(w, h, blue)

	first, err := enc.Encode(frame, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != tilesX*tilesY {
		t.Fatalf("first frame: %d tiles, want %d (implicit keyframe)", len(first), tilesX*tilesY)
	}

	same, _ := enc.Encode(frame, false)
	if len(same) != 0 {
		t.Fatalf("unchanged frame produced %d tiles", len(same))
	}

	// Change a small area inside tile (1,1) only.
	red := color.RGBA{220, 30, 30, 255}
	draw.Draw(frame, image.Rect(70, 70, 90, 90), image.NewUniform(red), image.Point{}, draw.Src)
	diff, _ := enc.Encode(frame, false)
	if len(diff) != 1 {
		t.Fatalf("one changed tile produced %d tiles", len(diff))
	}
	hdr, _, _ := protocol.ParseFrame(diff[0])
	if hdr.X != 64 || hdr.Y != 64 || hdr.W != 64 || hdr.H != 64 || hdr.Seq != 3 {
		t.Fatalf("header: %+v", hdr)
	}

	// Composing all frames reproduces the source (within JPEG tolerance).
	canvas := image.NewRGBA(frame.Bounds())
	compose(t, canvas, first)
	compose(t, canvas, diff)
	for _, p := range []image.Point{{5, 5}, {80, 80}, {199, 129}, {150, 100}} {
		if got, want := canvas.RGBAAt(p.X, p.Y), frame.RGBAAt(p.X, p.Y); !near(got, want) {
			t.Errorf("pixel %v = %v want %v", p, got, want)
		}
	}

	// Forced keyframe resends everything; a size change does too.
	if key, _ := enc.Encode(frame, true); len(key) != tilesX*tilesY {
		t.Errorf("keyframe: %d tiles", len(key))
	}
	if resized, _ := enc.Encode(solid(64, 64, blue), false); len(resized) != 1 {
		t.Errorf("resized: %d tiles", len(resized))
	}
}

func TestScale(t *testing.T) {
	src := solid(1920, 1080, color.RGBA{1, 2, 3, 255})
	got := Scale(src, 640, nil)
	if got.Bounds().Dx() != 640 || got.Bounds().Dy() != 360 {
		t.Fatalf("scaled to %v", got.Bounds())
	}
	if Scale(src, 4000, nil) != src {
		t.Fatal("upscaled")
	}
	reused := Scale(src, 640, got)
	if reused != got {
		t.Fatal("destination buffer not reused")
	}
}

func TestProfileOrder(t *testing.T) {
	if !Focus.Better(Thumb) || Thumb.Better(Focus) {
		t.Fatal("focus should outrank thumb")
	}
}

// noisy fills img with a pseudo-random pattern so JPEG has real work to do.
func noisy(img *image.RGBA, seed uint32) {
	x := seed | 1
	for i := range img.Pix {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		img.Pix[i] = uint8(x)
	}
}

func BenchmarkKeyframe1280x720(b *testing.B) {
	img := image.NewRGBA(image.Rect(0, 0, 1280, 720))
	noisy(img, 1)
	enc := &Encoder{Quality: Focus.Quality}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		enc.Encode(img, true)
	}
}

// Typical exam screen: one small region changes per frame.
func BenchmarkSmallChange1280x720(b *testing.B) {
	img := image.NewRGBA(image.Rect(0, 0, 1280, 720))
	noisy(img, 1)
	enc := &Encoder{Quality: Focus.Quality}
	enc.Encode(img, true)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		img.Pix[(300*1280+400)*4] ^= 0xFF
		enc.Encode(img, false)
	}
}

func BenchmarkScale1920to1280(b *testing.B) {
	src := image.NewRGBA(image.Rect(0, 0, 1920, 1080))
	noisy(src, 2)
	var dst *image.RGBA
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		dst = Scale(src, 1280, dst)
	}
}
