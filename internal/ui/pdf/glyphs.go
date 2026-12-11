package pdf

import (
	"strings"
	"unicode"

	"github.com/ekesti/etch/gfx/atlas"
	"github.com/ekesti/etch/gfx/text"
	"github.com/ekesti/etch/ui"
)

// A color glyph, as an emoji, has no outline: it is a picture in its font.
// It is drawn as one here, rasterized via Etch's text system at print
// resolution; in the PDF it stands over a blank glyph that spells it.

// glyphPixels is how many pixels an em of such a glyph is read at: 300 dots
// an inch at a large heading's size.
const glyphPixels = 128

type glyphKey struct {
	font *text.Font
	id   uint32
}

// glyphPicture is a glyph's picture, and where it stands from the glyph's
// place on the baseline, in DIPs.
type glyphPicture struct {
	data *ImageData
	box  rectF
}

func (p glyphPicture) rectAt(gx, gy float32) rectF {
	box := p.box
	box.X += gx
	box.Y += gy
	return box
}

// picture reads the pictures of d's glyphs that have no outline and are seen.
func (l *Layout) picture(d *Drawing) {
	if d == nil || d.Recorder == nil {
		return
	}
	sys := d.TextSystem
	if sys == nil {
		sys = text.Shared()
	}
	for _, op := range d.Recorder.Ops() {
		if op.Kind != OpText || op.TextLayout == nil {
			continue
		}
		lay := op.TextLayout
		for li := range lay.Lines {
			line := &lay.Lines[li]
			for gi := range line.Glyphs {
				g := line.Glyphs[gi]
				if g.Object || g.Font == nil {
					continue
				}
				k := glyphKey{g.Font, g.ID}
				if _, ok := l.pictures[k]; ok {
					continue
				}
				txt := glyphText(lay, line, g)
				if !strings.ContainsFunc(txt, unicode.IsGraphic) || strings.TrimSpace(txt) == "" {
					continue
				}
				if len(l.outline(g.Font, g.ID)) > 0 {
					continue
				}
				if l.pictures == nil {
					l.pictures = map[glyphKey]glyphPicture{}
				}
				l.pictures[k] = readGlyph(sys, g.Font, g.ID, uint64(len(l.pictures)))
			}
		}
	}
	for k, p := range l.pictures {
		if p.data == nil {
			delete(l.pictures, k)
		}
	}
}

func glyphText(lay *text.Layout, line *text.Line, g text.Glyph) string {
	cl := line.GlyphCluster(g)
	if cl < 0 || cl >= len(lay.Runes) || g.Runes <= 0 {
		return ""
	}
	end := min(cl+g.Runes, len(lay.Runes))
	return string(lay.Runes[cl:end])
}

func glyphColor(op RecordOp, cl int) ui.Color {
	col := op.Color
	for _, sp := range op.TextColorSpans {
		if cl >= sp.Start && cl < sp.End {
			return sp.Color
		}
		if sp.Start > cl {
			break
		}
	}
	return col
}

// readGlyph rasterizes a color glyph (such as an emoji) at print resolution
// directly via Etch's text.System atlas pool.
func readGlyph(sys *text.System, font *text.Font, id uint32, n uint64) glyphPicture {
	if sys == nil || font == nil {
		return glyphPicture{}
	}
	size := font.Size
	if size <= 0 {
		return glyphPicture{}
	}
	scale := max(float32(1), glyphPixels/size)
	gi := sys.Glyph(font, id, scale, 0, 0, false)
	if !gi.OK || !gi.Colored || gi.W == 0 || gi.H == 0 {
		return glyphPicture{}
	}
	pool := sys.Pool()
	if pool == nil || pool.Color == nil {
		return glyphPicture{}
	}
	w, h := int(gi.W), int(gi.H)
	var pix []byte
	pool.WithRLock(func() {
		pg := pool.Color.Page(atlas.PageID(gi.Page))
		if pg == nil || pg.BPP != 4 || len(pg.Pix) == 0 {
			return
		}
		if int(gi.X)+w > pg.W || int(gi.Y)+h > pg.H {
			return
		}
		pix = make([]byte, w*h*4)
		srcStride := pg.W * 4
		for y := 0; y < h; y++ {
			srcOff := (int(gi.Y)+y)*srcStride + int(gi.X)*4
			copy(pix[y*w*4:(y+1)*w*4], pg.Pix[srcOff:srcOff+w*4])
		}
	})
	if len(pix) == 0 {
		return glyphPicture{}
	}
	return glyphPicture{
		data: &ImageData{
			ID:     1<<63 | n,
			W:      w,
			H:      h,
			Stride: w * 4,
			Pix:    pix,
		},
		box: rectF{
			X: gi.Left / scale,
			Y: gi.Top / scale,
			W: float32(w) / scale,
			H: float32(h) / scale,
		},
	}
}
