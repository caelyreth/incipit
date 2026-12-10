package pdf

import (
	"image"
	"math"
	"strings"
	"unicode"

	"github.com/egoist/mygo/ui"
)

// A color glyph, as an emoji, has no outline: it is a picture in its font.
// It is drawn as one here, read from a frame of its text, large enough to
// print; in the PDF it stands over a blank glyph that spells it.

// glyphPixels is how many pixels an em of such a glyph is read at: 300 dots
// an inch at a large heading's size.
const glyphPixels = 128

type glyphKey struct {
	font ui.GlyphFont
	id   uint32
}

// glyphPicture is a glyph's picture, and where it stands from the glyph's
// place on the baseline, in DIPs.
type glyphPicture struct {
	data *ui.DrawImageData
	box  ui.Rect
}

// item is the picture as g draws it.
func (p glyphPicture) item(g ui.DrawGlyph) ui.DrawItem {
	box := p.box
	box.X += g.X
	box.Y += g.Y
	return ui.DrawItem{Kind: ui.DrawImage, Rect: box, Image: p.data, Color: ui.Color{A: g.Color.A}}
}

// picture reads the pictures of d's glyphs that have no outline and are
// seen.
func (l *Layout) picture(d *ui.Drawing) {
	if d == nil {
		return
	}
	for _, it := range d.Items {
		for _, g := range it.Glyphs {
			k := glyphKey{g.Font, g.ID}
			if _, ok := l.pictures[k]; ok || !strings.ContainsFunc(g.Text, unicode.IsGraphic) || strings.TrimSpace(g.Text) == "" ||
				l.outline(g.Font, g.ID) != nil {
				continue
			}
			if l.pictures == nil {
				l.pictures = map[glyphKey]glyphPicture{}
			}
			l.pictures[k] = readGlyph(g, uint64(len(l.pictures)))
		}
	}
	for k, p := range l.pictures {
		if p.data == nil {
			delete(l.pictures, k)
		}
	}
}

// readGlyph reads the picture of what g spells, its data nil where nothing
// is seen; n tells it from the other glyphs.
func readGlyph(g ui.DrawGlyph, n uint64) glyphPicture {
	size := g.Font.Size()
	if size <= 0 {
		return glyphPicture{}
	}
	scale := max(float32(1), glyphPixels/size)
	pad := float32(math.Ceil(float64(size) / 2))
	side := int(math.Ceil(float64(max(g.Advance, size)+2*pad))) + 1
	var base float32
	on := func(ground ui.Color) *image.RGBA {
		return ui.Render(func(c *ui.Context) {
			ui.Box(c).Fill().Draw(func(p *ui.Painter, r ui.Rect) {
				p.Fill(r, ground, 0)
				lay := ui.ShapeRichTextWith([]ui.Span{{Text: g.Text, Size: size}}, ui.Font{Size: size}, ui.TextShape{})
				lines := lay.Lines()
				if len(lines) == 0 {
					return
				}
				base = lines[0].Baseline
				p.TextLayout(lay, pad, pad, ui.Color{A: 255})
			})
		}, side, side, scale)
	}
	// A frame has a ground: drawn on black a pixel is its premultiplied
	// color, and how much lighter it is on white is how far it lets through.
	black, white := on(ui.Color{A: 255}), on(ui.Color{R: 255, G: 255, B: 255, A: 255})
	seen := differ(white).Union(differ(black))
	if seen.Empty() {
		return glyphPicture{}
	}
	w, h := seen.Dx(), seen.Dy()
	data := &ui.DrawImageData{W: w, H: h, Pix: make([]byte, 0, 4*w*h), ID: 1<<63 | n}
	for y := seen.Min.Y; y < seen.Max.Y; y++ {
		for x := seen.Min.X; x < seen.Max.X; x++ {
			b, l := black.RGBAAt(x, y), white.RGBAAt(x, y)
			through := max(int(l.R)-int(b.R), int(l.G)-int(b.G), int(l.B)-int(b.B), 0)
			a := uint8(255 - min(through, 255))
			data.Pix = append(data.Pix, min(b.R, a), min(b.G, a), min(b.B, a), a)
		}
	}
	return glyphPicture{data: data, box: ui.Rect{X: float32(seen.Min.X)/scale - pad, Y: float32(seen.Min.Y)/scale - pad - base,
		W: float32(w) / scale, H: float32(h) / scale}}
}

// differ are the pixels of img that differ from its ground, its corner's.
func differ(img *image.RGBA) image.Rectangle {
	var out image.Rectangle
	ground := img.RGBAAt(img.Rect.Min.X, img.Rect.Min.Y)
	for y := img.Rect.Min.Y; y < img.Rect.Max.Y; y++ {
		for x := img.Rect.Min.X; x < img.Rect.Max.X; x++ {
			if img.RGBAAt(x, y) != ground {
				out = out.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	return out
}
