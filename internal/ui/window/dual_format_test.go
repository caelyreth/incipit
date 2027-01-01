package window

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caelyreth/incipit/internal/app/export"
	"github.com/caelyreth/incipit/internal/app/keymap"
	appsettings "github.com/caelyreth/incipit/internal/app/settings"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/syntax"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

func TestDualFormatSplitDeskEditingOnOneEngine(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "notes.in"), []byte("# Incipit Note\n\nAlpha body\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "readme.md"), []byte("# Markdown Note\n\nBeta body\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	app := openNotebookApp(t, root)
	var inSession, mdSession *sheetSession
	for _, s := range app.sessions {
		switch s.effectiveFormat() {
		case syntax.FormatIn:
			inSession = s
		case syntax.FormatMarkdown:
			mdSession = s
		}
	}
	if inSession == nil || mdSession == nil {
		t.Fatalf("expected both .in and .md sessions, got in=%v md=%v", inSession, mdSession)
	}

	// Open .in and .md side-by-side in split Desk columns.
	app.OpenSheet(sheetName(inSession.page), false)
	app.OpenSheet(sheetName(mdSession.page), true)
	app.Shell.ShowDesk()
	if len(app.Shell.Open) != 2 {
		t.Fatalf("open split columns = %d, want 2", len(app.Shell.Open))
	}

	var inEl, mdEl *sheetSession
	inEl, mdEl = inSession, mdSession
	inCol := sheetColumn(t, app, sheetName(inEl.page))
	mdCol := sheetColumn(t, app, sheetName(mdEl.page))

	app.Shell.SelectColumn(inCol)
	inPage := app.pageElement()
	app.Shell.SelectColumn(mdCol)
	mdPage := app.pageElement()
	if inPage == nil || mdPage == nil {
		t.Fatal("failed to open both split columns")
	}

	// Same engine class, parameterized strictly by compiled CapabilitySet:
	// .in has CapWritingOnly (Comment/Meta allowed); .md does not.
	if _, ok := inPage.Editor.Engine.Snapshot().Schema().Kind(profile.Comment); !ok {
		t.Fatal(".in engine schema should allow profile.Comment")
	}
	if _, ok := mdPage.Editor.Engine.Snapshot().Schema().Kind(profile.Comment); ok {
		t.Fatal(".md engine schema must not allow .in-only profile.Comment")
	}
	if !inPage.Editor.Engine.Program().Caps().Has(vocab.CapInOnly) {
		t.Fatal(".in program missing CapInOnly")
	}
	if mdPage.Editor.Engine.Program().Caps().Has(vocab.CapInOnly) {
		t.Fatal(".md program unexpectedly has CapInOnly")
	}

	// Changing a policy option recompiles each open page against its own format caps.
	app.Settings.Apply(appsettings.SetOption("notation.reveal", "hidden"))
	if !inPage.Editor.Engine.Program().Caps().Has(vocab.CapInOnly) {
		t.Fatal("applyPolicy lost CapInOnly on .in engine")
	}
	if mdPage.Editor.Engine.Program().Caps().Has(vocab.CapInOnly) {
		t.Fatal("applyPolicy leaked CapInOnly onto .md engine")
	}

	// Edit both side-by-side and verify each persists in its own format on disk.
	now := time.Now()
	if !inPage.Editor.Do(vocab.Type{Text: "EditIn "}, now) {
		t.Fatal("failed to edit .in sheet")
	}
	if !mdPage.Editor.Do(vocab.Type{Text: "EditMd "}, now) {
		t.Fatal("failed to edit .md sheet")
	}
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}

	inBytes, err := os.ReadFile(filepath.Join(root, "notes.in"))
	if err != nil {
		t.Fatal(err)
	}
	mdBytes, err := os.ReadFile(filepath.Join(root, "readme.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(inBytes), "EditIn") {
		t.Fatalf("notes.in missing edit:\n%s", inBytes)
	}
	if !strings.Contains(string(mdBytes), "EditMd") {
		t.Fatalf("readme.md missing edit:\n%s", mdBytes)
	}
}

func TestSaverOnCompactedZeroNodeChurn(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	app := openNotebookApp(t, root)
	defer app.Close()

	tester := atTheDesk(t, app)
	tester.Type("Provenance compaction check")
	tester.Frame()

	el := app.pageElement()
	if el == nil {
		t.Fatal("page did not open")
	}
	beforeSnap := el.Editor.Engine.Snapshot()
	beforeRoot := beforeSnap.Root()
	beforeVer := el.Editor.Engine.Version()

	if err := app.FlushPending(); err != nil {
		t.Fatal(err)
	}

	afterSnap := el.Editor.Engine.Snapshot()
	if afterSnap.Root() != beforeRoot {
		t.Fatalf("OnCompacted caused *doc.Node churn: root %p != %p", afterSnap.Root(), beforeRoot)
	}
	if afterSnap.SourceFile() == nil {
		t.Fatal("expected compacted snapshot with SourceFile provenance after FlushPending")
	}
	if el.Editor.Engine.Version() != beforeVer {
		t.Fatalf("OnCompacted bumped engine Version from %d to %d", beforeVer, el.Editor.Engine.Version())
	}
}

func TestUpgradeMarkdownToInEndToEnd(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	mdSrc := "---\ntitle: Draft Note\n---\n\n# Draft Note\n\nSee [Incipit][home].\n\n[home]: https://incipit.dev\n"
	mdPath := filepath.Join(root, "draft.md")
	if err := os.WriteFile(mdPath, []byte(mdSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	app := openNotebookApp(t, root)
	var mdSession *sheetSession
	for _, s := range app.sessions {
		if s.effectiveFormat() == syntax.FormatMarkdown {
			mdSession = s
		}
	}
	if mdSession == nil {
		t.Fatal("draft.md session not found")
	}
	app.OpenSheet(sheetName(mdSession.page), false)
	app.Shell.ShowDesk()
	el := app.pageElement()
	if el == nil {
		t.Fatal("draft.md editor did not open")
	}
	if !app.commandState(keymap.UpgradeToIn, "").Enabled {
		t.Fatal("UpgradeToIn should be enabled on an active .md sheet")
	}

	if err := app.routeCommand(keymap.UpgradeToIn); err != nil {
		t.Fatalf("UpgradeToIn failed: %v", err)
	}

	// File handoff: draft.in exists, draft.md removed.
	inPath := filepath.Join(root, "draft.in")
	inBytes, err := os.ReadFile(inPath)
	if err != nil {
		t.Fatalf("upgraded draft.in missing: %v", err)
	}
	if _, err := os.Stat(mdPath); !os.IsNotExist(err) {
		t.Fatalf("superseded draft.md still exists: stat err = %v", err)
	}
	if !strings.Contains(string(inBytes), "/meta") || !strings.Contains(string(inBytes), "https://incipit.dev") {
		t.Fatalf("upgraded draft.in missing /meta or resolved ref link:\n%s", inBytes)
	}

	// Open session and live engine rebound to CapsIn in-place.
	if mdSession.effectiveFormat() != syntax.FormatIn {
		t.Fatalf("session format = %v, want FormatIn", mdSession.effectiveFormat())
	}
	if !el.Editor.Engine.Program().Caps().Has(vocab.CapInOnly) {
		t.Fatal("rebound engine does not have CapInOnly after upgrade")
	}
	if app.commandState(keymap.UpgradeToIn, "").Enabled {
		t.Fatal("UpgradeToIn should be disabled after sheet is already .in")
	}

	if err := app.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen notebook from disk and verify upgraded .in sheet loads cleanly.
	reopened := openNotebookApp(t, root)
	defer reopened.Close()
	if len(reopened.sessions) != 1 {
		t.Fatalf("sessions after reopen = %d, want 1", len(reopened.sessions))
	}
	for _, s := range reopened.sessions {
		if s.effectiveFormat() != syntax.FormatIn {
			t.Fatalf("reopened sheet format = %v, want FormatIn", s.effectiveFormat())
		}
	}
}

func TestExportWindowSurfacesLossReport(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	inSrc := "/meta\ntitle: Lossy Note\n/\n\n# Lossy Note\n\nBody text.\n\n/comment\nHidden author note.\n/\n"
	if err := os.WriteFile(filepath.Join(root, "lossy.in"), []byte(inSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	app := openNotebookApp(t, root)
	defer app.Close()

	var target *sheetSession
	for _, s := range app.sessions {
		target = s
	}
	if target == nil {
		t.Fatal("missing lossy.in session")
	}
	job, ok := app.exportJob("sheet:" + sheetName(target.page))
	if !ok {
		t.Fatal("exportJob did not find lossy.in sheet")
	}
	plan, err := export.PlanSheet(t.TempDir(), job.sheet, app.exportPictures(), nil)
	if err != nil {
		t.Fatalf("PlanSheet failed: %v", err)
	}
	if plan.LossCount() == 0 {
		t.Fatalf("expected LossCount > 0 for .in-only /comment & /meta, got 0")
	}
	if len(plan.Files) != 1 || strings.Contains(plan.Files[0].Body, "Hidden author note.") {
		t.Fatalf("export leaked /comment text: %+v", plan.Files)
	}
}
