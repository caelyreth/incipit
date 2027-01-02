package storage

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caelyreth/incipit/internal/app/library"
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/syntax"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// TestGoalB1DeleteNoSyncRebuildsZeroDataLoss proves Goal B1: deleting the
// entire .nosync/ directory (cache.sqlite, lock, wal) loses zero user data —
// reopening rebuilds 100% of .in and .md sheets, nested folders, smart folders,
// pins, tasks (keyed by structural anchor), summaries, tags, and managed media
// cleanly from the plain-file notebook truth.
func TestGoalB1DeleteNoSyncRebuildsZeroDataLoss(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := openStore(t, root)

	pic, err := s.AddMedia(picture(t, 4, 3, 42), "tide.png")
	if err != nil {
		t.Fatal(err)
	}

	// Build a rich .in sheet with heading (= ...), tags, tasks (-- / -+), and figure referencing pic.
	inSnap, err := syntax.CodecFor(FormatIn).Parse([]byte("= Tides & Moons\n\nWaves crash on #coastal rocks #ocean.\n\n-- Check tide chart\n-+ Pack notebook\n"))
	if err != nil {
		t.Fatal(err)
	}
	inSnap = withFigures(t, inSnap, pic.Hash)
	inSummary := Summarize(inSnap.Root())

	// Build a .md sheet inside a nested folder.
	mdOrig := []byte("## Field Notes\n\nObserving _pelicans_ at #dawn.\n\n- [ ] Sketch harbor\n")
	mdSnap, err := syntax.CodecFor(FormatMarkdown).Parse(mdOrig)
	if err != nil {
		t.Fatal(err)
	}
	mdSummary := Summarize(mdSnap.Root())

	// Build library with real nested folders, icons/colors, pins, smart folder, and trash.
	shelf := library.New()
	essays, err := shelf.AddGroup(0, "Essays")
	if err != nil {
		t.Fatal(err)
	}
	if err := shelf.StyleGroup(essays, "feather", 4); err != nil {
		t.Fatal(err)
	}
	if err := shelf.PinGroup(essays, true); err != nil {
		t.Fatal(err)
	}
	drafts, err := shelf.AddGroup(essays, "Drafts")
	if err != nil {
		t.Fatal(err)
	}
	smart, err := shelf.AddSmartGroupAt(essays, "Open Work", "has:task", 0)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := shelf.AddSheet(1, essays, now); err != nil {
		t.Fatal(err)
	}
	if err := shelf.PinSheet(1, true); err != nil {
		t.Fatal(err)
	}
	if err := shelf.AddSheet(2, drafts, now); err != nil {
		t.Fatal(err)
	}

	saver := s.Autosave()
	saver.Library(shelf.Records())
	saver.ContentWithFormat(1, FormatIn, inSummary, inSnap)
	saver.ContentWithFormat(2, FormatMarkdown, mdSummary, mdSnap)
	if err := saver.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// Verify real plain files exist on disk in real folders.
	inPath := filepath.Join(root, "Essays", "Tides & Moons.in")
	mdPath := filepath.Join(root, "Essays", "Drafts", "Field Notes.md")
	if _, err := os.Stat(inPath); err != nil {
		t.Fatalf("expected plain .in file at %s: %v", inPath, err)
	}
	if _, err := os.Stat(mdPath); err != nil {
		t.Fatalf("expected plain .md file at %s: %v", mdPath, err)
	}

	// GOAL B1 TEST: Delete the entire .nosync/ directory!
	if err := os.RemoveAll(filepath.Join(root, noSyncName)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, noSyncName)); !os.IsNotExist(err) {
		t.Fatal(".nosync was not deleted")
	}

	// Reopen and verify 100% lossless rebuild.
	reopened := openStore(t, root)
	defer reopened.Close()
	if !reopened.cacheRebuilt {
		t.Fatal("expected cacheRebuilt=true after deleting .nosync/")
	}
	nb, err := reopened.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(nb.Pages) != 2 {
		t.Fatalf("rebuilt pages = %d, want 2: %+v", len(nb.Pages), nb.Pages)
	}

	byKey := map[PageKey]Page{}
	for _, p := range nb.Pages {
		byKey[p.Key] = p
	}
	if p1 := byKey[1]; p1.Format != FormatIn || !p1.Summary.Equal(inSummary) {
		t.Fatalf("rebuilt page 1 = (%v, %+v), want (in, %+v)", p1.Format, p1.Summary, inSummary)
	}
	if p2 := byKey[2]; p2.Format != FormatMarkdown || !p2.Summary.Equal(mdSummary) {
		t.Fatalf("rebuilt page 2 = (%v, %+v), want (markdown, %+v)", p2.Format, p2.Summary, mdSummary)
	}

	// Verify structural-anchor tasks table rebuilt cleanly for both sheets.
	t1, err := reopened.TasksForPage(1)
	if err != nil || len(t1) != 2 || t1[0].Done || !t1[1].Done || t1[0].Anchor == "" || t1[0].Anchor == t1[1].Anchor {
		t.Fatalf("rebuilt tasks page 1 = %+v, err = %v", t1, err)
	}
	t2, err := reopened.TasksForPage(2)
	if err != nil || len(t2) != 1 || t2[0].Done || t2[0].Text != "Sketch harbor" {
		t.Fatalf("rebuilt tasks page 2 = %+v, err = %v", t2, err)
	}

	// Verify folders, nested folders, smart folders, icons, colors, and pins rebuilt.
	restoredLib := library.Restore(nb.Library)
	gEssays, ok := restoredLib.Group(essays)
	if !ok || gEssays.Name != "Essays" || gEssays.Icon != "feather" || gEssays.Color != 4 || !gEssays.Pinned {
		t.Fatalf("rebuilt Essays group = %+v, %v", gEssays, ok)
	}
	gDrafts, ok := restoredLib.Group(drafts)
	if !ok || gDrafts.Name != "Drafts" || gDrafts.Parent != essays {
		t.Fatalf("rebuilt Drafts group = %+v, %v", gDrafts, ok)
	}
	gSmart, ok := restoredLib.Group(smart)
	if !ok || gSmart.Query != "has:task" || gSmart.Parent != essays {
		t.Fatalf("rebuilt smart folder = %+v, %v", gSmart, ok)
	}
	if sh1, ok := restoredLib.Sheet(1); !ok || sh1.Group != essays || !sh1.Pinned {
		t.Fatalf("rebuilt sheet 1 = %+v, %v", sh1, ok)
	}
	if sh2, ok := restoredLib.Sheet(2); !ok || sh2.Group != drafts {
		t.Fatalf("rebuilt sheet 2 = %+v, %v", sh2, ok)
	}

	// Verify managed media metadata rebuilt cleanly from Media/ on disk.
	gotMedia, ok := reopened.Media(pic.Hash)
	if !ok || gotMedia.Width != 4 || gotMedia.Height != 3 || gotMedia.Type != "image/png" {
		t.Fatalf("rebuilt media = %+v, %v", gotMedia, ok)
	}

	// Verify full content loads cleanly for both .in and .md sheets.
	back1, err := reopened.LoadPage(1, profile.Schema(), doc.NewInterner())
	if err != nil || back1 == nil || !Summarize(back1.Root()).Equal(inSummary) {
		t.Fatalf("reloaded .in page 1 mismatch: %v", err)
	}
	back2, err := reopened.LoadPage(2, profile.SchemaFor(vocab.CapsMarkdown), doc.NewInterner())
	if err != nil || back2 == nil || !Summarize(back2.Root()).Equal(mdSummary) {
		t.Fatalf("reloaded .md page 2 mismatch: %v", err)
	}
}

func TestParseMetaOnlyColdStartupAndStatDiff(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "huge.in")
	var b bytes.Buffer
	b.WriteString("/meta\n/title = Cold Fast Start\n/created = 2026-01-01T00:00:00Z\n/tags = alpha, beta\n/\n\n")
	// Append 64 KiB of body prose after /meta.
	b.WriteString(strings.Repeat("The tide rises and falls across the harbor stones.\n\n", 1200))
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	hdr, ok, err := ScanMetaOnly(path)
	if err != nil || !ok {
		t.Fatalf("ScanMetaOnly = %+v, %v, %v", hdr, ok, err)
	}
	if hdr.Title != "Cold Fast Start" || hdr.Created != "2026-01-01T00:00:00Z" || len(hdr.Tags) != 2 {
		t.Fatalf("unexpected MetaHeader: %+v", hdr)
	}

	// Opening the notebook indexes the externally placed file, and a warm reopen
	// hits the (mtime_ns, size) cache cleanly.
	s := openStore(t, dir)
	nb1, err := s.Load()
	if err != nil || len(nb1.Pages) != 1 || nb1.Pages[0].Title != "Cold Fast Start" {
		t.Fatalf("cold Load = %+v, err = %v", nb1.Pages, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s2 := openStore(t, dir)
	defer s2.Close()
	if s2.cacheRebuilt {
		t.Fatal("warm reopen unexpectedly rebuilt cache")
	}
	nb2, err := s2.Load()
	if err != nil || len(nb2.Pages) != 1 || !nb2.Pages[0].Summary.Equal(nb1.Pages[0].Summary) {
		t.Fatalf("warm Load mismatch: %+v, err = %v", nb2.Pages, err)
	}
}

func TestSaverOnCompactedZeroNodeChurn(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := openStore(t, root)
	defer s.Close()

	snap, err := syntax.CodecFor(FormatIn).Parse([]byte("# Compact\n\nParagraph one.\n\nParagraph two.\n"))
	if err != nil {
		t.Fatal(err)
	}
	ptrsBefore := collectNodePointers(snap.Root())

	saver := s.Autosave()
	defer saver.Close()

	var mu sync.Mutex
	var gotKey PageKey
	var gotSnap *doc.Snapshot
	saver.OnCompacted(func(key PageKey, compacted *doc.Snapshot) {
		mu.Lock()
		gotKey, gotSnap = key, compacted
		mu.Unlock()
	})

	saver.Content(1, Summarize(snap.Root()), snap)
	if err := saver.Flush(); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	k, comp := gotKey, gotSnap
	mu.Unlock()
	if k != 1 || comp == nil {
		t.Fatalf("OnCompacted received (%d, %v), want (1, non-nil)", k, comp)
	}
	if comp.Root() != snap.Root() || comp.Shape() != snap.Shape() {
		t.Fatal("OnCompacted snapshot did not preserve root/shape pointers")
	}
	if !reflect.DeepEqual(ptrsBefore, collectNodePointers(comp.Root())) {
		t.Fatal("OnCompacted snapshot churned *doc.Node pointers")
	}
	if comp.SourceFile() == nil {
		t.Fatal("OnCompacted snapshot missing fresh SourceFile")
	}
}

func TestMarkdownFrontmatterStubAndFallbackSync(t *testing.T) {
	t.Parallel()
	root := t.TempDir()

	createdWant := time.Date(2026, 1, 15, 8, 30, 0, 0, time.UTC)
	updatedWant := time.Date(2026, 2, 20, 14, 45, 0, 0, time.UTC)

	// 1. YAML frontmatter-only .md stub (no body bytes after closing ---).
	yamlStub := filepath.Join(root, "stub_yaml.md")
	if err := os.WriteFile(yamlStub, []byte("---\ntitle: YAML Stub\ncreated: 2026-01-15T08:30:00Z\nupdated: 2026-02-20T14:45:00Z\n---\n\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 2. TOML frontmatter-only .md stub.
	tomlStub := filepath.Join(root, "stub_toml.md")
	if err := os.WriteFile(tomlStub, []byte("+++\ntitle = \"TOML Stub\"\ncreated = \"2026-01-15T08:30:00Z\"\nupdated = \"2026-02-20T14:45:00Z\"\n+++\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 3. .md body without heading: Title, Created, Updated come from frontmatter.
	mdBodyNoHeading := filepath.Join(root, "no_heading.md")
	if err := os.WriteFile(mdBodyNoHeading, []byte("---\ntitle: Frontmatter Fallback\ncreated: 2026-01-15T08:30:00Z\nupdated: 2026-02-20T14:45:00Z\n---\n\nA body paragraph with #harbor.\n\n- [ ] Check mooring\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 4. .md body WITH heading: Heading wins for Title; Created/Updated come from frontmatter.
	mdWithHeading := filepath.Join(root, "with_heading.md")
	if err := os.WriteFile(mdWithHeading, []byte("---\ntitle: Ignored FM Title\ncreated: 2026-01-15T08:30:00Z\nupdated: 2026-02-20T14:45:00Z\n---\n\n# Heading Wins\n\nBody copy.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	s := openStore(t, root)
	defer s.Close()
	nb, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(nb.Pages) != 4 {
		t.Fatalf("loaded %d pages, want 4: %+v", len(nb.Pages), nb.Pages)
	}

	byPath := map[string]Page{}
	for _, p := range nb.Pages {
		byPath[p.Path] = p
	}

	for _, tc := range []struct {
		rel      string
		wantTit  string
		wantStub bool
	}{
		{"stub_yaml.md", "YAML Stub", true},
		{"stub_toml.md", "TOML Stub", true},
		{"no_heading.md", "Frontmatter Fallback", false},
		{"with_heading.md", "Heading Wins", false},
	} {
		p, ok := byPath[tc.rel]
		if !ok {
			t.Fatalf("missing indexed page %s", tc.rel)
		}
		if p.Format != FormatMarkdown {
			t.Fatalf("%s: format = %v, want FormatMarkdown", tc.rel, p.Format)
		}
		if p.Title != tc.wantTit {
			t.Fatalf("%s: title = %q, want %q", tc.rel, p.Title, tc.wantTit)
		}
		if !p.Created.Equal(createdWant) || !p.Updated.Equal(updatedWant) {
			t.Fatalf("%s: times = (%v, %v), want (%v, %v)", tc.rel, p.Created, p.Updated, createdWant, updatedWant)
		}
		var isStub int
		if err := s.db.QueryRow(`SELECT is_stub FROM files WHERE page_key = ?`, p.Key).Scan(&isStub); err != nil {
			t.Fatalf("%s: query is_stub: %v", tc.rel, err)
		}
		if (isStub != 0) != tc.wantStub {
			t.Fatalf("%s: is_stub = %d, want %v", tc.rel, isStub, tc.wantStub)
		}
		snap, err := s.LoadPage(p.Key, profile.SchemaFor(vocab.CapsMarkdown), doc.NewInterner())
		if err != nil {
			t.Fatalf("%s: LoadPage: %v", tc.rel, err)
		}
		if tc.wantStub && snap != nil {
			t.Fatalf("%s: stub LoadPage returned non-nil snapshot", tc.rel)
		}
		if !tc.wantStub && snap == nil {
			t.Fatalf("%s: non-stub LoadPage returned nil snapshot", tc.rel)
		}
	}

	// Verify tasks were extracted on no_heading.md and survive a metadata-only
	// touch through SyncExternal (same hash, newer mtime).
	noHeadPage := byPath["no_heading.md"]
	tasksBefore, err := s.TasksForPage(noHeadPage.Key)
	if err != nil || len(tasksBefore) != 1 || tasksBefore[0].Text != "Check mooring" {
		t.Fatalf("tasks before touch = %+v, err = %v", tasksBefore, err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(mdBodyNoHeading, future, future); err != nil {
		t.Fatal(err)
	}
	// Also add an external .md frontmatter file to verify SyncExternal uses the
	// same single-read/single-hash unified indexDiskBytes path.
	extPath := filepath.Join(root, "external_added.md")
	if err := os.WriteFile(extPath, []byte("---\ntitle: External MD\ncreated: 2026-01-15T08:30:00Z\nupdated: 2026-02-20T14:45:00Z\n---\n\nExternal body.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	extSync, err := s.SyncExternal(nb.NextKey)
	if err != nil {
		t.Fatal(err)
	}
	if len(extSync.Added) != 1 || extSync.Added[0].Summary.Title != "External MD" || !extSync.Added[0].Created.Equal(createdWant) || !extSync.Added[0].Updated.Equal(updatedWant) {
		t.Fatalf("SyncExternal Added = %+v", extSync.Added)
	}
	if len(extSync.Modified) != 0 {
		t.Fatalf("metadata-only touch reported as Modified: %+v", extSync.Modified)
	}
	tasksAfter, err := s.TasksForPage(noHeadPage.Key)
	if err != nil || !reflect.DeepEqual(tasksAfter, tasksBefore) {
		t.Fatalf("metadata-only touch altered cached tasks: got %+v, want %+v", tasksAfter, tasksBefore)
	}
}

func TestOfflineAndOnlineRenameThreeTiers(t *testing.T) {
	root := t.TempDir()

	// Seed 5 files covering Tier 1 (.in /id + .md frontmatter id), Tier 2 (unique sha256),
	// Tier 3 (local OS fileID + in-place edit), and duplicate-hash ambiguity safety.
	inPath := filepath.Join(root, "alpha.in")
	mdIDPath := filepath.Join(root, "beta.md")
	mdHashPath := filepath.Join(root, "gamma.md")
	mdInodePath := filepath.Join(root, "delta.md")
	dupAPath := filepath.Join(root, "dup_a.md")
	dupBPath := filepath.Join(root, "dup_b.md")

	if err := os.WriteFile(inPath, []byte("/meta\n/id = note-alpha\n/title = Alpha\n/\n\nOriginal alpha body.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mdIDPath, []byte("---\nid: note-beta\ntitle: Beta\n---\n\nOriginal beta body.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gammaBytes := []byte("# Gamma\n\n- [ ] Unique content for sha256 tier.\n")
	if err := os.WriteFile(mdHashPath, gammaBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mdInodePath, []byte("# Delta\n\nOriginal delta without frontmatter.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dupBytes := []byte("# Duplicate\n\nIdentical bytes across two sheets.\n")
	if err := os.WriteFile(dupAPath, dupBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dupBPath, dupBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	// Open and pin/order sheets in workspace.toml + record viewed timestamps.
	s1, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	nb1, err := s1.Load()
	if err != nil {
		_ = s1.Close()
		t.Fatal(err)
	}
	keyByRel := map[string]PageKey{}
	for _, p := range nb1.Pages {
		keyByRel[p.Path] = p.Key
	}
	alphaKey := keyByRel["alpha.in"]
	betaKey := keyByRel["beta.md"]
	gammaKey := keyByRel["gamma.md"]
	deltaKey := keyByRel["delta.md"]
	dupAKey := keyByRel["dup_a.md"]
	dupBKey := keyByRel["dup_b.md"]

	viewedAt := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	saver := s1.Autosave()
	for _, k := range []PageKey{alphaKey, betaKey, gammaKey, deltaKey} {
		saver.Viewed(k, viewedAt)
	}
	if err := saver.Close(); err != nil {
		_ = s1.Close()
		t.Fatal(err)
	}
	meta := &WorkspaceMeta{
		Version: workspaceMetaVer,
		Sheets: []SheetMeta{
			{Path: "alpha.in", ID: int64(alphaKey), Position: 10, Pinned: true},
			{Path: "beta.md", ID: int64(betaKey), Position: 20, Pinned: true},
			{Path: "gamma.md", ID: int64(gammaKey), Position: 30, Pinned: true},
			{Path: "delta.md", ID: int64(deltaKey), Position: 40, Pinned: true},
		},
	}
	if err := SaveWorkspaceMeta(root, meta, s1.Echo()); err != nil {
		_ = s1.Close()
		t.Fatal(err)
	}
	if err := s1.Close(); err != nil {
		t.Fatal(err)
	}

	// --- OFFLINE EDITS & RENAMES (Incipit is closed) ---

	// Tier 1 (.in): remove old + write new path with NEW content and NEW inode, keeping /id = note-alpha.
	if err := os.Remove(inPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "alpha_renamed.in"), []byte("/meta\n/id = note-alpha\n/title = Alpha Edited\n/\n\nEdited offline body.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Tier 1 (.md): remove old + write new path with NEW content and NEW inode, keeping id: note-beta.
	if err := os.Remove(mdIDPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "beta_renamed.md"), []byte("---\nid: note-beta\ntitle: Beta Edited\n---\n\nEdited beta body.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Tier 2 (unique sha256): copy to new file (NEW inode) + remove old, identical bytes, no /id.
	if err := os.Remove(mdHashPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "gamma_moved.md"), gammaBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	// Tier 3 (local OS fileID): rename preserving inode + edit in place (O_WRONLY|O_TRUNC), no /id, new bytes.
	deltaNewPath := filepath.Join(root, "delta_inplace.md")
	if err := os.Rename(mdInodePath, deltaNewPath); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(deltaNewPath, os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("# Delta Edited In Place\n\nCompletely different bytes, same OS file ID.\n"); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// Ambiguity check: both dup_a.md and dup_b.md vanish (duplicate sha256), one new file with same bytes appears -> must NOT steal either key.
	if err := os.Remove(dupAPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dupBPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "dup_new.md"), dupBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	// Reopen and verify all three tiers preserved PageKey, Viewed, and workspace.toml pins/positions.
	s2, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if s2.cacheRebuilt {
		t.Fatal("expected incremental reopen without full cache rebuild")
	}
	nb2, err := s2.Load()
	if err != nil {
		t.Fatal(err)
	}
	pageByRel := map[string]Page{}
	for _, p := range nb2.Pages {
		pageByRel[p.Path] = p
	}

	checkPreserved := func(rel string, wantKey PageKey, wantTitle string) {
		t.Helper()
		p, ok := pageByRel[rel]
		if !ok {
			t.Fatalf("missing renamed page %q", rel)
		}
		if p.Key != wantKey {
			t.Fatalf("%s: Key = %d, want preserved %d", rel, p.Key, wantKey)
		}
		if !p.Viewed.Equal(viewedAt) {
			t.Fatalf("%s: Viewed = %v, want preserved %v", rel, p.Viewed, viewedAt)
		}
		if p.Summary.Title != wantTitle {
			t.Fatalf("%s: Title = %q, want %q", rel, p.Summary.Title, wantTitle)
		}
	}
	checkPreserved("alpha_renamed.in", alphaKey, "Alpha Edited")
	checkPreserved("beta_renamed.md", betaKey, "Beta Edited")
	checkPreserved("gamma_moved.md", gammaKey, "Gamma")
	checkPreserved("delta_inplace.md", deltaKey, "Delta Edited In Place")

	// Verify Tier 2 preserved cached tasks without re-parsing.
	gammaTasks, err := s2.TasksForPage(gammaKey)
	if err != nil || len(gammaTasks) != 1 || gammaTasks[0].Text != "Unique content for sha256 tier." {
		t.Fatalf("gamma tasks after Tier 2 rename = %+v, err = %v", gammaTasks, err)
	}

	// Verify ambiguous duplicate-hash file received a fresh key.
	dupNew, ok := pageByRel["dup_new.md"]
	if !ok || dupNew.Key == dupAKey || dupNew.Key == dupBKey {
		t.Fatalf("ambiguous duplicate hash should allocate fresh key, got %+v (old %d, %d)", dupNew, dupAKey, dupBKey)
	}

	// Verify workspace.toml updated all four renamed paths while keeping pins & positions.
	metaAfter, err := LoadWorkspaceMeta(root)
	if err != nil {
		t.Fatal(err)
	}
	sheetByID := map[int64]SheetMeta{}
	for _, sm := range metaAfter.Sheets {
		sheetByID[sm.ID] = sm
	}
	for _, want := range []struct {
		id   PageKey
		path string
		pos  int
	}{
		{alphaKey, "alpha_renamed.in", 10},
		{betaKey, "beta_renamed.md", 20},
		{gammaKey, "gamma_moved.md", 30},
		{deltaKey, "delta_inplace.md", 40},
	} {
		sm, ok := sheetByID[int64(want.id)]
		if !ok || sm.Path != want.path || !sm.Pinned || sm.Position != want.pos {
			t.Fatalf("workspace.toml sheet %d = %+v, want path=%q pinned=true pos=%d", want.id, sm, want.path, want.pos)
		}
	}

	// --- ONLINE EXTERNAL RENAME (SyncExternal) ---
	if err := os.Rename(filepath.Join(root, "gamma_moved.md"), filepath.Join(root, "gamma_online.md")); err != nil {
		t.Fatal(err)
	}
	ext, err := s2.SyncExternal(nb2.NextKey)
	if err != nil {
		t.Fatal(err)
	}
	if len(ext.Deleted) != 0 || len(ext.Added) != 0 {
		t.Fatalf("online rename should not produce Deleted/Added, got deleted=%v added=%+v", ext.Deleted, ext.Added)
	}
	if len(ext.Modified) != 1 || ext.Modified[0].Key != gammaKey || ext.Modified[0].RelPath != "gamma_online.md" {
		t.Fatalf("online rename Modified = %+v, want key=%d rel=gamma_online.md", ext.Modified, gammaKey)
	}
	if rel, _, ok := s2.PagePath(gammaKey); !ok || rel != "gamma_online.md" {
		t.Fatalf("PagePath(%d) = (%q, %v), want gamma_online.md", gammaKey, rel, ok)
	}
}
