// Package remote holds the screen-streaming pieces shared by the agent
// helper and the console: stream profiles and the tile-diff encoder.
package remote

import (
	"bytes"
	"image"
	"image/jpeg"

	"golang.org/x/image/draw"

	"github.com/icarrr/proctornode/internal/protocol"
)

// Profile is a capture quality level (PRD §12).
type Profile struct {
	Name    string `json:"name"`
	Width   int    `json:"width"`
	FPS     int    `json:"fps"`
	Quality int    `json:"quality"`
}

var (
	// Thumb is for the Screen Wall: many small, slow streams.
	Thumb = Profile{Name: "thumb", Width: 640, FPS: 5, Quality: 55}
	// Focus is for one device being watched or controlled.
	Focus = Profile{Name: "focus", Width: 1280, FPS: 15, Quality: 70}
)

// Better reports whether p asks for more than q.
func (p Profile) Better(q Profile) bool { return p.Width*p.FPS > q.Width*q.FPS }

// TileSize is the edge length of the comparison grid.
const TileSize = 64

// Encoder turns successive frames into JPEG tiles, emitting only tiles that
// changed since the previous frame. Not safe for concurrent use.
type Encoder struct {
	Quality int
	prev    *image.RGBA
	seq     uint32
}

// Encode returns binary frames (protocol.FrameHeader + JPEG) for the tiles
// of img that differ from the previous frame, or all tiles when keyframe is
// set or the size changed. img is copied; the caller may reuse it.
func (e *Encoder) Encode(img *image.RGBA, keyframe bool) ([][]byte, error) {
	b := img.Bounds()
	if e.prev == nil || e.prev.Bounds() != b {
		keyframe = true
		e.prev = image.NewRGBA(b)
	}
	e.seq++
	q := e.Quality
	if q <= 0 || q > 100 {
		q = 70
	}

	var out [][]byte
	var buf bytes.Buffer
	for ty := b.Min.Y; ty < b.Max.Y; ty += TileSize {
		for tx := b.Min.X; tx < b.Max.X; tx += TileSize {
			r := image.Rect(tx, ty, min(tx+TileSize, b.Max.X), min(ty+TileSize, b.Max.Y))
			if !keyframe && sameTile(img, e.prev, r) {
				continue
			}
			buf.Reset()
			buf.Write(protocol.FrameHeader{
				Kind: protocol.FrameScreenTile, Seq: e.seq,
				X: uint16(r.Min.X - b.Min.X), Y: uint16(r.Min.Y - b.Min.Y),
				W: uint16(r.Dx()), H: uint16(r.Dy()),
			}.MarshalBinary())
			if err := jpeg.Encode(&buf, img.SubImage(r), &jpeg.Options{Quality: q}); err != nil {
				return nil, err
			}
			out = append(out, append([]byte(nil), buf.Bytes()...))
		}
	}
	copy(e.prev.Pix, img.Pix)
	return out, nil
}

// sameTile compares the pixels of r in both images row by row.
func sameTile(a, b *image.RGBA, r image.Rectangle) bool {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		i := a.PixOffset(r.Min.X, y)
		j := b.PixOffset(r.Min.X, y)
		n := r.Dx() * 4
		if !bytes.Equal(a.Pix[i:i+n], b.Pix[j:j+n]) {
			return false
		}
	}
	return true
}

// Scale resizes src to the profile width (never upscaling), keeping the
// aspect ratio. Dimensions are even, which some decoders prefer.
func Scale(src *image.RGBA, width int, dst *image.RGBA) *image.RGBA {
	sb := src.Bounds()
	if width <= 0 || sb.Dx() <= width {
		return src
	}
	h := sb.Dy() * width / sb.Dx()
	h -= h % 2
	r := image.Rect(0, 0, width, h)
	if dst == nil || dst.Bounds() != r {
		dst = image.NewRGBA(r)
	}
	draw.ApproxBiLinear.Scale(dst, r, src, sb, draw.Src, nil)
	return dst
}
