package export

import (
	"errors"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/syntax"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

func page(t *testing.T, blocks ...*doc.Node) func() (*doc.Snapshot, error) {
	t.Helper()
	bare, err := doc.NewSnapshot(profile.Schema(), doc.NewInterner(), doc.NewNodeWithID(1, profile.Page, doc.Attrs{}, "", doc.BlockSlot()), 1)
	if err != nil {
		t.Fatal(err)
	}
	tx := bare.Begin(doc.Origin{Class: doc.OriginCommand})
	if err := tx.Apply(doc.Insert{Parent: 1, Nodes: blocks}); err != nil {
		t.Fatal(err)
	}
	snap, err := tx.Commit()
	if err != nil {
		t.Fatal(err)
	}
	return func() (*doc.Snapshot, error) { return snap, nil }
}

func heading(text string) *doc.Node {
	return vocab.NewBlock(profile.Schema(), profile.Heading, doc.Attrs{}, doc.TextItem(text, nil))
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func paths(p Plan) []string {
	var out []string
	for _, f := range p.Files {
		out = append(out, f.Path)
	}
	return out
}

// A sheet is its Markdown in a file named by its title; its pictures are
// copied beside it, a picture used twice once, and its figures link them,
// to the assets folder it gets where one is there already.
func TestPlanSheetLinksItsPicturesWhereTheyGo(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "ab12.png")
	if err := os.WriteFile(src, []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := profile.Schema()
	sheet := Sheet{Title: "Tides: high/low", Read: page(t,
		heading("Tides"),
		profile.NewFigure(s, profile.Picture{Media: "ab12", Width: 4, Height: 3}, "Bay"),
		profile.NewFigure(s, profile.Picture{Media: "ab12", Width: 4, Height: 3}, "Again"),
		profile.NewFigure(s, profile.Picture{Media: "gone", Width: 4, Height: 3}, "Lost"),
	)}
	pictures := func(media string) (Picture, bool) {
		return Picture{Path: src, Name: "bay at dawn.png", Width: 4, Height: 3}, media == "ab12"
	}
	plan, err := PlanSheet(dir, sheet, pictures, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := paths(plan), []string{"Tides high low.md", "assets 2", "assets 2/bay at dawn.png"}; !slices.Equal(got, want) {
		t.Fatalf("files = %v, want %v", got, want)
	}
	if plan.Files[1].Wanted != "assets" || !plan.Files[1].Assets || plan.Files[1].Pictures != 1 || plan.Files[2].Bytes != 3 {
		t.Fatalf("assets = %+v, picture = %+v", plan.Files[1], plan.Files[2])
	}
	want := "# Tides\n\n![Bay](<assets 2/bay at dawn.png>)\n\n![Again](<assets 2/bay at dawn.png>)\n\n![Lost](gone)\n"
	if text := plan.Text(plan.Files[0]); text != want {
		t.Fatalf("text = %q, want %q", text, want)
	}
	top, err := plan.Write(nil)
	if err != nil {
		t.Fatal(err)
	}
	if top != filepath.Join(dir, "Tides high low.md") || read(t, top) != want {
		t.Fatalf("wrote %s: %q", top, read(t, top))
	}
	if read(t, filepath.Join(dir, "assets 2", "bay at dawn.png")) != "png" {
		t.Fatal("the picture was not copied")
	}
}

// A group is a folder of its sheets, its groups folders within; a name
// taken at the destination or in the plan is numbered, and says so.
func TestPlanFolderMirrorsGroupsAndNumbersWhatIsTaken(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "Work"), 0o755); err != nil {
		t.Fatal(err)
	}
	folder := Folder{Name: "Work", Sheets: []Sheet{
		{Title: "Plan", Read: page(t, heading("Plan"))},
		{Title: "Plan", Read: page(t, heading("Plan"))},
		{Title: "...", Read: nil},
	}, Folders: []Folder{{Name: "Specs", Sheets: []Sheet{{Title: "API", Read: page(t, heading("API"))}}}}}
	plan, err := PlanFolder(dir, folder, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Work 2", "Work 2/Plan.md", "Work 2/Plan 2.md", "Work 2/_.md", "Work 2/Specs", "Work 2/Specs/API.md"}
	if got := paths(plan); !slices.Equal(got, want) {
		t.Fatalf("files = %v, want %v", got, want)
	}
	top := plan.Files[0]
	if top.Wanted != "Work" || top.Sheets != 4 || top.Folders != 1 || plan.Files[2].Wanted != "Plan.md" {
		t.Fatalf("folder = %+v, second plan = %+v", top, plan.Files[2])
	}
	if sheets, pictures, groups, _ := plan.Totals(); sheets != 4 || pictures != 0 || groups != 2 {
		t.Fatalf("totals = %d sheets, %d pictures, %d groups", sheets, pictures, groups)
	}
	var steps []int
	written, err := plan.Write(func(n int) { steps = append(steps, n) })
	if err != nil {
		t.Fatal(err)
	}
	if written != filepath.Join(dir, "Work 2") || len(steps) != len(plan.Files) {
		t.Fatalf("wrote %s in %v", written, steps)
	}
	if read(t, filepath.Join(dir, "Work 2", "Specs", "API.md")) != "# API\n" {
		t.Fatal("the group's group was not written")
	}
	// Written again, a plan whose names were taken since overwrites
	// nothing.
	if _, err := plan.Write(nil); !errors.Is(err, ErrTaken) {
		t.Fatalf("writing over what is there = %v, want ErrTaken", err)
	}
}

// Typeset, a sheet is written as the PDF the host makes of it, its
// pictures within it: no assets folder, no front matter.
func TestATypesetSheetIsWrittenAsItsPDF(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sheet := Sheet{Title: "Notes", Read: page(t, heading("Notes"))}
	typeset := func(snap *doc.Snapshot, title string) ([]byte, int, error) {
		if snap == nil || title != "Notes" {
			t.Fatalf("typeset %v %q", snap, title)
		}
		return []byte("%PDF-1.7 notes"), 1, nil
	}
	plan, err := PlanSheet(dir, sheet, nil, typeset)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Files) != 1 || plan.Files[0].Path != "Notes.pdf" || plan.Size(plan.Files[0]) != 14 {
		t.Fatalf("plan = %#v", plan.Files)
	}
	plan.FrontMatter = true
	if _, err := plan.Write(nil); err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(dir, "Notes.pdf")) != "%PDF-1.7 notes" {
		t.Fatal("the PDF is not what was typeset")
	}
}

// Front matter heads a sheet's file with its title, times and tags, as
// YAML reads them back, only where the plan says.
func TestFrontMatterSaysTheSheet(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 20, 9, 14, 0, 0, time.UTC)
	sheet := Sheet{Title: "Plan: Q4", Created: at, Updated: at.Add(time.Hour), Tags: []string{"work", "two words", "yes"},
		Read: page(t, heading("Plan"))}
	plan, err := PlanSheet(t.TempDir(), sheet, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if text := plan.Text(plan.Files[0]); text != "# Plan\n" {
		t.Fatalf("without front matter = %q", text)
	}
	plan.FrontMatter = true
	want := "---\ntitle: \"Plan: Q4\"\ncreated: 2026-11-20T09:14:00Z\nupdated: 2026-11-20T10:14:00Z\n" +
		"tags:\n  - work\n  - two words\n  - \"yes\"\n---\n\n# Plan\n"
	if text := plan.Text(plan.Files[0]); text != want {
		t.Fatalf("front matter = %q, want %q", text, want)
	}
	if plan.Size(plan.Files[0]) != int64(len(want)) {
		t.Fatal("the size is not the text's")
	}
}

// Export is a sink of the notebook's structure: it reads documents and
// writes files, and depends on nothing that holds the notebook or shows
// it, so what it writes is only what the host hands it.
func TestExportDependsOnlyOnStructure(t *testing.T) {
	t.Parallel()
	allowed := []string{"internal/editor/doc", "internal/editor/syntax"}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			p, ok := strings.CutPrefix(strings.Trim(imp.Path.Value, `"`), "github.com/caelyreth/incipit/")
			if !ok {
				continue
			}
			if !slices.Contains(allowed, p) {
				t.Errorf("%s imports %s: export reads structure and syntax only", file, p)
			}
		}
	}
}

func TestWriteRollsBackCreatedArtifactsOnFailure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	missingPic := filepath.Join(dir, "missing.png")
	plan, err := PlanFolder(dir, Folder{
		Name:   "Project",
		Sheets: []Sheet{{Title: "Note", Read: page(t, heading("Hello"))}},
		Folders: []Folder{{
			Name: "Sub",
		}},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Append a picture entry whose source file does not exist mid-write.
	plan.Files = append(plan.Files, File{
		Path:    "Project/broken.png",
		Kind:    KindPicture,
		Picture: Picture{Path: missingPic, Name: "broken.png"},
	})
	if _, err := plan.Write(nil); err == nil {
		t.Fatal("expected Write to fail on missing source picture")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected rollback to remove all newly created export artifacts, remaining: %v", entries)
	}
}

func TestFileNameEscapesWindowsReservedDevicesAndCaseCollisions(t *testing.T) {
	t.Parallel()
	reserved := []string{"CON", "prn", "Aux", "nul", "com1", "COM9", "lpt1", "LPT9"}
	for _, r := range reserved {
		if got := fileName(r); got != r+"_" {
			t.Errorf("fileName(%q) = %q, want %q", r, got, r+"_")
		}
		if got := fileName(r + ".txt"); got != r+"_.txt" {
			t.Errorf("fileName(%q) = %q, want %q", r+".txt", got, r+"_.txt")
		}
	}
	if got := fileName("con .tar.gz"); got != "con_.tar.gz" {
		t.Errorf("fileName(%q) = %q, want %q", "con .tar.gz", got, "con_.tar.gz")
	}
	for _, okName := range []string{"COM0", "COM10", "LPT0", "LPT10", "CONSOLE", "CON_"} {
		if got := fileName(okName); got != okName {
			t.Errorf("fileName(%q) = %q, want unchanged", okName, got)
		}
	}

	dir := t.TempDir()
	folder := Folder{
		Name: "Work",
		Sheets: []Sheet{
			{Title: "Notes", Read: page(t, heading("A"))},
			{Title: "notes", Read: page(t, heading("B"))},
			{Title: "NOTES", Read: page(t, heading("C"))},
			{Title: "CON", Read: page(t, heading("D"))},
			{Title: "con", Read: page(t, heading("E"))},
			{Title: "CON_", Read: page(t, heading("F"))},
		},
		Folders: []Folder{
			{Name: "Sub"},
			{Name: "sub"},
			{Name: "AUX"},
		},
	}
	plan, err := PlanFolder(dir, folder, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"Work",
		"Work/Notes.md",
		"Work/notes 2.md",
		"Work/NOTES 3.md",
		"Work/CON_.md",
		"Work/con_ 2.md",
		"Work/CON_ 3.md",
		"Work/Sub",
		"Work/sub 2",
		"Work/AUX_",
	}
	if got := paths(plan); !slices.Equal(got, want) {
		t.Fatalf("paths = %v, want %v", got, want)
	}
}

func TestFileNameTruncatesOnUTF8ByteBudget(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		title string
	}{
		{"cjk", strings.Repeat("潮", 120)},
		{"emoji", strings.Repeat("🌊", 120)},
		{"mixed", strings.Repeat("a潮🌊", 50)},
		{"trailing dot after cut", strings.Repeat("潮", 66) + ". " + strings.Repeat("本", 20)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := fileName(tc.title)
			if len(got) == 0 || len(got) > 200 {
				t.Fatalf("len(fileName) = %d, want 1..200", len(got))
			}
			if !utf8.ValidString(got) {
				t.Fatalf("fileName produced invalid UTF-8: %q", got)
			}
			if strings.HasSuffix(got, ".") || strings.HasSuffix(got, " ") {
				t.Fatalf("fileName kept trailing dot/space: %q", got)
			}
			dir := t.TempDir()
			plan, err := PlanSheet(dir, Sheet{Title: tc.title, Read: page(t, heading("ok"))}, nil, nil)
			if err != nil {
				t.Fatalf("PlanSheet failed: %v", err)
			}
			if base := filepath.Base(plan.Top); len(base) > 255 {
				t.Fatalf("planned filename %d bytes exceeds 255", len(base))
			}
			if _, err := plan.Write(nil); err != nil {
				t.Fatalf("Write failed: %v", err)
			}
		})
	}
}

func TestPlanSheetSanitizesPictureExtension(t *testing.T) {
	t.Parallel()
	cases := []struct {
		picName string
		want    string
	}{
		{"photo.png ", "assets/photo.png"},
		{"photo.p:ng", "assets/photo.png"},
		{"photo.a*b?c", "assets/photo.abc"},
		{"photo.p\x00\nng", "assets/photo.png"},
		{"photo.", "assets/photo"},
		{"photo. ", "assets/photo"},
		{"CON.p:ng", "assets/CON_.png"},
		{"photo." + strings.Repeat("é", 40), "assets/photo." + strings.Repeat("é", 16)},
	}
	for _, tc := range cases {
		t.Run(tc.picName, func(t *testing.T) {
			dir := t.TempDir()
			src := filepath.Join(t.TempDir(), "src.png")
			if err := os.WriteFile(src, []byte("png"), 0o644); err != nil {
				t.Fatal(err)
			}
			s := profile.Schema()
			sheet := Sheet{Title: "Sheet", Read: page(t,
				profile.NewFigure(s, profile.Picture{Media: "m1", Width: 1, Height: 1}, "cap"),
			)}
			pics := func(media string) (Picture, bool) {
				return Picture{Path: src, Name: tc.picName, Type: "image/png", Width: 1, Height: 1}, media == "m1"
			}
			plan, err := PlanSheet(dir, sheet, pics, nil)
			if err != nil {
				t.Fatalf("PlanSheet failed: %v", err)
			}
			var picPath string
			for _, f := range plan.Files {
				if f.Kind == KindPicture {
					picPath = f.Path
				}
			}
			if picPath != tc.want {
				t.Fatalf("picPath = %q, want %q", picPath, tc.want)
			}
			base := filepath.Base(picPath)
			if strings.ContainsAny(base, `/\:*?"<>|`) {
				t.Fatalf("picPath contains forbidden char: %q", base)
			}
			for _, r := range base {
				if unicode.IsControl(r) {
					t.Fatalf("picPath contains control char: %q", base)
				}
			}
			if _, err := plan.Write(nil); err != nil {
				t.Fatalf("Write failed: %v", err)
			}
		})
	}
}

func TestPlanSheetStripsCommentsAndReportsLoss(t *testing.T) {
	t.Parallel()
	inSrc := "/meta\ntitle: Publish Test\n/\n\n# Publish Test\n\nVisible prose.\n\n/comment\nPrivate drafting note.\n/\n"
	snap, err := syntax.CodecFor(syntax.FormatIn).Parse([]byte(inSrc))
	if err != nil {
		t.Fatal(err)
	}
	sheet := Sheet{
		Title: "Publish Test",
		Read:  func() (*doc.Snapshot, error) { return snap, nil },
	}

	// 1. Markdown export strips /comment and populates LossReport.
	mdPlan, err := PlanSheet(t.TempDir(), sheet, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(mdPlan.Files) != 1 {
		t.Fatalf("mdPlan files = %d, want 1", len(mdPlan.Files))
	}
	mdFile := mdPlan.Files[0]
	if !strings.Contains(mdFile.Body, "Visible prose.") {
		t.Fatalf("md export missing visible prose:\n%s", mdFile.Body)
	}
	if strings.Contains(mdFile.Body, "Private drafting note.") {
		t.Fatalf("md export leaked /comment content:\n%s", mdFile.Body)
	}
	if mdFile.Loss.Empty() || !mdFile.HasLoss() || mdFile.LossCount() == 0 || mdPlan.LossCount() == 0 {
		t.Fatalf("expected non-empty LossReport for /comment and /meta, got %+v", mdFile.Loss)
	}
	if summary := mdFile.LossKindSummary(); !strings.Contains(summary, "comment") {
		t.Fatalf("LossKindSummary() = %q, expected comment kind", summary)
	}

	// 2. PDF/print export passes a comment-stripped snapshot to Typeset and skips unused Markdown emission.
	var received *doc.Snapshot
	pdfPlan, err := PlanSheet(t.TempDir(), sheet, nil, func(s *doc.Snapshot, title string) ([]byte, int, error) {
		received = s
		return []byte("%PDF-1.4\n"), 1, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if received == nil {
		t.Fatal("typeset did not receive snapshot")
	}
	var sawComment bool
	var allText strings.Builder
	received.Root().Walk(func(n *doc.Node) bool {
		if n.Kind() == profile.Comment {
			sawComment = true
		}
		for _, sl := range n.Slots() {
			if sl.IsInline() {
				allText.WriteString(sl.Content().Text())
				allText.WriteByte('\n')
			}
		}
		return true
	})
	if sawComment || strings.Contains(allText.String(), "Private drafting note.") {
		t.Fatalf("PDF typeset snapshot leaked /comment block: sawComment=%v text=%q", sawComment, allText.String())
	}
	if !strings.Contains(allText.String(), "Visible prose.") {
		t.Fatalf("PDF typeset snapshot lost visible prose: %q", allText.String())
	}
	if len(pdfPlan.Files) != 1 || len(pdfPlan.Files[0].Typeset) == 0 {
		t.Fatalf("unexpected pdfPlan files: %+v", pdfPlan.Files)
	}
	if pdfPlan.Files[0].Body != "" {
		t.Fatalf("expected PDF plan to skip unused Markdown Body emission, got %q", pdfPlan.Files[0].Body)
	}
}
