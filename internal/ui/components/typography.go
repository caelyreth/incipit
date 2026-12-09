package components

import (
	"math"
	"sync"

	"github.com/caelyreth/incipit/internal/ui/theme"
	"github.com/ekesti/etch/gfx/text"
	"github.com/ekesti/etch/ui"
)

// WithTextOrigin preserves subpixel translation across moving text lines so
// animated draws glide smoothly without per-glyph pixel-snapping jitter.
func WithTextOrigin(p VectorPainter, scale float32, x, y float32, moving bool, draw func(x, y float32)) {
	if moving && p != nil {
		if scale <= 0 {
			scale = 1
		}
		ix := float32(math.Floor(float64(x*scale))) / scale
		iy := float32(math.Floor(float64(y*scale))) / scale
		fx, fy := x-ix, y-iy
		if fx != 0 || fy != 0 {
			p.PushTranslate(fx, fy)
			defer p.PopTransform()
			draw(ix, iy)
			return
		}
	}
	draw(x, y)
}

// UIFontSize returns the window's current rem size in DIPs.
func UIFontSize(c *ui.Ctx) float32 {
	if c == nil {
		return theme.DefaultUIFontSize
	}
	size := theme.UseSettings(c).UIFontSize
	if size <= 0 {
		return theme.DefaultUIFontSize
	}
	return size
}

// UIOpticalLift returns how far single-line UI-face chrome text at the UI
// size scale rises to center inside a line box or control (capLift).
func UIOpticalLift(c *ui.Ctx, scale float32) float32 {
	if scale <= 0 {
		scale = theme.DefaultUIFontSize
	}
	return capLift(c, scale)
}

// capLifts caches capLift answers by rounded tenth-DIP size.
var capLifts sync.Map

func capLift(c *ui.Ctx, size float32) float32 {
	key := int(math.Round(float64(size * 10)))
	if v, ok := capLifts.Load(key); ok {
		return v.(float32)
	}
	var sys *text.System
	if c != nil && c.TextSystem() != nil {
		sys = c.TextSystem()
	}
	if sys != nil {
		style := text.Style{Family: theme.UIFontFamily, Size: size}
		asc, desc, _ := sys.Metrics(style)
		capH := sys.CapHeight(style)
		if capH > 0 {
			lift := (asc - desc - capH) / 2
			capLifts.Store(key, lift)
			return lift
		}
	}
	return size * 0.04
}

// InlineCapMiddle returns how far above a sentence's text baseline the optical
// middle of inline UI-face cap/lowercase ink sits.
func InlineCapMiddle(fontSize float32) float32 {
	return 0.33 * fontSize
}

// GlyphCenterBaseline returns the drawing baseline Y that centers UI-face
// glyphs of size glyphSize vertically around centerY.
func GlyphCenterBaseline(centerY, glyphSize float32) float32 {
	return centerY + 0.36*glyphSize
}

func labelStyled(c *ui.Ctx, text string, size theme.TextSize, color ui.Color, features string) ui.Handle {
	scale := UIFontSize(c)
	pt := size.Size(scale)
	return ui.Text(c, text, ui.TextStyle{
		Family:     theme.UIFontFamily,
		Size:       pt,
		LineHeight: size.LineHeight(scale) / max(pt, 1),
		Features:   features,
	}).Fg(color)
}

// Label applies Incipit's chrome type scale, including its paired line height.
func Label(
	c *ui.Ctx,
	text string,
	size theme.TextSize,
	color ui.Color,
) ui.Handle {
	return labelStyled(c, text, size, color, "")
}

// TabularLabel is Label with tabular numerals ("tnum") enabled.
func TabularLabel(
	c *ui.Ctx,
	text string,
	size theme.TextSize,
	color ui.Color,
) ui.Handle {
	return labelStyled(c, text, size, color, "tnum")
}

// CenteredLabel returns a single-line UI-face label lifted so its
// capitals center vertically inside buttons, chips, tabs, and rows
// (capLift, at the label's own size).
func CenteredLabel(
	c *ui.Ctx,
	text string,
	size theme.TextSize,
	color ui.Color,
) ui.Handle {
	scale := UIFontSize(c)
	return Lift(Label(c, text, size, color).MaxLines(1).Truncate(ui.TruncateEnd), capLift(c, size.Size(scale)))
}

// TabularCenteredLabel is CenteredLabel with tabular numerals ("tnum") enabled.
func TabularCenteredLabel(
	c *ui.Ctx,
	text string,
	size theme.TextSize,
	color ui.Color,
) ui.Handle {
	scale := UIFontSize(c)
	return Lift(TabularLabel(c, text, size, color).MaxLines(1).Truncate(ui.TruncateEnd), capLift(c, size.Size(scale)))
}

// BaselineRow returns a horizontal row that aligns mixed-size chrome labels on
// a shared baseline and lifts them optically as a group.
func BaselineRow(c *ui.Ctx) ui.Handle {
	return Lift(ui.Row(c).Align(ui.AlignStart, ui.AlignBaseline), UIOpticalLift(c, UIFontSize(c)))
}

// Lift raises h optically by lift DIPs via asymmetric vertical padding/offset.
func Lift(h ui.Handle, lift float32) ui.Handle {
	if lift == 0 {
		return h
	}
	return h.TranslateY(-lift)
}

// Headline applies the settings-page heading scale and alpha=1.4 leading.
func Headline(
	c *ui.Ctx,
	text string,
	size theme.HeadlineSize,
	color ui.Color,
) ui.Handle {
	scale := UIFontSize(c)
	return ui.Text(c, text, ui.TextStyle{
		Family:     theme.UIFontFamily,
		Size:       size.Size(scale),
		LineHeight: theme.HeadlineLineHeight,
	}).Fg(color)
}
