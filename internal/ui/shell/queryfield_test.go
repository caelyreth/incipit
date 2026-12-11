package shell

import (
	"slices"
	"testing"
	"time"

	"github.com/ekesti/etch/sys/input"
	"github.com/ekesti/etch/ui"
)

func TestQueryFieldFindInSheetReactivity(t *testing.T) {
	t.Parallel()
	state, _, tester := onDesk(t)
	var finds []string
	state.Find = func(q string) {
		finds = append(finds, q)
		if q == "$sheet draft" {
			state.FindCount = FindCount{Current: 1, Total: 3}
		} else {
			state.FindCount = FindCount{}
		}
	}
	state.StartFind("")
	tester.Frame()
	settle(tester)
	if !slices.Contains(finds, "$sheet ") {
		t.Fatalf("StartFind should trigger initial Find, got %v", finds)
	}

	tester.Type("draft")
	tester.Frame()
	if state.FindQuery != "draft" {
		t.Fatalf("FindQuery = %q, want %q", state.FindQuery, "draft")
	}
	if !slices.Contains(finds, "$sheet draft") {
		t.Fatalf("typing in Find-in-Sheet should trigger Find immediately, got %v", finds)
	}
	if _, ok := tester.Find("1 of 3"); !ok {
		t.Fatalf("expected FindCount label \"1 of 3\" to update immediately, texts=%v", tester.Texts())
	}

	// Clearing via the clear button should update FindQuery and notify Find immediately.
	if err := tester.Click("Clear"); err != nil {
		t.Fatalf("clicking Clear button failed: %v", err)
	}
	tester.Frame()
	if state.FindQuery != "" {
		t.Fatalf("after Clear, FindQuery = %q, want empty", state.FindQuery)
	}
	if len(finds) == 0 || finds[len(finds)-1] != "$sheet " {
		t.Fatalf("clearing Find-in-Sheet should trigger Find(\"$sheet \"), got %v", finds)
	}

	// Completing a suggestion in Find-in-Sheet should also update FindQuery immediately.
	tester.Type("$h")
	tester.Frame()
	tester.Key(0, input.KeyTab)
	tester.Frame()
	if state.FindQuery == "$h" || state.FindQuery == "" {
		t.Fatalf("Tab completion should complete query in Find-in-Sheet, got %q", state.FindQuery)
	}
	if len(finds) == 0 || finds[len(finds)-1] != "$sheet "+state.FindQuery {
		t.Fatalf("completing in Find-in-Sheet should trigger Find with %q, got %v", "$sheet "+state.FindQuery, finds)
	}
}

func TestQueryFieldSwitcherReactivity(t *testing.T) {
	t.Parallel()
	state, _, tester := onDesk(t)
	joining(state, tester, sheetPages("7", "8")...)
	if !state.OpenSwitcher() {
		t.Fatal("OpenSwitcher failed")
	}
	tester.Frame()
	settle(tester)

	tester.Type("Draft")
	tester.Frame()
	if state.desk.switcher.query != "Draft" {
		t.Fatalf("switcher query = %q, want %q", state.desk.switcher.query, "Draft")
	}
	tester.Advance(switchPause + 20*time.Millisecond)
	tester.Frame()
	if state.desk.switcher.applied != "Draft" {
		t.Fatalf("switcher applied = %q after pause, want %q", state.desk.switcher.applied, "Draft")
	}

	if err := tester.Click("Clear"); err != nil {
		t.Fatalf("clicking Clear in switcher failed: %v", err)
	}
	tester.Frame()
	if state.desk.switcher.query != "" || state.desk.switcher.applied != "" {
		t.Fatalf("clearing switcher should reset query and applied immediately, got query=%q applied=%q",
			state.desk.switcher.query, state.desk.switcher.applied)
	}
}

func TestDeskKeyStableAcrossFieldDeskToggle(t *testing.T) {
	t.Parallel()
	state, _, tester := onDesk(t)
	mounts := 0
	state.Sheet = func(c *ui.Ctx, page Page, _ SheetFrame) {
		ui.Use(c, func() *int {
			mounts++
			n := mounts
			return &n
		})
		ui.Text(c, "Body of "+page.ID, ui.TextStyle{})
	}
	tester.Frame()
	settle(tester)
	if mounts != 1 {
		t.Fatalf("expected initial sheet mount count = 1, got %d", mounts)
	}

	state.ShowField()
	tester.Frame()
	settle(tester)
	state.ShowDesk()
	tester.Frame()
	settle(tester)
	if mounts != 1 {
		t.Fatalf("Field <-> Desk toggle remounted sheet editor (mounts = %d, want 1)", mounts)
	}
}
