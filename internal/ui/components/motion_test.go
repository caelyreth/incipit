package components

import (
	"math"
	"testing"
	"time"

	"github.com/caelyreth/incipit/internal/ui/theme"
	"github.com/ekesti/etch/sys/input"
	"github.com/ekesti/etch/ui"
	"github.com/ekesti/etch/ui/uitest"
)

func TestSmoothstepMatchesIncipitChromeCurve(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		input float32
		want  float32
	}{
		{-1, 0},
		{0, 0},
		{0.25, 0.15625},
		{0.5, 0.5},
		{0.75, 0.84375},
		{1, 1},
		{2, 1},
	} {
		if got := Smoothstep(test.input); math.Abs(float64(got-test.want)) > 0.0001 {
			t.Fatalf("Smoothstep(%v) = %v, want %v", test.input, got, test.want)
		}
	}
}

func TestMotionEnabledCombinesWindowAndDesktopPolicy(t *testing.T) {
	t.Parallel()
	enabled := ui.NewState(true)
	var got bool
	tv, err := uitest.NewTestView(func(c *ui.Ctx) {
		got = MotionEnabled(c, enabled.Get(c))
		ui.Box(c).Fill()
	}, uitest.TestViewOptions{Width: 100, Height: 100, Scale: 1, Backend: "software"})
	if err != nil {
		t.Fatal(err)
	}
	defer tv.Close()

	tv.StepFrame(16 * time.Millisecond)
	if !got {
		t.Fatal("active window with motion enabled did not animate")
	}
	tv.SetEnv(input.Env{Active: false}, input.EnvActive)
	tv.StepFrame(16 * time.Millisecond)
	if !got {
		t.Fatal("unfocused visible window stopped animating")
	}
	tv.SetEnv(input.Env{Active: true, Occluded: true}, input.EnvActive|input.EnvOccluded)
	tv.StepFrame(16 * time.Millisecond)
	if got {
		t.Fatal("hidden window animated")
	}
	tv.SetEnv(input.Env{Occluded: false}, input.EnvOccluded)
	enabled.Set(false)
	tv.StepFrame(16 * time.Millisecond)
	if got {
		t.Fatal("disabled motion animated")
	}
	enabled.Set(true)
	tv.SetEnv(input.Env{Preferences: input.Preferences{ReduceMotion: true}}, input.EnvPreferences)
	tv.StepFrame(16 * time.Millisecond)
	if got {
		t.Fatal("reduced motion animated")
	}
}

func TestFoldOpensClosesAndReopensSmoothly(t *testing.T) {
	t.Parallel()
	open := ui.NewState(false)
	tv, err := uitest.NewTestView(func(c *ui.Ctx) {
		Fold{Key: "fold", Open: open.Get(c), Animate: true}.View(c, func() {
			ui.Box(c).W(ui.Px(200)).H(ui.Px(100))
		})
	}, uitest.TestViewOptions{Width: 240, Height: 200, Scale: 1, Backend: "software"})
	if err != nil {
		t.Fatal(err)
	}
	defer tv.Close()

	tv.Settle()
	open.Set(true)
	tv.StepFrame(16 * time.Millisecond)
	tv.StepFrame(32 * time.Millisecond)

	// Re-closing and reopening must animate smoothly through intermediate heights.
	tv.Settle()
	open.Set(false)
	tv.Settle()
	open.Set(true)
	tv.StepFrame(16 * time.Millisecond)
	tv.StepFrame(32 * time.Millisecond)
	var foldH float64
	for _, n := range tv.View.Dev().TreeSnapshot() {
		if n.Bounds.W == 240 && n.Bounds.H > 0 && n.Bounds.H < 100 {
			foldH = n.Bounds.H
			break
		}
	}
	if foldH <= 0 || foldH >= 100 {
		t.Fatalf("reopened Fold height at 48ms = %v, want smooth intermediate (0..100)", foldH)
	}
	tv.Settle()
}

func TestRollingNumberPrunesSettledEntries(t *testing.T) {
	t.Parallel()
	settings := theme.DefaultSettings()
	semantic := settings.Semantic()
	val := ui.NewState(10)
	var rn RollingNumber
	tv, err := uitest.NewTestView(func(c *ui.Ctx) {
		v := val.Get(c)
		theme.Provide(c, settings, semantic, func() {
			rn.View(c, "rn", v, 14, 20, semantic.Text.Default, true)
		})
	}, uitest.TestViewOptions{Width: 200, Height: 60, Scale: 1, Backend: "software"})
	if err != nil {
		t.Fatal(err)
	}
	defer tv.Close()

	tv.Settle()
	val.Set(25)
	tv.StepFrame(16 * time.Millisecond)
	if len(rn.entries) < 2 {
		t.Fatalf("during animation entries = %d, want >= 2", len(rn.entries))
	}
	tv.Settle()
	if len(rn.entries) != 1 || rn.entries[0].value != 25 {
		t.Fatalf("after settle entries = %+v, want single settled entry 25", rn.entries)
	}
}
