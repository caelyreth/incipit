package theme

import "math"

const (
	ProseFontFamily    = "serif"
	ProseSansFamily    = "sans-serif"
	UIFontFamily       = "system-ui"
	MonoFontFamily     = "monospace"
	referenceFontSize  = float32(19)
	referenceCaret     = float32(25)
	referenceCaretDrop = float32(1)
	referenceColumn    = float32(700)
	MinProseFontSize   = float32(15)
	MaxProseFontSize   = float32(26)
)

const (
	MinLineSpacing     = float32(1.5)
	MaxLineSpacing     = float32(2.2)
	DefaultLineSpacing = float32(1.8)
	MinLineWidth       = float32(480)
	MaxLineWidth       = float32(1120)
	DefaultLineWidth   = referenceColumn
)

// ProseStyle is document text's size, line spacing (a body line's height over
// its text's size), and writing column width in DIPs, independent of font size.
type ProseStyle struct {
	FontSize  float32
	Spacing   float32
	LineWidth float32
	// Family is its family list: the primary prose face (chosen or the
	// system's Serif / Sans), optional CJK forms, and the system fallback.
	Family string
}

func NewProseStyle(fontSize float32) ProseStyle {
	return ProseStyle{
		FontSize:  clamp(fontSize, MinProseFontSize, MaxProseFontSize),
		Spacing:   DefaultLineSpacing,
		LineWidth: DefaultLineWidth,
		Family:    ProseFontFamily,
	}
}

// WithSpacing is the style at another line spacing.
func (p ProseStyle) WithSpacing(spacing float32) ProseStyle {
	p.Spacing = clamp(spacing, MinLineSpacing, MaxLineSpacing)
	return p
}

// WithLineWidth is the style at another writing column width in DIPs.
func (p ProseStyle) WithLineWidth(width float32) ProseStyle {
	if width <= 0 {
		p.LineWidth = DefaultLineWidth
		return p
	}
	p.LineWidth = clamp(width, MinLineWidth, MaxLineWidth)
	return p
}

func (p ProseStyle) lineHeight() float32 {
	return float32(math.Round(float64(p.FontSize * p.Spacing)))
}

// Leading is the room a body line leaves beside its text, kept between
// every line whatever the size of its text.
func (p ProseStyle) Leading() float32 {
	return p.lineHeight() - p.FontSize
}

func (p ProseStyle) CaretHeight() float32 {
	return p.scaled(referenceCaret)
}

// CaretOffsetY is a small optical drop from the line's geometric center.
func (p ProseStyle) CaretOffsetY() float32 {
	return referenceCaretDrop * p.FontSize / referenceFontSize
}

func (p ProseStyle) Column() float32 {
	if p.LineWidth <= 0 {
		return DefaultLineWidth
	}
	return clamp(p.LineWidth, MinLineWidth, MaxLineWidth)
}

// Measure is the text width in a viewport, leaving a body em at either
// side until the reading column fits.
func (p ProseStyle) Measure(viewport float32) float32 {
	return min(p.Column(), max(viewport-2*p.FontSize, p.FontSize*8))
}

// Inset centers the text measure in a viewport on a whole DIP boundary.
func (p ProseStyle) Inset(viewport float32) float32 {
	return float32(math.Floor(float64(max((viewport-p.Measure(viewport))/2, 0))))
}

func (p ProseStyle) LineHeight() float32 {
	return p.lineHeight()
}

func (p ProseStyle) scaled(reference float32) float32 {
	return float32(math.Round(float64(reference * p.FontSize / referenceFontSize)))
}
