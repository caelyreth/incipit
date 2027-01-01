package shell

import (
	"testing"
	"time"

	"ekesti.dev/etch/ui"
)

// TestHoverAndFieldTransitionsAvoidRootRebuilds verifies that hovering Field
// rows, opening the hoisted context menu, transitioning Field <-> List
// (stageSwap), and changing Desk column counts run without root rebuilds on
// hover and with zero Etch DevWarnings (including l2_anim_heavy_scope).
func TestHoverAndFieldTransitionsAvoidRootRebuilds(t *testing.T) {
	t.Parallel()
	state, library := libraryState()
	library.extraSheets = 30
	library.desk = state
	state.Sheet = func(c *ui.Ctx, page Page, _ SheetFrame) {
		ui.Text(c, "Body of "+page.Title, ui.TextStyle{})
	}
	inFront(state, "7")
	state.ToggleField()

	rootBuilds := 0
	tester := newShellTester(t, func(c *ui.Ctx) {
		rootBuilds++
		state.View(c)
	}, 1260, 850)
	settle(tester)

	first, ok := tester.Find("Inbox")
	if !ok {
		t.Fatal("missing Inbox row")
	}
	second, ok := tester.Find("Novel")
	if !ok {
		t.Fatal("missing Novel row")
	}

	tester.tv.Root().Dev().ClearDiagnostics()
	beforeHover := rootBuilds
	for i := range 20 {
		row := first
		if i%2 != 0 {
			row = second
		}
		tester.Move(row.X+row.W/2, row.Y+row.H/2)
		tester.tv.StepFrame(16 * time.Millisecond)
	}
	if got := rootBuilds - beforeHover; got != 0 {
		t.Fatalf("hovering Field rows triggered %d root rebuild(s), want 0", got)
	}
	tester.tv.AssertNoDevWarnings(t)

	// Opening the hoisted context menu via right-click must not rebuild the root.
	beforeCtx := rootBuilds
	tester.RightClickAt(first.X+first.W/2, first.Y+first.H/2)
	tester.tv.StepFrame(16 * time.Millisecond)
	if got := rootBuilds - beforeCtx; got != 0 {
		t.Fatalf("opening hoisted context menu triggered %d root rebuild(s), want 0", got)
	}
	tester.tv.AssertNoDevWarnings(t)

	// Field <-> List (stageSwap) runs on L1 tween without RequestFrame rebuild storms.
	state.toggleList()
	tester.tv.StepFrame(0)
	beforeSwapFlight := rootBuilds
	for range 12 {
		tester.tv.StepFrame(16 * time.Millisecond)
	}
	if got := rootBuilds - beforeSwapFlight; got > 1 {
		t.Fatalf("stageSwap mid-flight triggered %d root rebuild(s), want <= 1", got)
	}
	settle(tester)
	tester.tv.AssertNoDevWarnings(t)

	// Desk column-count transition (1 -> 2 columns) binds width on L1 with zero l2_anim_heavy_scope.
	state.ShowDesk()
	settle(tester)
	state.Open = append(state.Open, sheetPage("2", "Second Sheet"))
	state.markDirty()
	tester.tv.StepFrame(0)
	for range 15 {
		tester.tv.StepFrame(16 * time.Millisecond)
	}
	settle(tester)
	tester.tv.AssertNoDevWarnings(t)
}
