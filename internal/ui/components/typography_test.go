package components

import (
	"math"
	"testing"
	"time"

	"ekesti.dev/etch/gfx/text"
	"ekesti.dev/etch/ui"
	"ekesti.dev/etch/ui/uitest"
	"github.com/caelyreth/incipit/internal/ui/theme"
)

func TestSnapFontSizeAlignsToPhysicalPixels(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		scale float64
		in    float32
		want  float32
	}{
		{name: "1x_fractional_11_25", scale: 1, in: 11.25, want: 11},
		{name: "1x_fractional_13_125", scale: 1, in: 13.125, want: 13},
		{name: "1x_fractional_10_625", scale: 1, in: 10.625, want: 11},
		{name: "2x_keeps_half_dip", scale: 2, in: 17.5, want: 17.5},
		{name: "2x_snaps_quarter_dip", scale: 2, in: 11.25, want: 11.5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got float32
			tv, err := uitest.NewTestRoot(func(c *ui.Ctx) {
				got = SnapFontSize(c, tc.in)
				ui.Box(c).Size(ui.Px(10), ui.Px(10))
			}, uitest.TestRootOpts{Width: 64, Height: 64, Scale: tc.scale, Backend: "software"})
			if err != nil {
				t.Fatal(err)
			}
			defer tv.Close()
			tv.StepFrame(16 * time.Millisecond)
			if got != tc.want {
				t.Fatalf("SnapFontSize(scale=%v, %v) = %v, want %v", tc.scale, tc.in, got, tc.want)
			}
		})
	}
}

func TestClipLineHeightClearsMetricsWithHeadroom(t *testing.T) {
	t.Parallel()
	var checked int
	tv, err := uitest.NewTestRoot(func(c *ui.Ctx) {
		for _, uiSize := range []float32{12, 13, 14, 15, 16, 17, 18, 20} {
			for _, ts := range []theme.TextSize{theme.TextXSmall, theme.TextSmall, theme.TextDefault} {
				pt := SnapFontSize(c, ts.Size(uiSize))
				lineH := ts.LineHeight(uiSize)
				clipH := ClipLineHeight(c, pt, lineH)
				if clipH < float32(math.Ceil(float64(lineH))) {
					t.Errorf("ClipLineHeight(pt=%v, lineH=%v) = %v < ceil(lineH)", pt, lineH, clipH)
				}
				if sys := c.TextSystem(); sys != nil {
					asc, desc, _ := sys.Metrics(text.Style{Family: theme.UIFontFamily, Size: pt})
					if asc+desc > 0 && clipH < asc+desc+2 {
						t.Errorf("ClipLineHeight(pt=%v, lineH=%v) = %v < asc+desc+2 (%v)", pt, lineH, clipH, asc+desc+2)
					}
				}
				checked++
			}
		}
		ui.Box(c).Size(ui.Px(10), ui.Px(10))
	}, uitest.TestRootOpts{Width: 64, Height: 64, Scale: 1, Backend: "software"})
	if err != nil {
		t.Fatal(err)
	}
	defer tv.Close()
	tv.StepFrame(16 * time.Millisecond)
	if checked == 0 {
		t.Fatal("expected ClipLineHeight checks to run")
	}
}
