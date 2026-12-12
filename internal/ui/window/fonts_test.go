package window

import (
	"testing"

	"github.com/caelyreth/incipit/internal/app/fonts"
	appsettings "github.com/caelyreth/incipit/internal/app/settings"
	"github.com/caelyreth/incipit/internal/ui/settings"
)

func TestFontStateFamilyResolution(t *testing.T) {
	fs := openFonts("")
	if got := fs.resolve(appsettings.AppearanceSettings{Typeface: fonts.Serif}); got != (fonts.Families{Latin: "serif", Code: "monospace"}) {
		t.Fatalf("default serif = %+v", got)
	}
	if got := fs.resolve(appsettings.AppearanceSettings{Typeface: fonts.Sans}); got != (fonts.Families{Latin: "sans-serif", Code: "monospace"}) {
		t.Fatalf("default sans = %+v", got)
	}
	// Unkept managed Noto falls back to system generic until downloaded.
	if got := fs.resolve(appsettings.AppearanceSettings{
		Typeface: fonts.Serif, LatinFont: "Noto Serif", CJKFont: "Noto Serif SC", CodeFont: "Noto Sans", CJKForms: "sc",
	}); got != (fonts.Families{Latin: "serif", Code: "monospace"}) {
		t.Fatalf("unkept managed Noto = %+v", got)
	}
	// User-installed system fonts work immediately without managed download.
	if got := fs.resolve(appsettings.AppearanceSettings{
		Typeface: fonts.Serif, LatinFont: "Georgia", CJKFont: "Songti SC", CodeFont: "JetBrains Mono",
	}); got != (fonts.Families{
		Latin: "Georgia, serif",
		CJK:   "Songti SC, serif",
		Code:  "JetBrains Mono, monospace",
	}) {
		t.Fatalf("custom system fonts = %+v", got)
	}
	// Once kept, managed Latin and CJK resolve independently so CJK never
	// hijacks Latin and fontconfig's generic serif never shadows Noto CJK.
	fs.kept["serif-latin"] = true
	fs.kept["serif-sc"] = true
	if got := fs.resolve(appsettings.AppearanceSettings{Typeface: fonts.Serif, CJKForms: "sc"}); got != (fonts.Families{
		Latin: "serif",
		CJK:   "Noto Serif SC, serif",
		Code:  "monospace",
	}) {
		t.Fatalf("default Latin + kept SC = %+v", got)
	}
	if got := fs.resolve(appsettings.AppearanceSettings{Typeface: fonts.Serif, LatinFont: "Noto Serif", CJKForms: "sc"}); got != (fonts.Families{
		Latin: "Noto Serif, serif",
		CJK:   "Noto Serif SC, serif",
		Code:  "monospace",
	}) {
		t.Fatalf("kept Noto Serif + SC = %+v", got)
	}
	// Explicit CJKFont pins the CJK slot over CJKForms.
	if got := fs.resolve(appsettings.AppearanceSettings{
		Typeface: fonts.Serif, LatinFont: "Georgia", CJKFont: "PingFang SC", CodeFont: "Fira Code", CJKForms: "sc",
	}); got != (fonts.Families{
		Latin: "Georgia, serif",
		CJK:   "PingFang SC, serif",
		Code:  "Fira Code, monospace",
	}) {
		t.Fatalf("pinned CJK overrides CJKForms = %+v", got)
	}
	if got := fs.resolve(appsettings.AppearanceSettings{Typeface: fonts.Sans, CJKForms: "sc"}); got != (fonts.Families{
		Latin: "sans-serif",
		Code:  "monospace",
	}) {
		t.Fatalf("style mismatch sc under sans = %+v", got)
	}
}

func TestFontActLatinCJKAndRemoveResetsActiveFonts(t *testing.T) {
	app, err := OpenAppState(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	app.fonts = openFonts(t.TempDir())
	app.fonts.kept["serif-latin"] = true
	app.fonts.kept["serif-sc"] = true
	app.refreshSettingsData()

	app.fontAct("serif-latin", settings.FontChoose)
	if got := app.Product.Appearance.LatinFont; got != "Noto Serif" {
		t.Fatalf("after choose kept serif-latin, LatinFont = %q, want %q", got, "Noto Serif")
	}

	// Choosing a downloadable CJK preset clears any pinned custom CJKFont so
	// the chosen Noto CJK face takes effect immediately.
	app.chooseFont(appsettings.SetCJKFont, "Songti SC")
	app.fontAct("serif-sc", settings.FontChoose)
	if app.Product.Appearance.CJKFont != "" || app.Product.Appearance.CJKForms != "sc" {
		t.Fatalf("after choose kept serif-sc: CJKFont=%q CJKForms=%q", app.Product.Appearance.CJKFont, app.Product.Appearance.CJKForms)
	}

	app.fontAct("serif-latin", settings.FontRemove)
	if got := app.Product.Appearance.LatinFont; got != "" {
		t.Fatalf("after remove serif-latin, LatinFont = %q, want empty", got)
	}
	if app.fonts.kept["serif-latin"] {
		t.Fatal("serif-latin still marked kept after removal")
	}
}
