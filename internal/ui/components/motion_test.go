package components

import (
	"math"
	"testing"
	"time"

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
