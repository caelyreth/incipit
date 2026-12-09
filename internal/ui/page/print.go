package page

import (
	"math"
	"time"

	"github.com/caelyreth/incipit/internal/editor/engine"
	"github.com/caelyreth/incipit/internal/ui/pdf"
	"github.com/caelyreth/incipit/internal/ui/theme"
	"github.com/ekesti/etch/gfx/gpu"
	"github.com/ekesti/etch/gfx/text"
)

// printView is the view a printed page reads its engine through.
const printView uint64 = 1

// Print lays e's page out as it prints, width DIPs wide in the colors and
// prose given, and returns what it draws, as a vector drawing (*pdf.Drawing):
// still and unfocused, so no caret, hint or guide shows, nothing moving,
// every picture read as it is drawn.
func Print(e *engine.Engine, colors theme.Theme, prose theme.ProseStyle, pictures *Pictures, width float32) *pdf.Drawing {
	ed := NewEditor(e, printView)
	defer ed.Close()
	el := NewElement(ed)
	el.focusPending = false
	el.Theme, el.Prose = colors, prose
	cache := gpu.NewImageCache(0)
	el.images = cache
	if pictures != nil {
		pictures.Sync = true
		el.Pictures = pictures
	}
	_, height := el.Still(width)
	h := float32(math.Ceil(float64(height))) + 1
	rec := pdf.NewRecorder()
	r := text.Rect{W: width, H: h}
	el.viewport = r
	el.paintAt(rec, r, false, time.Time{}, false)
	return &pdf.Drawing{
		Width:    width,
		Height:   h,
		Recorder: rec,
		Cache:    cache,
		LookupImage: func(h gpu.ImageHandle) (*pdf.ImageData, bool) {
			if e, ok := cache.Get(h.ID, cache.Frame()); ok && e.Generation == h.Generation {
				return &pdf.ImageData{
					ID:     uint64(h.ID),
					W:      e.Width,
					H:      e.Height,
					Stride: e.Stride,
					Pix:    e.Pix,
				}, true
			}
			return nil, false
		},
	}
}
