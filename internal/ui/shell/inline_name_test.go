package shell

import (
	"testing"

	"github.com/caelyreth/incipit/internal/ui/components"
	"github.com/caelyreth/incipit/internal/ui/theme"
	"github.com/ekesti/etch/gfx/text"
	"github.com/ekesti/etch/sys/input"
	"github.com/ekesti/etch/ui"
)

func TestInlineNameSelectsUnicodeAndEndsOnSubmitEscapeOrBlur(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		text   string
		finish func(*shellTester) error
		want   nameEditAction
	}{
		{"submit", "新", func(tester *shellTester) error { tester.Key(0, input.KeyEnter); return nil }, nameCommit},
		{"escape", "新", func(tester *shellTester) error { tester.Key(0, input.KeyEscape); return nil }, nameCancel},
		{"blur", "新", func(tester *shellTester) error { return tester.Click("Elsewhere") }, nameCommit},
		{"empty", "", func(tester *shellTester) error { tester.Key(0, input.KeyEnter); return nil }, nameCommit},
		{"outside-preserve-focus", "新", func(tester *shellTester) error { return tester.Click("Preserve") }, nameCommit},
	} {
		t.Run(tt.name, func(t *testing.T) {
			name := "章节 🚀"
			action := nameContinue
			semantic := theme.DefaultSettings().Semantic()
			tester := newShellTester(t, func(c *ui.Ctx) {
				ui.Col(c).Body(func() {
					if action == nameContinue {
						_, action = inlineNameInput(c, "name", &name, text.Style{Size: 14}, semantic.Text.Default, "Name", true)
					}
					components.Button{Key: "elsewhere", Label: "Elsewhere"}.View(c, semantic)
					ui.Box(c).Size(ui.Px(80), ui.Px(24)).PreserveFocus().
						Access(ui.Access{Role: input.RoleButton, Label: "Preserve", Actions: input.ActionPress})
				})
			}, 300, 100)
			tester.Frame()
			tester.Frame()
			if action != nameContinue {
				t.Fatalf("initial action = %v", action)
			}
			if tt.text == "" {
				tester.Key(0, input.KeyBackspace)
			} else {
				tester.Type(tt.text)
			}
			tester.Frame()
			if name != tt.text {
				t.Fatalf("initial Unicode name was not fully selected: %q", name)
			}
			if err := tt.finish(tester); err != nil {
				t.Fatal(err)
			}
			tester.Frame()
			if action != tt.want {
				t.Fatalf("action = %v, want %v", action, tt.want)
			}
		})
	}
}
