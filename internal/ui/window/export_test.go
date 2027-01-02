package window

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caelyreth/incipit/internal/app/export"
	"github.com/caelyreth/incipit/internal/app/themes"
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/syntax"
	"github.com/caelyreth/incipit/internal/editor/vocab"
	"github.com/caelyreth/incipit/internal/ui/pdf"
	"github.com/caelyreth/incipit/internal/ui/shell"
	"github.com/caelyreth/incipit/locales"
	"ekesti.dev/etch/sys/input"
	"ekesti.dev/etch/sys/paths"
	"ekesti.dev/etch/ui/uitest"
)

// A group exports as a folder of its sheets, its groups folders within,
// each sheet read as it stands, open or not.
func TestExportingAGroupWritesItsSheetsAndGroups(t *testing.T) {
	t.Parallel()
	app, err := NewAppState()
	if err != nil {
		t.Fatal(err)
	}
	work := app.NewGroup("", shell.Last)
	app.RenameGroup(work, "Work")
	specs := app.NewGroup(work, shell.Last)
	app.RenameGroup(specs, "Specs")
	app.NewSheet(work, shell.Last)
	nameActivePage(t, app, "Plan")
	app.NewSheet(specs, shell.Last)
	nameActivePage(t, app, "")

	job, ok := app.exportJob("group:" + work)
	if !ok || job.name != "Work" || job.sheets != 2 {
		t.Fatalf("job = %+v, %v", job, ok)
	}
	if plan := job.folder.Sheets[0]; plan.Title != "Plan" || plan.Created.IsZero() || plan.Updated.IsZero() {
		t.Fatalf("the sheet goes without its times: %+v", plan)
	}
	dir := t.TempDir()
	plan, err := export.PlanFolder(dir, job.folder, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	top, err := plan.Write(nil)
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	filepath.WalkDir(top, func(path string, d os.DirEntry, _ error) error {
		if !d.IsDir() {
			rel, _ := filepath.Rel(dir, path)
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	slices.Sort(files)
	if want := []string{"Work/Plan.md", "Work/Specs/Untitled.md"}; !slices.Equal(files, want) {
		t.Fatalf("files = %v, want %v", files, want)
	}
	if _, ok := app.exportJob("group:404"); ok {
		t.Fatal("a group the library does not hold exports")
	}
}

// As PDF, an export typesets each sheet as its page reads, even one that
// holds nothing.
func TestAnExportTypesetsSheetsAsPDF(t *testing.T) {
	t.Parallel()
	app, err := NewAppState()
	if err != nil {
		t.Fatal(err)
	}
	app.exportPDF = true
	typeset := app.exportTypeset()
	if typeset == nil {
		t.Fatal("no typesetter for PDF")
	}
	snap, err := profile.EmptyPage(1, 1, doc.NewInterner())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []*doc.Snapshot{snap, nil} {
		out, pages, err := typeset(s, "Sheet")
		if err != nil || pages != 1 || !bytes.HasPrefix(out, []byte("%PDF-")) {
			t.Fatalf("%d pages, %d bytes: %v", pages, len(out), err)
		}
	}
	app.exportPDF = false
	if app.exportTypeset() != nil {
		t.Fatal("Markdown is typeset")
	}
}

// A PDF is previewed as its pages, as many as it has, each drawn as it
// shows; paper chosen lays them out anew.
func TestAnExportPreviewsItsPages(t *testing.T) {
	t.Parallel()
	app, err := NewAppState()
	if err != nil {
		t.Fatal(err)
	}
	app.exportPDF = true
	snap, err := profile.EmptyPage(1, 1, doc.NewInterner())
	if err != nil {
		t.Fatal(err)
	}
	sheet := export.Sheet{Title: "Tide", Read: func() (*doc.Snapshot, error) { return snap, nil }}
	job := &exportJob{name: "Tide", sheet: sheet, sheets: 1, dir: t.TempDir()}
	app.exporting = job
	plan, err := export.PlanSheet(job.dir, sheet, nil, app.exportTypeset())
	if err != nil {
		t.Fatal(err)
	}
	job.plan, job.shown = &plan, plan.Files[0].Path

	tester := newWindowTester(t, app.exportView, 880, 1200) // tall enough for a whole page
	tester.Frame()
	shown, ok := tester.Access(locales.ExportPage("1", "1"))
	if !ok {
		t.Fatalf("no page is shown: %v", tester.Texts())
	}
	if got, want := shown.Bounds.H/shown.Bounds.W, pdf.A4.Height/pdf.A4.Width; got < want-0.01 || got > want+0.01 {
		t.Fatalf("the page is shown %+v, not as A4", shown.Bounds)
	}
	pages := job.pages
	if pages == nil {
		t.Fatal("no page is asked for")
	}
	for wait := time.Now().Add(10 * time.Second); pages.page(0, 300) == nil; time.Sleep(5 * time.Millisecond) {
		if err := pages.failed(); err != nil || time.Now().After(wait) {
			t.Fatalf("the page is not drawn: %v", err)
		}
	}

	app.setExportPaper(pdf.Letter)
	if app.exportPaper() != pdf.Letter || job.pages != nil || job.plan != nil {
		t.Fatal("the paper chosen leaves the pages as they were")
	}
	l, err := app.exportLayout()(snap, "Tide")
	if err != nil || l.Paper() != pdf.Letter {
		t.Fatalf("laid out on %+v: %v", l.Paper(), err)
	}
}

func TestExportPagesWakeRoutesThroughOnUI(t *testing.T) {
	t.Parallel()
	app, err := NewAppState()
	if err != nil {
		t.Fatal(err)
	}
	app.exportPDF = true
	snap, err := profile.EmptyPage(1, 1, doc.NewInterner())
	if err != nil {
		t.Fatal(err)
	}
	sheet := export.Sheet{Title: "Tide", Read: func() (*doc.Snapshot, error) { return snap, nil }}
	job := &exportJob{name: "Tide", sheet: sheet, sheets: 1, dir: t.TempDir()}
	app.exporting = job
	f := export.File{Kind: export.KindSheet, Path: "Tide.pdf", Pages: 1}
	pages := app.exportPages(job, f)
	// Requesting a page and dropping while closing exercises wake() via onUI under -race.
	pages.page(0, 200)
	app.closing.Store(true)
	job.dropPages()
}

// A PDF is dark ink on white paper whatever the theme, or in the light or
// the dark theme chosen, to its pages' edges.
func TestAnExportIsInTheColorsChosen(t *testing.T) {
	t.Parallel()
	app, err := NewAppState()
	if err != nil {
		t.Fatal(err)
	}
	app.exportPDF = true
	app.Product.Appearance.LightTheme, app.Product.Appearance.DarkTheme = "gruvbox-light", "nord"
	snap, err := profile.EmptyPage(1, 1, doc.NewInterner())
	if err != nil {
		t.Fatal(err)
	}
	for colors, id := range map[exportColors]string{colorsPrint: "", colorsLight: "gruvbox-light", colorsDark: "nord"} {
		want := color.RGBA{R: 255, G: 255, B: 255, A: 255}
		if id != "" {
			entry, _ := themes.Builtin(id)
			want = color.RGBA(entry.Palette.Page)
		}
		app.setExportColors(colors)
		l, err := app.exportLayout()(snap, "Tide")
		if err != nil {
			t.Fatal(err)
		}
		img := l.Image(0, 200)
		// In the margin, and where the text stands.
		for _, at := range []image.Point{{X: 2, Y: 2}, {X: 100, Y: 26}} {
			if got := img.RGBAAt(at.X, at.Y); got != want {
				t.Errorf("%q: %v is %v, not %v", id, at, got, want)
			}
		}
	}
}

func TestExportSummaryReflectsPDFModeAndDefaultDirFallback(t *testing.T) {
	app, err := NewAppState()
	if err != nil {
		t.Fatal(err)
	}
	job := &exportJob{name: "Notes", sheets: 2}
	app.exportPDF = false
	if got := app.exportSummary(job); got != locales.ExportMarkdown()+" · "+locales.ExportReading(2) {
		t.Fatalf("markdown summary = %q", got)
	}
	app.exportPDF = true
	if got := app.exportSummary(job); got != locales.Pdf()+" · "+locales.ExportReading(2) {
		t.Fatalf("pdf summary = %q", got)
	}

	docs := t.TempDir()
	paths.Set(paths.Desktop, filepath.Join(t.TempDir(), "no-desktop"))
	paths.Set(paths.Documents, docs)
	t.Cleanup(func() {
		paths.Set(paths.Desktop, "")
		paths.Set(paths.Documents, "")
	})
	if got := defaultExportDir(); got != docs {
		t.Fatalf("defaultExportDir = %q, want fallback %q", got, docs)
	}
}

func TestExportViewBoundsWithLongFolderName(t *testing.T) {
	t.Parallel()
	app, err := NewAppState()
	if err != nil {
		t.Fatal(err)
	}
	longDir := filepath.Join(t.TempDir(), "VeryLongUnbrokenExportDestinationFolderName")
	longFolder := "VeryLongUnbrokenSubfolderNameForPreviewBoundsVerification"
	app.exporting = &exportJob{
		name:  "Work",
		group: true,
		dir:   longDir,
		shown: longFolder,
		plan: &export.Plan{
			Files: []export.File{
				{Path: longFolder, Kind: export.KindFolder, Sheets: 1},
			},
		},
	}

	tester := newWindowTester(t, app.exportView, 900, 620)
	tester.Frame()

	place, ok := tester.Access(locales.ExportPlace())
	if !ok || place.Bounds.W <= 0 || place.Bounds.X < 24 || place.Bounds.X+place.Bounds.W > 344 {
		t.Fatalf("export-place button %+v (ok=%v) escaped files panel", place.Bounds, ok)
	}
	if !tester.HasText(locales.ExportFiles()) {
		t.Fatalf("missing %q in export texts: %v", locales.ExportFiles(), tester.Texts())
	}
	metaRect, ok := tester.Find(locales.SheetsCount(1))
	if !ok || metaRect.X < 356 || metaRect.X+metaRect.W > 900-24 {
		t.Fatalf("preview folder meta %+v (ok=%v) escaped preview panel", metaRect, ok)
	}
}

func TestShownPathForWindowsKeepsNativePath(t *testing.T) {
	t.Parallel()
	winPath := `C:\Users\admini\Documents\Exports`
	if got := shownPathFor(winPath, `C:\Users\admini`, "windows"); got != winPath {
		t.Fatalf("windows shownPathFor = %q, want %q", got, winPath)
	}
}

func TestExportWindowEnterRespectsFocusedCancelButton(t *testing.T) {
	t.Parallel()
	app, err := NewAppState()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	sheet := export.Sheet{Title: "Draft"}
	plan, err := export.PlanSheet(dir, sheet, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	job := &exportJob{
		name:   "Draft",
		sheet:  sheet,
		sheets: 1,
		dir:    dir,
		plan:   &plan,
		shown:  plan.Files[0].Path,
	}
	app.exporting = job

	tester := newWindowTester(t, app.exportView, 900, 620)
	tester.Frame()

	// Tab to the Cancel button, then press Enter: Cancel must handle Enter
	// instead of exportView hijacking Enter to runExport.
	focusedCancel := false
	for range 20 {
		tester.Key(0, input.KeyTab)
		tester.Frame()
		if tester.Focused(locales.Cancel()) {
			focusedCancel = true
			break
		}
	}
	if !focusedCancel {
		t.Fatalf("could not focus Cancel button via Tab")
	}
	tester.Key(0, input.KeyEnter)
	tester.Frame()
	if job.writing {
		t.Fatal("pressing Enter on focused Cancel button launched export")
	}
	if _, err := os.Stat(filepath.Join(dir, "Draft.md")); err == nil {
		t.Fatal("pressing Enter on focused Cancel button wrote Draft.md")
	}
}

func TestExportDestinationPickerLaysOutHorizontallyWithoutOverlap(t *testing.T) {
	t.Parallel()
	app, err := NewAppState()
	if err != nil {
		t.Fatal(err)
	}
	snap, err := profile.EmptyPage(1, 1, doc.NewInterner())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "Desktop")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	sheet := export.Sheet{Title: "Draft", Read: func() (*doc.Snapshot, error) { return snap, nil }}
	plan, err := export.PlanSheet(dir, sheet, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	app.exporting = &exportJob{
		name:   "Draft",
		sheet:  sheet,
		sheets: 1,
		dir:    dir,
		plan:   &plan,
		shown:  plan.Files[0].Path,
	}

	tester := newWindowTester(t, app.exportView, 900, 620)
	tester.Frame()

	tree := tester.tv.Root().Dev().TreeSnapshot()
	var btnID uint64
	for _, n := range tree {
		if n.Role == input.RoleButton && n.Label == locales.ExportPlace() {
			btnID = uint64(n.ID)
			break
		}
	}
	if btnID == 0 {
		t.Fatalf("Export destination picker button (%q) not found", locales.ExportPlace())
	}
	type childBox struct {
		kind string
		x, w float64
	}
	collectChildren := func(parentID uint64) []childBox {
		var out []childBox
		for _, n := range tree {
			if uint64(n.Parent) == parentID && n.Bounds.W > 0 {
				out = append(out, childBox{kind: n.Kind, x: n.Bounds.X, w: n.Bounds.W})
			}
		}
		return out
	}
	children := collectChildren(btnID)
	if len(children) == 1 && children[0].kind == "Row" {
		for _, n := range tree {
			if uint64(n.Parent) == btnID && n.Kind == "Row" {
				children = collectChildren(uint64(n.ID))
				break
			}
		}
	}
	if len(children) != 3 {
		t.Fatalf("expected 3 children (folder icon, label, chevron) in destination picker, got %d: %+v", len(children), children)
	}
	if children[0].x+children[0].w > children[1].x {
		t.Fatalf("folder icon (%+v) overlaps folder label (%+v)", children[0], children[1])
	}
	if children[1].x+children[1].w > children[2].x {
		t.Fatalf("folder label (%+v) overlaps chevron icon (%+v)", children[1], children[2])
	}
}

func TestExportPreviewPagesDoesNotCullPage2WhenScrolled(t *testing.T) {
	t.Parallel()
	app := openNotebookApp(t, t.TempDir())
	app.exportPDF = true

	// Build a multi-page sheet (~2+ PDF pages) so scrolling past page 1 brings page 2 into view.
	var sb strings.Builder
	for i := range 90 {
		fmt.Fprintf(&sb, "Paragraph %d: The quick brown fox jumps over the lazy dog across several lines of body copy to force multiple pages in the PDF preview. ", i+1)
	}
	typeIntoActivePage(t, app, sb.String())
	session, _, ok := app.activeSession()
	if !ok {
		t.Fatal("active session not found")
	}
	sheet := app.exportSheet(session)
	dir := t.TempDir()
	plan, err := export.PlanSheet(dir, sheet, nil, app.exportTypeset())
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Files) == 0 || plan.Files[0].Pages < 2 {
		t.Fatalf("expected multi-page PDF plan, got %+v", plan.Files)
	}
	app.exporting = &exportJob{
		name:   "MultiPage",
		sheet:  sheet,
		sheets: 1,
		dir:    dir,
		plan:   &plan,
		shown:  plan.Files[0].Path,
	}
	defer app.exporting.dropPages()

	tester := newWindowTester(t, app.exportView, 900, 620)
	tester.Frame()

	// Wait for page 1 async layout+rasterization to finish.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tester.Frame()
		if app.exporting.pages != nil {
			app.exporting.pages.mu.Lock()
			_, haveP0 := app.exporting.pages.drawn[0]
			app.exporting.pages.mu.Unlock()
			if haveP0 {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Page 2 starts below the fold and must stay culled before scrolling.
	app.exporting.pages.mu.Lock()
	_, p1BeforeScroll := app.exporting.pages.drawn[1]
	_, p1WantedBeforeScroll := app.exporting.pages.wanted[1]
	app.exporting.pages.mu.Unlock()
	if p1BeforeScroll || p1WantedBeforeScroll {
		t.Fatal("page 2 was unexpectedly requested before scrolling into view")
	}

	// Scroll preview down well past page 1's height so page 2 is in the viewport
	// and scrollY > pageBox.Visible.H (the exact condition that previously culled page 2).
	var previewX, previewY float64
	for _, n := range tester.tv.Root().Dev().TreeSnapshot() {
		if n.Role == input.RoleImage && n.Bounds.W > 100 && n.Bounds.H > 100 {
			previewX = n.Bounds.X + n.Bounds.W/2
			previewY = n.Bounds.Y + min(n.Bounds.H/2, 120)
			break
		}
	}
	if previewX == 0 {
		t.Fatal("PDF preview page 1 box not found")
	}
	for range 12 {
		tester.tv.Scroll(previewX, previewY, 0, 120)
		tester.Frame()
	}

	// Page 2 (index 1) must be requested and rasterized instead of wrongly culled.
	deadline = time.Now().Add(5 * time.Second)
	haveP1 := false
	for time.Now().Before(deadline) {
		tester.Frame()
		app.exporting.pages.mu.Lock()
		_, haveP1 = app.exporting.pages.drawn[1]
		app.exporting.pages.mu.Unlock()
		if haveP1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !haveP1 {
		t.Fatal("page 2 (index 1) was never requested/rasterized after scrolling past page 1 (wrongly culled)")
	}
}

func TestExportPreviewPage2RendersTextOnL1ScrollWithoutRootRebuild(t *testing.T) {
	t.Parallel()
	app := openNotebookApp(t, t.TempDir())
	app.exportPDF = true

	var sb strings.Builder
	sb.WriteString("# Title\n\n")
	for i := range 12 {
		fmt.Fprintf(&sb, "## Section %d\n\nParagraph %d: The quick brown fox jumps over the lazy dog across several lines of body copy to force two pages.\n\n", i+1, i+1)
	}
	el := app.pageElement()
	if el == nil {
		t.Fatal("active page element not found")
	}
	slice, _ := syntax.ParseMarkdownSlice(sb.String(), syntax.MarkdownSliceOptions{})
	if !el.Editor.Do(vocab.Paste{Slice: slice, Text: sb.String()}, time.Now()) {
		t.Fatal("paste failed")
	}
	session, _, ok := app.activeSession()
	if !ok {
		t.Fatal("active session not found")
	}
	sheet := app.exportSheet(session)
	dir := t.TempDir()
	plan, err := export.PlanSheet(dir, sheet, nil, app.exportTypeset())
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Files) == 0 || plan.Files[0].Pages != 2 {
		t.Fatalf("expected 2-page PDF plan, got %+v", plan.Files)
	}
	app.exporting = &exportJob{
		name:   "TwoPage",
		sheet:  sheet,
		sheets: 1,
		dir:    dir,
		plan:   &plan,
		shown:  plan.Files[0].Path,
	}
	defer app.exporting.dropPages()

	// Use uitest.NewTestRoot directly without forced root rev.Touch() or accessibility enabled,
	// matching a live production export window scrolling under the L1 overscan threshold.
	tv, err := uitest.NewTestRoot(app.exportView, uitest.TestRootOpts{
		Width:   880,
		Height:  720,
		Scale:   2,
		Backend: "noop",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer tv.Close()
	on := true
	tv.OverrideEnv(uitest.EnvOverride{Focused: &on, Active: &on})
	tv.StepFrame(16 * time.Millisecond)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tv.StepFrame(16 * time.Millisecond)
		if app.exporting.pages != nil {
			app.exporting.pages.mu.Lock()
			_, haveP0 := app.exporting.pages.drawn[0]
			app.exporting.pages.mu.Unlock()
			if haveP0 {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	tv.StepFrame(16 * time.Millisecond)

	var previewX, previewY float64
	for _, n := range tv.Root().Dev().TreeSnapshot() {
		if n.Role == input.RoleImage && n.Bounds.W > 100 && n.Bounds.H > 100 {
			previewX = n.Bounds.X + n.Bounds.W/2
			previewY = n.Bounds.Y + min(n.Bounds.H/2, 120)
			break
		}
	}
	if previewX == 0 {
		t.Fatal("PDF preview page 1 box not found")
	}

	// Scroll 600 DIPs (< 1024 DIP overscan) in realistic increments so page 2 enters view.
	for range 15 {
		tv.Scroll(previewX, previewY, 0, 40)
		tv.StepFrame(16 * time.Millisecond)
	}

	haveP1 := false
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tv.StepFrame(16 * time.Millisecond)
		app.exporting.pages.mu.Lock()
		_, haveP1 = app.exporting.pages.drawn[1]
		app.exporting.pages.mu.Unlock()
		if haveP1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !haveP1 {
		t.Fatal("page 2 was never requested/rasterized after L1 scroll without forced root rebuild")
	}
	// Step one frame so wake() -> invalidateExport() composites the rasterized page 2 image.
	tv.StepFrame(16 * time.Millisecond)

	shot := tv.Screenshot()
	dark := 0
	for y := 400; y < 1100; y++ {
		for x := 760; x < 1680; x++ {
			c := shot.NRGBAAt(x, y)
			if c.R < 160 && c.G < 160 && c.B < 160 {
				dark++
			}
		}
	}
	if dark < 1000 {
		t.Fatalf("page 2 rendered without visible text ink in screenshot (dark pixels=%d)", dark)
	}
}

func TestExportPDFPreviewStripsCommentsAndReusesCachedLayout(t *testing.T) {
	t.Parallel()
	app, err := NewAppState()
	if err != nil {
		t.Fatal(err)
	}
	app.exportPDF = true

	// Build two sheets: one with a huge /comment block and one without it.
	// If /comment leaked into PDF preview, it would inflate page count and pixels.
	commentBody := strings.Repeat("SECRET PRIVATE COMMENT LINE THAT MUST NEVER APPEAR IN PDF PREVIEW.\n", 80)
	withCommentSrc := "# Public Title\n\nVisible prose only.\n\n/comment\n" + commentBody + "/\n"
	cleanSrc := "# Public Title\n\nVisible prose only.\n"

	codec := syntax.CodecFor(syntax.FormatIn)
	snapWithComment, err := codec.Parse([]byte(withCommentSrc))
	if err != nil {
		t.Fatal(err)
	}
	snapClean, err := codec.Parse([]byte(cleanSrc))
	if err != nil {
		t.Fatal(err)
	}

	cleanLayout, err := app.exportLayout()(snapClean, "Public Title")
	if err != nil {
		t.Fatal(err)
	}
	wantImg := cleanLayout.Image(0, 300)

	uiCh := make(chan func(), 8)
	app.onUIHook = func(fn func()) { uiCh <- fn }

	readCount := 0
	sheet := export.Sheet{
		Title: "Public Title",
		Read: func() (*doc.Snapshot, error) {
			readCount++
			return snapWithComment, nil
		},
	}
	job := &exportJob{name: "Public Title", sheet: sheet, sheets: 1, dir: t.TempDir()}
	app.exporting = job
	defer job.dropPages()

	app.planExport()
	select {
	case fn := <-uiCh:
		fn()
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for planExport")
	}

	if job.planErr != nil || job.plan == nil || len(job.plan.Files) != 1 {
		t.Fatalf("unexpected plan result: plan=%+v err=%v", job.plan, job.planErr)
	}
	f := job.plan.Files[0]
	if f.Pages != cleanLayout.Pages() {
		t.Fatalf("planned PDF pages = %d, want %d (comment-stripped)", f.Pages, cleanLayout.Pages())
	}
	cached := job.layouts[f.Path]
	if cached == nil {
		t.Fatalf("expected planExport to cache *pdf.Layout for %q", f.Path)
	}
	if readCount != 1 {
		t.Fatalf("sheet.Read called %d times during planExport, want 1", readCount)
	}

	// Cached preview path: exportPages must reuse cached *pdf.Layout with zero extra sheet.Read.
	pages := app.exportPages(job, f)
	if pages.layout != cached {
		t.Fatal("exportPages did not reuse cached *pdf.Layout from planExport")
	}
	var bm *pageBitmap
	for wait := time.Now().Add(10 * time.Second); bm == nil; time.Sleep(5 * time.Millisecond) {
		bm = pages.page(0, 300)
		if err := pages.failed(); err != nil || time.Now().After(wait) {
			t.Fatalf("cached preview page failed to draw: %v", err)
		}
	}
	if readCount != 1 {
		t.Fatalf("cached exportPages re-read sheet (readCount=%d, want 1)", readCount)
	}
	if !bytes.Equal(bm.pix, wantImg.Pix) {
		t.Fatal("cached PDF preview pixels differ from comment-free layout (possible /comment leak)")
	}

	// Fallback uncached path: clearing job.layouts must still strip /comment blocks in preview.
	job.dropPages()
	job.layouts = nil
	fallback := app.exportPages(job, f)
	var fb *pageBitmap
	for wait := time.Now().Add(10 * time.Second); fb == nil; time.Sleep(5 * time.Millisecond) {
		fb = fallback.page(0, 300)
		if err := fallback.failed(); err != nil || time.Now().After(wait) {
			t.Fatalf("fallback preview page failed to draw: %v", err)
		}
	}
	if !bytes.Equal(fb.pix, wantImg.Pix) {
		t.Fatal("fallback PDF preview pixels differ from comment-free layout (/comment leaked)")
	}
}
