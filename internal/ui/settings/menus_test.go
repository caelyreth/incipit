package settings

import (
	"runtime"
	"testing"

	appsettings "github.com/caelyreth/incipit/internal/app/settings"
	"github.com/caelyreth/incipit/locales"
)

// TestMenusOnMacOnly offers the system's menus or the app's own in the
// Interface section on macOS alone, and Incipit pressed asks for the
// app's own.
func TestMenusOnMacOnly(t *testing.T) {
	t.Parallel()
	state := New()
	state.Data = appsettings.DefaultState().Data()
	state.Query = "interface"
	var asked []appsettings.Change
	state.Apply = func(change appsettings.Change) { asked = append(asked, change) }
	tester := newTester(t, state.cards(appsettings.Appearance), 600, 1600)
	tester.Frame()
	if runtime.GOOS != "darwin" {
		if _, offered := tester.Find(locales.Menus()); offered || tester.HasText(locales.MenusDescription()) || tester.HasText(locales.MenusNative()) {
			t.Fatal("Menus offered off macOS")
		}
		return
	}
	if _, offered := tester.Find(locales.Menus()); !offered {
		t.Fatal("Menus missing on macOS")
	}
	if err := tester.Click("Incipit"); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	if len(asked) != 1 || asked[0].Appearance.Kind != appsettings.SetDrawnMenus || !asked[0].Appearance.Drawn {
		t.Fatalf("asked %+v, want the app's own menus", asked)
	}
}

func TestCaretMotionSettingRow(t *testing.T) {
	t.Parallel()
	state := New()
	state.Data = appsettings.DefaultState().Data()
	state.Query = locales.CaretMotion()
	var asked []appsettings.Change
	state.Apply = func(change appsettings.Change) { asked = append(asked, change) }
	tester := newTester(t, state.cards(appsettings.Appearance), 600, 1600)
	tester.Frame()
	if _, offered := tester.Find(locales.CaretMotion()); !offered {
		t.Fatal("Caret motion setting row missing")
	}
	if err := tester.Click(locales.CaretMotionInstant()); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	if len(asked) != 1 || asked[0].Appearance.Kind != appsettings.SetCaretMotion || asked[0].Appearance.CaretMotion != appsettings.CaretInstant {
		t.Fatalf("asked %+v, want SetCaretMotion(CaretInstant)", asked)
	}
}

func TestHighlightEmphasisSettingRow(t *testing.T) {
	t.Parallel()
	state := New()
	state.Data = appsettings.DefaultState().Data()
	state.Query = locales.HighlightEmphasis()
	var asked []appsettings.Change
	state.Apply = func(change appsettings.Change) { asked = append(asked, change) }
	tester := newTester(t, state.cards(appsettings.Appearance), 600, 1600)
	tester.Frame()
	if _, offered := tester.Find(locales.HighlightEmphasis()); !offered {
		t.Fatal("Highlight emphasis setting row missing")
	}
	if err := tester.Click(locales.HighlightEmphasis()); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	if len(asked) != 1 || asked[0].Appearance.Kind != appsettings.SetPlainEmphasis || !asked[0].Appearance.PlainEmphasis {
		t.Fatalf("asked %+v, want SetPlainEmphasis(true)", asked)
	}
}

func TestLineWidthSettingRowAndCustomFold(t *testing.T) {
	t.Parallel()
	state := New()
	state.Animate = false
	state.Data = appsettings.DefaultState().Data()
	state.Query = locales.LineWidth()
	var asked []appsettings.Change
	state.Apply = func(change appsettings.Change) { asked = append(asked, change) }
	tester := newTester(t, state.cards(appsettings.Appearance), 600, 1600)
	tester.Frame()
	if _, offered := tester.Find(locales.LineWidth()); !offered {
		t.Fatal("Line width setting row missing")
	}
	if err := tester.Click(locales.LineWidthWide()); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	if len(asked) != 1 || asked[0].Appearance.Kind != appsettings.SetLineWidth || asked[0].Appearance.LineWidth != appsettings.LineWidthWide {
		t.Fatalf("asked %+v, want SetLineWidth(LineWidthWide)", asked)
	}
	if err := tester.Click(locales.Custom()); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	if len(asked) != 2 || asked[1].Appearance.Kind != appsettings.SetLineWidth || asked[1].Appearance.LineWidth != appsettings.LineWidthCustom {
		t.Fatalf("asked %+v, want SetLineWidth(LineWidthCustom)", asked)
	}

	// When Custom is active, the folded Custom Width stepper appears and emits SetCustomLineWidth.
	appState := appsettings.DefaultState()
	_, _ = appState.Apply(appsettings.NewAppearanceChange(appsettings.AppearanceChange{
		Kind: appsettings.SetLineWidth, LineWidth: appsettings.LineWidthWide,
	}))
	_, _ = appState.Apply(appsettings.NewAppearanceChange(appsettings.AppearanceChange{
		Kind: appsettings.SetLineWidth, LineWidth: appsettings.LineWidthCustom,
	}))
	state.Data = appState.Data()
	asked = nil
	tester.Frame()
	if !tester.HasText(locales.CustomLineWidth()) || !tester.HasText(locales.Pixels("860")) {
		t.Fatalf("expected unfolded Custom Width row showing 860 px, got texts: %#v", tester.Texts())
	}
	if err := tester.Click(locales.Increase(locales.CustomLineWidth())); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	if len(asked) != 1 || asked[0].Appearance.Kind != appsettings.SetCustomLineWidth || asked[0].Appearance.LineWidthPx != 880 {
		t.Fatalf("asked %+v, want SetCustomLineWidth(880)", asked)
	}
}
