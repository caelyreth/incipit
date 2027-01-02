package window

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/caelyreth/incipit/internal/app/keymap"
	appsettings "github.com/caelyreth/incipit/internal/app/settings"
	"github.com/caelyreth/incipit/internal/app/storage"
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/syntax"
	"github.com/caelyreth/incipit/internal/editor/vocab"
	"github.com/caelyreth/incipit/internal/ui/page"
	"github.com/caelyreth/incipit/internal/ui/theme"
	"github.com/caelyreth/incipit/locales"
)

func TestSettingsSurviveARestart(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	app := openNotebookApp(t, root)
	app.setPresentation(appsettings.PresentationTypewriter, true)
	if _, err := app.Product.Apply(appsettings.NewAppearanceChange(appsettings.AppearanceChange{
		Kind: appsettings.SetTheme, Theme: uint8(appsettings.Daybreak),
	})); err != nil {
		t.Fatal(err)
	}
	app.settingsChanged()
	app.refreshSettingsData()
	moved := keymap.NewChord("y", keymap.ModifiersPrimary|keymap.ModifiersAlt)
	app.Settings.Apply(appsettings.Remap(keymap.Typewriter, moved))
	app.Settings.Apply(appsettings.SetOption("notation.reveal", "hidden"))
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}

	app = openNotebookApp(t, root)
	defer app.Close()
	if !app.Product.Presentation.Typewriter {
		t.Fatal("typewriter mode did not survive the restart")
	}
	if app.Product.Appearance.Appearance != appsettings.Daybreak {
		t.Fatalf("theme = %v", app.Product.Appearance.Appearance)
	}
	if chord, ok := app.Product.Keymap.ChordFor(keymap.Typewriter); !ok || chord != moved {
		t.Fatalf("typewriter key = %v, %v", chord, ok)
	}
	if value, ok := app.Product.Policy["notation.reveal"]; !ok || value != "hidden" {
		t.Fatalf("notation reveal = %v, %v", value, ok)
	}
	if app.Shell.Settings.Appearance != theme.Daybreak {
		t.Fatalf("shell theme = %v", app.Shell.Settings.Appearance)
	}
}

func TestEveryPageKeepsItsSelection(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	app := openNotebookApp(t, root)
	tester := atTheDesk(t, app)
	tester.Type("one")
	tester.Frame()
	selectPageText(t, app.pageElement(), 2, 0)
	app.save()

	app.newSheet()
	tester.Frame()
	tester.Type("two")
	tester.Frame()
	selectPageText(t, app.pageElement(), 0, 3)
	app.save()

	app.Shell.SelectColumn(sheetColumn(t, app, "0"))
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}

	app = openNotebookApp(t, root)
	defer app.Close()
	first := app.pageElement()
	if first == nil {
		t.Fatal("first page did not open")
	}
	if got := first.Editor.Selection(); got.Anchor.Pos.Offset != 2 || got.Head.Pos.Offset != 0 {
		t.Fatalf("first page selection = %+v", got)
	}
	app.Shell.SelectColumn(sheetColumn(t, app, "1"))
	second := app.pageElement()
	if second == nil {
		t.Fatal("second page did not open")
	}
	if got := second.Editor.Selection(); got.Anchor.Pos.Offset != 0 || got.Head.Pos.Offset != 3 {
		t.Fatalf("second page selection = %+v", got)
	}
}

func TestStructuralViewStateAndNoSyncIndexPath(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	app := openNotebookApp(t, root)
	tester := atTheDesk(t, app)
	tester.Type("alpha beta")
	tester.Frame()
	selectPageText(t, app.pageElement(), 6, 10)
	// Verify savedView records a structural BlockPath rather than volatile doc.IDs.
	el0 := app.pageElement()
	view, ok := savedView(el0.Editor.Engine.Snapshot(), el0.Editor.Selection())
	if !ok || !view.Valid() || len(view.Anchor.BlockPath) < 3 {
		t.Fatalf("expected structural savedView, got %+v (ok=%v)", view, ok)
	}
	app.save()
	settleSearch(app)
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(root, ".nosync", "index.scorch")); err != nil {
		t.Fatalf("expected Bleve index at .nosync/index.scorch: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "Search Index")); !os.IsNotExist(err) {
		t.Fatalf("legacy Search Index folder must not exist, stat err = %v", err)
	}

	// Reopening parses the plain .in file into fresh session doc.IDs (no cached
	// node_ids in SQLite) and restores selection purely via structural BlockPath.
	reopened := openNotebookApp(t, root)
	el := reopened.pageElement()
	if el == nil {
		t.Fatal("page did not reopen")
	}
	if got := el.Editor.Selection(); got.Anchor.Pos.Offset != 6 || got.Head.Pos.Offset != 10 {
		t.Fatalf("selection after reopen = %+v, want offsets 6..10", got)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}

	// Verify FieldAnchor takes precedence when a block moves to a new structural index.
	codec := syntax.CodecFor(syntax.FormatIn)
	snapA, err := codec.Parse([]byte("First paragraph\n\nTarget paragraph\n"))
	if err != nil {
		t.Fatal(err)
	}
	targetA := snapA.Root().Slot(0).Child(1)
	tx := snapA.Begin(doc.Origin{Class: doc.OriginCommand})
	if err := tx.Apply(doc.SetNode{
		ID:    targetA.ID(),
		Kind:  targetA.Kind(),
		Attrs: targetA.Attrs().With(profile.FieldAnchor, doc.Text("pin-target")),
	}); err != nil {
		t.Fatal(err)
	}
	snapA, err = tx.Commit()
	if err != nil {
		t.Fatal(err)
	}
	saved, ok := savedView(snapA, doc.Selection{
		Kind:   doc.SelectText,
		Anchor: doc.CaretAt(doc.At(doc.SlotRef{Node: targetA.ID(), Slot: 0}, 2)),
		Head:   doc.CaretAt(doc.At(doc.SlotRef{Node: targetA.ID(), Slot: 0}, 6)),
	})
	if !ok || saved.Anchor.Anchor != "pin-target" {
		t.Fatalf("expected FieldAnchor in savedView, got %+v (ok=%v)", saved, ok)
	}

	// Parse a completely different snapshot where the anchored block is at index 2 (shifted).
	snapB, err := codec.Parse([]byte("Inserted\n\nFirst paragraph\n\nTarget paragraph\n"))
	if err != nil {
		t.Fatal(err)
	}
	targetB := snapB.Root().Slot(0).Child(2)
	txB := snapB.Begin(doc.Origin{Class: doc.OriginCommand})
	if err := txB.Apply(doc.SetNode{
		ID:    targetB.ID(),
		Kind:  targetB.Kind(),
		Attrs: targetB.Attrs().With(profile.FieldAnchor, doc.Text("pin-target")),
	}); err != nil {
		t.Fatal(err)
	}
	snapB, err = txB.Commit()
	if err != nil {
		t.Fatal(err)
	}
	resolved, ok := profile.ResolveNode(snapB.Root(), saved.Anchor.BlockPath, saved.Anchor.Anchor)
	if !ok || resolved.ID() != targetB.ID() {
		t.Fatalf("profile.ResolveNode did not prefer FieldAnchor: got %v (ok=%v), want %v", resolved, ok, targetB.ID())
	}

	// Wiping .nosync/ completely must rebuild cleanly from plain files with no data loss.
	if err := os.RemoveAll(filepath.Join(root, ".nosync")); err != nil {
		t.Fatal(err)
	}
	rebuilt := openNotebookApp(t, root)
	defer rebuilt.Close()
	if rebuilt.pageElement() == nil {
		t.Fatal("page did not rebuild after .nosync deletion")
	}
}

func selectPageText(t *testing.T, el *page.Element, anchor, head int) {
	t.Helper()
	if el == nil {
		t.Fatal("the page did not open")
	}
	ref, ok := vocab.FirstTextSlot(el.Editor.Engine.Snapshot().Root())
	if !ok {
		t.Fatal("the page has no text")
	}
	at := time.Now()
	if !el.Editor.Do(vocab.Place{Stop: doc.CaretAt(doc.At(ref, anchor))}, at) {
		t.Fatal("could not place the selection anchor")
	}
	if !el.Editor.Do(vocab.Place{Stop: doc.CaretAt(doc.At(ref, head)), Extend: true}, at) {
		t.Fatal("could not place the selection head")
	}
}

func TestNewerSettingsPreservedWithoutOverwritingDisk(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	futureJSON := []byte(`{"version":999,"theme":"starfield","uiFontSize":15}`)
	first := openNotebookApp(t, root)
	first.notebook.saver.Settings(futureJSON)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, lost := openChosen(root, t.TempDir())
	if lost != nil || reopened == nil {
		t.Fatalf("openChosen failed: lost=%+v", lost)
	}
	if !reopened.settingsLocked {
		t.Fatal("expected settingsLocked=true after ErrNewerVersion")
	}
	// Mutating settings in-session must NOT overwrite newer-version preferences.
	reopened.Settings.Apply(appsettings.SetOption("notation.reveal", "hidden"))
	if reopened.settingsDirty {
		t.Fatal("expected settingsDirty to remain false when settingsLocked is set")
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}

	// Verify saved settings bytes were NOT overwritten by DefaultState().
	checkStore, err := storage.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer checkStore.Close()
	raw, err := checkStore.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != string(futureJSON) {
		t.Fatalf("newer settings record was overwritten: got %s, want %s", raw, futureJSON)
	}

	var sawWarning bool
	for _, change := range reopened.Notices.take() {
		if change.notice.ID == "settings.load" && change.notice.Title == locales.SettingsVersionNewer() {
			sawWarning = true
		}
	}
	if !sawWarning {
		t.Fatalf("expected %q sticky notice on newer settings version", locales.SettingsVersionNewer())
	}
}
