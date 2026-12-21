package shell

import (
	"testing"

	"ekesti.dev/etch/sys/input"
	"ekesti.dev/etch/ui"
	appsettings "github.com/caelyreth/incipit/internal/app/settings"
	"github.com/caelyreth/incipit/internal/app/themes"
	"github.com/caelyreth/incipit/internal/ui/settings"
	"github.com/caelyreth/incipit/internal/ui/theme"
	"github.com/caelyreth/incipit/locales"
)

// realSettings is the app's own settings view as the field shows it, so a
// popover inside a settings card is exercised where the user meets it.
type realSettings struct{ s *settings.State }

func (r realSettings) Sections(find SettingsFind) []SettingsSection {
	found := r.s.Sections(find.Words)
	out := make([]SettingsSection, len(found))
	for i, sec := range found {
		out[i] = SettingsSection{
			ID: sec.ID(), Category: sec.Category.Key(), CategoryTitle: sec.Category.Title(),
			Title: sec.Title, Description: sec.Description,
		}
	}
	return out
}

func (r realSettings) SectionView(c *ui.Ctx, semantic theme.Theme, id string, find SettingsFind) {
	r.s.SectionView(c, semantic, id, find.Words)
}
func (r realSettings) Away()                                             {}
func (r realSettings) KeyName(input.Modifiers, input.Key) (string, bool) { return "", false }
func (r realSettings) Pressing(bool)                                     {}

// appearanceInField is the field showing the Appearance settings, the app's
// own settings view behind it, the window w by h.
func appearanceInField(t *testing.T, w, h int) (*shellTester, *appsettings.State) {
	t.Helper()
	state, _, tester := onField(t, w, h)
	product := new(appsettings.State)
	*product = appsettings.DefaultState()
	st := settings.New()
	st.Themes = themes.Builtins()
	sync := func() {
		st.Data = product.Data()
		st.Appearance = product.Appearance.Appearance
	}
	st.Apply = func(change appsettings.Change) {
		if _, err := product.Apply(change); err != nil {
			t.Fatalf("apply %+v: %v", change, err)
		}
		sync()
	}
	sync()
	state.AppSettings = realSettings{st}
	settle(tester)

	if err := tester.Click("Show settings"); err != nil {
		t.Fatal(err)
	}
	settle(tester)
	if err := tester.Click(locales.CategoryAppearance()); err != nil {
		t.Fatal(err)
	}
	settle(tester)

	return tester, product
}

// The colour-scheme picker inside the Appearance card opens when its
// trigger is clicked, lists the other themes, and takes a choice.
func TestThemePickerOpensInsideTheSettingsField(t *testing.T) {
	t.Parallel()
	tester, product := appearanceInField(t, 1260, 1600)

	trig, ok := tester.Find(locales.ThemeStarfield())
	if !ok {
		t.Fatalf("theme trigger missing: %v", tester.Texts())
	}
	tester.ClickAt(trig.X+trig.W/2, trig.Y+trig.H/2)
	settle(tester)
	item, ok := tester.Find("Everforest Dark")
	if !ok {
		t.Fatalf("clicking the dark colour scheme trigger should open the picker; texts: %v", tester.Texts())
	}
	tester.ClickAt(item.X+item.W/2, item.Y+item.H/2)
	settle(tester)
	if product.Appearance.DarkTheme != "everforest-dark" {
		t.Fatalf("DarkTheme = %q, want everforest-dark", product.Appearance.DarkTheme)
	}

	// The prose font picker in the same card opens the same way.
	if _, ok := tester.Find(locales.SearchFonts()); ok {
		t.Fatal("font picker should start closed")
	}
	fontTrig, ok := tester.Find(locales.SystemDefault())
	if !ok {
		t.Fatalf("font trigger missing: %v", tester.Texts())
	}
	tester.ClickAt(fontTrig.X+fontTrig.W/2, fontTrig.Y+fontTrig.H/2)
	settle(tester)
	if _, ok := tester.Find(locales.SearchFonts()); !ok {
		t.Fatalf("clicking the prose font trigger should open the picker; texts: %v", tester.Texts())
	}
}

// The colour-scheme picker stands beside its trigger, level with it, so
// it never turns up over the field's search pill, even with little room
// left under the trigger.
func TestThemePickerStandsBesideItsTrigger(t *testing.T) {
	t.Parallel()
	tester, _ := appearanceInField(t, 1260, 720)

	pill, ok := tester.Find("Search")
	if !ok {
		t.Fatal("search pill missing")
	}
	trig, ok := tester.Find(locales.ThemeStarfield())
	if !ok {
		t.Fatalf("theme trigger missing: %v", tester.Texts())
	}
	tester.ClickAt(trig.X+trig.W/2, trig.Y+trig.H/2)
	settle(tester)

	var panel testRect
	found := false
	for _, n := range tester.AccessAll() {
		if n.Role == input.RoleDialog && n.Name == locales.DarkColorScheme() {
			panel, found = n.Bounds, true
		}
	}
	if !found {
		t.Fatalf("colour scheme picker did not open: %v", tester.Texts())
	}
	if panel.X+panel.W > trig.X+0.5 {
		t.Fatalf("picker %+v should stand left of its trigger %+v", panel, trig)
	}
	if mid := trig.Y + trig.H/2; mid < panel.Y || mid > panel.Y+panel.H {
		t.Fatalf("picker %+v should be level with its trigger %+v", panel, trig)
	}
	if panel.Y < pill.Y+pill.H && pill.Y < panel.Y+panel.H &&
		panel.X < pill.X+pill.W && pill.X < panel.X+panel.W {
		t.Fatalf("picker %+v covers the search pill %+v", panel, pill)
	}
}
