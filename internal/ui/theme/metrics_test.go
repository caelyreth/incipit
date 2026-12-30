package theme

import (
	"math"
	"testing"
)

func TestChromeMetricsScaleFromOneUIFontSize(t *testing.T) {
	t.Parallel()
	controls := DefaultControls.Scaled(20)
	if controls.Height != 40 || controls.Icon != 22.5 || controls.Radius != 10 {
		t.Fatalf("controls = %#v", controls)
	}
	if got := Space16.DIPs(20); got != 20 {
		t.Fatalf("spacing = %v", got)
	}
	if got := TextDefault.Size(20); got != 17.5 {
		t.Fatalf("text = %v", got)
	}
	if got := TextDefault.LineHeight(20); got != 25 {
		t.Fatalf("line height = %v", got)
	}
	if NewProseStyle(20).LineHeight() <= DefaultControls.Height {
		t.Fatal("prose line height collided with chrome geometry")
	}
}

func TestProseInsetSnapsToWholeDIP(t *testing.T) {
	t.Parallel()
	p := NewProseStyle(18)
	for _, vp := range []float32{900, 901, 1280, 1281, 1441, 1921} {
		inset := p.Inset(vp)
		if inset < 0 {
			t.Fatalf("Inset(%v) = %v, want >= 0", vp, inset)
		}
		if float64(inset) != math.Floor(float64(inset)) {
			t.Fatalf("Inset(%v) = %v, want whole DIP boundary", vp, inset)
		}
	}
}
