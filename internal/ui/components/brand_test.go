package components

import (
	"testing"
	"time"

	"github.com/caelyreth/incipit/internal/ui/theme"
	"github.com/ekesti/etch/ui"
	"github.com/ekesti/etch/ui/uitest"
)

func TestBrandMarkProgressiveInkSoak(t *testing.T) {
	t.Parallel()
	if aspect := BrandAspect(); aspect <= 0 {
		t.Fatalf("BrandAspect = %v", aspect)
	}
	settings := theme.DefaultSettings()
	drawn := ui.NewState(float32(0))
	tv, err := uitest.NewTestView(func(c *ui.Ctx) {
		semantic := settings.Semantic()
		theme.Provide(c, settings, semantic, func() {
			ui.Box(c).Fill().Bg(semantic.Surface.Background).Align(ui.AlignCenter, ui.AlignCenter).Body(func() {
				var mark BrandMark
				mark.View(c, 120, 120, semantic.Text.Default, drawn.Get(c))
			})
		})
	}, uitest.TestViewOptions{Width: 160, Height: 160, Scale: 1, Backend: "software"})
	if err != nil {
		t.Fatal(err)
	}
	defer tv.Close()

	nonGround := func() int {
		_, _, bg := tv.Readback()
		_ = bg
		return 0
	}
	_ = nonGround

	tv.StepFrame(16 * time.Millisecond)
	w, h, emptyPx := tv.Readback()

	drawn.Set(0.45)
	tv.StepFrame(16 * time.Millisecond)
	_, _, midPx := tv.Readback()

	drawn.Set(1.0)
	tv.StepFrame(16 * time.Millisecond)
	_, _, fullPx := tv.Readback()

	diffCount := func(a, b []byte) int {
		n := 0
		for i := 0; i < w*h*4; i += 4 {
			if a[i] != b[i] || a[i+1] != b[i+1] || a[i+2] != b[i+2] {
				n++
			}
		}
		return n
	}
	midDiff := diffCount(emptyPx, midPx)
	fullDiff := diffCount(emptyPx, fullPx)
	if midDiff == 0 {
		t.Fatal("BrandMark at drawn=0.45 produced no visible ink")
	}
	if fullDiff <= midDiff {
		t.Fatalf("BrandMark ink soak did not expand: mid=%d full=%d", midDiff, fullDiff)
	}
}
