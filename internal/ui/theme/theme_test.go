package theme

import (
	"testing"
)

func TestProseMetricsKeepReferenceProportionsAndClamp(t *testing.T) {
	t.Parallel()
	prose := NewProseStyle(19)
	if prose.FontSize != 19 || prose.LineHeight() != 34 || prose.CaretHeight() != 25 ||
		prose.CaretOffsetY() != 1 ||
		prose.Column() != 700 {
		t.Fatalf("default prose = %#v", prose)
	}
	if got := NewProseStyle(4).FontSize; got != MinProseFontSize {
		t.Fatalf("minimum = %v", got)
	}
	if got := NewProseStyle(90).FontSize; got != MaxProseFontSize {
		t.Fatalf("maximum = %v", got)
	}
	if got := NewProseStyle(26).CaretOffsetY(); got <= 1 || got > 1.5 {
		t.Fatalf("scaled caret offset = %v", got)
	}
	// Column width stays decoupled from font size and clamps to [MinLineWidth, MaxLineWidth].
	if got := NewProseStyle(15).Column(); got != DefaultLineWidth {
		t.Fatalf("15px column = %v, want %v", got, DefaultLineWidth)
	}
	if got := NewProseStyle(26).Column(); got != DefaultLineWidth {
		t.Fatalf("26px column = %v, want %v", got, DefaultLineWidth)
	}
	if got := NewProseStyle(17).WithLineWidth(860).Column(); got != 860 {
		t.Fatalf("custom 860 column = %v, want 860", got)
	}
	if got := NewProseStyle(17).WithLineWidth(100).Column(); got != MinLineWidth {
		t.Fatalf("clamped min column = %v, want %v", got, MinLineWidth)
	}
	if got := NewProseStyle(17).WithLineWidth(4000).Column(); got != MaxLineWidth {
		t.Fatalf("clamped max column = %v, want %v", got, MaxLineWidth)
	}
}

func TestMathFontEmbedded(t *testing.T) {
	t.Parallel()
	if len(MathFont()) == 0 {
		t.Fatal("missing embedded math font")
	}
}

func TestThemeContextAndLuminanceTurnDarkHalfwayThroughABlend(t *testing.T) {
	t.Parallel()
	light := DefaultSettings()
	light.Appearance = Daybreak
	dark := light
	dark.Appearance = Starfield
	// Daybreak's settings painting a blend a third of the way from
	// Starfield: still dark.
	blend := light.Semantic()
	from, to := dark.Semantic().Surface.Background, light.Semantic().Surface.Background
	blend.Surface.Background = from.Mix(to, 0.3)
	if !DarkFor(blend) {
		t.Error("a third of the way to Daybreak, the controls turned light")
	}
	blend.Surface.Background = from.Mix(to, 0.7)
	if DarkFor(blend) {
		t.Error("most of the way to Daybreak, the controls stayed dark")
	}
}
