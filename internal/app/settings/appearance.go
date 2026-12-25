package settings

import (
	"cmp"
	"math"
	"strings"

	"github.com/caelyreth/incipit/internal/app/fonts"
	"github.com/caelyreth/incipit/internal/app/themes"
)

// ThemeChoice selects the app's appearance mode: dark, light, or following the
// system appearance. Starfield and Daybreak remain the dark and light values.
type ThemeChoice uint8

// System follows the system's appearance: DarkTheme while it is dark,
// LightTheme while it is light.
const (
	Starfield ThemeChoice = iota + 1
	Daybreak
	System
)

func (a ThemeChoice) Valid() bool {
	return a == Starfield || a == Daybreak || a == System
}

// Resolved is the appearance mode shown while the system is dark or not.
func (a ThemeChoice) Resolved(dark bool) ThemeChoice {
	if a != System {
		return a
	}
	if dark {
		return Starfield
	}
	return Daybreak
}

const (
	MinUIFontSize     float32 = 12
	MaxUIFontSize     float32 = 24
	DefaultUIFontSize float32 = 16
	MinProseFontSize  float32 = 15
	MaxProseFontSize  float32 = 26
	DefaultProseSize  float32 = 17
	// Line spacing is a body line's height over its text's size, from
	// compact to loose. The page derives every other room from it: the
	// leading of headings, lists and code, and the gaps between blocks.
	// Below 1.5 a line would be shorter than the prose face's own height,
	// which no row goes below.
	MinLineSpacing     float32 = 1.5
	MaxLineSpacing     float32 = 2.2
	DefaultLineSpacing float32 = 1.8
	LineSpacingStep    float32 = 0.1
	// Line width is the writing column's width in DIPs, independent of
	// document text size. Presets offer quick steps across screen sizes,
	// and Custom refines it in 20 px increments.
	LineWidthNarrowDIP   float32 = 580
	LineWidthStandardDIP float32 = 700
	LineWidthWideDIP     float32 = 860
	MinLineWidth         float32 = 480
	MaxLineWidth         float32 = 1120
	DefaultLineWidth     float32 = LineWidthStandardDIP
	LineWidthStep        float32 = 20
)

// LineWidth selects the writing column's width preset or Custom DIP width.
type LineWidth uint8

const (
	// LineWidthStandard is the default 700 px writing column.
	LineWidthStandard LineWidth = iota
	// LineWidthNarrow is a compact 580 px writing column.
	LineWidthNarrow
	// LineWidthWide is a roomy 860 px writing column.
	LineWidthWide
	// LineWidthCustom uses CustomLineWidth in DIPs.
	LineWidthCustom
)

func (w LineWidth) Valid() bool {
	return w == LineWidthStandard || w == LineWidthNarrow || w == LineWidthWide || w == LineWidthCustom
}

func (w LineWidth) String() string {
	switch w {
	case LineWidthNarrow:
		return "narrow"
	case LineWidthWide:
		return "wide"
	case LineWidthCustom:
		return "custom"
	default:
		return "standard"
	}
}

// CaretMotion selects how the editor's caret moves as you type or navigate.
type CaretMotion uint8

const (
	// CaretSmooth glides the caret smoothly (default).
	CaretSmooth CaretMotion = iota
	// CaretFast glides the caret faster so it stays ahead of rapid typing.
	CaretFast
	// CaretInstant moves the caret immediately without glide animation.
	CaretInstant
)

func (m CaretMotion) Valid() bool {
	return m == CaretSmooth || m == CaretFast || m == CaretInstant
}

func (m CaretMotion) String() string {
	switch m {
	case CaretFast:
		return "fast"
	case CaretInstant:
		return "instant"
	default:
		return "smooth"
	}
}

// AppearanceSettings is app-wide product display state, independent of Etch.
type AppearanceSettings struct {
	Appearance ThemeChoice
	// DarkTheme and LightTheme select the color scheme ID used when the
	// resolved appearance is dark or light. Empty means the built-in default
	// (Starfield / Daybreak). Unknown custom IDs are preserved here and fall
	// back to the default when rendered so syncing across machines never
	// resets preferences.
	DarkTheme     string
	LightTheme    string
	UIFontSize      float32
	ProseFontSize   float32
	LineSpacing     float32
	LineWidth       LineWidth
	CustomLineWidth float32
	// Typeface is the prose's style, Serif or Sans: sets the system generic
	// fallback and pairs downloadable Noto faces.
	Typeface fonts.Style
	// ProseFont is the user-chosen primary prose font family (any installed
	// system font or downloaded face); empty uses the system generic family
	// matching Typeface ("serif" or "sans-serif").
	ProseFont string
	// CJKForms is the language (internal/app/fonts) whose glyph forms Chinese and
	// Japanese are drawn in, by its face in Typeface once kept; empty, the
	// system's fonts draw them.
	CJKForms string
	// DrawnMenus has the app draw its popup menus itself on macOS, as it
	// always does on Windows and Linux; off, the default, macOS draws them.
	DrawnMenus bool
	// CaretMotion chooses how the editor's caret glides: smooth, fast, or instant.
	CaretMotion CaretMotion
	// PlainEmphasis draws bold and italic text in plain weight and italics
	// without tinted background highlights.
	PlainEmphasis bool
}

// ThemeNumber returns the stable one-based number of the appearance shown
// while the system is dark or not, for the declarative settings view.
func (s AppearanceSettings) ThemeNumber(dark bool) uint8 {
	return uint8(s.Appearance.Resolved(dark))
}

// ResolvedDarkTheme returns the selected dark color scheme ID, defaulting to Starfield.
func (s AppearanceSettings) ResolvedDarkTheme() string {
	return cmp.Or(s.DarkTheme, themes.DefaultDarkID)
}

// ResolvedLightTheme returns the selected light color scheme ID, defaulting to Daybreak.
func (s AppearanceSettings) ResolvedLightTheme() string {
	return cmp.Or(s.LightTheme, themes.DefaultLightID)
}

// ResolvedThemeID returns the active color scheme ID for the resolved appearance.
func (s AppearanceSettings) ResolvedThemeID(dark bool) string {
	if s.Appearance.Resolved(dark) == Daybreak {
		return s.ResolvedLightTheme()
	}
	return s.ResolvedDarkTheme()
}

// ResolvedLineWidth returns the active writing column width in DIPs.
func (s AppearanceSettings) ResolvedLineWidth() float32 {
	switch s.LineWidth {
	case LineWidthNarrow:
		return LineWidthNarrowDIP
	case LineWidthWide:
		return LineWidthWideDIP
	case LineWidthCustom:
		if s.CustomLineWidth <= 0 {
			return DefaultLineWidth
		}
		return clampFloat(s.CustomLineWidth, MinLineWidth, MaxLineWidth)
	default:
		return LineWidthStandardDIP
	}
}

func DefaultAppearance() AppearanceSettings {
	return AppearanceSettings{
		Appearance:      Starfield,
		UIFontSize:      DefaultUIFontSize,
		ProseFontSize:   DefaultProseSize,
		LineSpacing:     DefaultLineSpacing,
		LineWidth:       LineWidthStandard,
		CustomLineWidth: DefaultLineWidth,
	}
}

func (s AppearanceSettings) Normalized() AppearanceSettings {
	if !s.Appearance.Valid() {
		s.Appearance = Starfield
	}
	s.DarkTheme = cleanThemeID(s.DarkTheme, themes.DefaultDarkID)
	s.LightTheme = cleanThemeID(s.LightTheme, themes.DefaultLightID)
	s.UIFontSize = clampFloat(s.UIFontSize, MinUIFontSize, MaxUIFontSize)
	s.ProseFontSize = clampFloat(s.ProseFontSize, MinProseFontSize, MaxProseFontSize)
	s.LineSpacing = clampFloat(s.LineSpacing, MinLineSpacing, MaxLineSpacing)
	if !s.LineWidth.Valid() {
		s.LineWidth = LineWidthStandard
	}
	if s.CustomLineWidth <= 0 || s.CustomLineWidth != s.CustomLineWidth {
		s.CustomLineWidth = DefaultLineWidth
	} else {
		s.CustomLineWidth = stepLineWidth(s.CustomLineWidth)
	}
	if !s.Typeface.Valid() {
		s.Typeface = fonts.Serif
	}
	s.ProseFont = cleanFontName(s.ProseFont)
	if _, ok := fonts.Find(fonts.Serif, s.CJKForms); !ok || s.CJKForms == fonts.FormsLatin {
		s.CJKForms = ""
	}
	if !s.CaretMotion.Valid() {
		s.CaretMotion = CaretSmooth
	}
	return s
}

// Apply mutates a candidate and reports whether the request was valid.
func (s *AppearanceSettings) Apply(change AppearanceChange) bool {
	if s == nil {
		return false
	}
	switch change.Kind {
	case SetTheme:
		appearance := ThemeChoice(change.Theme)
		if !appearance.Valid() {
			return false
		}
		s.Appearance = appearance
	case SetDarkTheme:
		id, ok := parseThemeID(change.ThemeID, themes.DefaultDarkID)
		if !ok {
			return false
		}
		s.DarkTheme = id
	case SetLightTheme:
		id, ok := parseThemeID(change.ThemeID, themes.DefaultLightID)
		if !ok {
			return false
		}
		s.LightTheme = id
	case SetUIFontSize:
		if change.FontSize != change.FontSize {
			return false
		}
		s.UIFontSize = clampFloat(change.FontSize, MinUIFontSize, MaxUIFontSize)
	case SetProseFontSize:
		if change.FontSize != change.FontSize {
			return false
		}
		s.ProseFontSize = clampFloat(change.FontSize, MinProseFontSize, MaxProseFontSize)
	case SetLineSpacing:
		if change.Spacing != change.Spacing {
			return false
		}
		// Spacing moves in steps, kept exact as they add up.
		steps := float32(math.Round(float64(change.Spacing / LineSpacingStep)))
		s.LineSpacing = clampFloat(steps*LineSpacingStep, MinLineSpacing, MaxLineSpacing)
	case SetLineWidth:
		if !change.LineWidth.Valid() {
			return false
		}
		if change.LineWidth == LineWidthCustom && s.LineWidth != LineWidthCustom {
			if change.LineWidthPx > 0 && change.LineWidthPx == change.LineWidthPx {
				s.CustomLineWidth = stepLineWidth(change.LineWidthPx)
			} else {
				// Seed Custom from the active preset width so switching never jumps.
				s.CustomLineWidth = stepLineWidth(s.ResolvedLineWidth())
			}
		}
		s.LineWidth = change.LineWidth
	case SetCustomLineWidth:
		if change.LineWidthPx != change.LineWidthPx {
			return false
		}
		s.LineWidth = LineWidthCustom
		s.CustomLineWidth = stepLineWidth(change.LineWidthPx)
	case SetTypeface:
		if !change.Typeface.Valid() {
			return false
		}
		s.Typeface = change.Typeface
	case SetProseFont:
		font, ok := parseFontName(change.Font)
		if !ok {
			return false
		}
		s.ProseFont = font
	case SetCJKForms:
		if change.Forms == fonts.FormsLatin {
			return false
		}
		if _, ok := fonts.Find(fonts.Serif, change.Forms); !ok && change.Forms != "" {
			return false
		}
		s.CJKForms = change.Forms
	case SetDrawnMenus:
		s.DrawnMenus = change.Drawn
	case SetCaretMotion:
		if !change.CaretMotion.Valid() {
			return false
		}
		s.CaretMotion = change.CaretMotion
	case SetPlainEmphasis:
		s.PlainEmphasis = change.PlainEmphasis
	default:
		return false
	}
	return true
}

func clampFloat(value, low, high float32) float32 {
	return max(low, min(value, high))
}

func stepLineWidth(width float32) float32 {
	steps := float32(math.Round(float64(width / LineWidthStep)))
	return clampFloat(steps*LineWidthStep, MinLineWidth, MaxLineWidth)
}

func parseThemeID(raw, defaultID string) (string, bool) {
	id := strings.TrimSpace(raw)
	if id == "" || id == defaultID {
		return "", true
	}
	if !themes.ValidID(id) {
		return "", false
	}
	return id, true
}

func cleanThemeID(raw, defaultID string) string {
	id, ok := parseThemeID(raw, defaultID)
	if !ok {
		return ""
	}
	return id
}

func parseFontName(name string) (string, bool) {
	name = strings.TrimSpace(name)
	if strings.ContainsAny(name, ",\r\n") {
		return "", false
	}
	return name, true
}

func cleanFontName(name string) string {
	cleaned, ok := parseFontName(name)
	if !ok {
		return ""
	}
	return cleaned
}
