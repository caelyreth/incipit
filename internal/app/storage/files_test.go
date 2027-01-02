package storage

import (
	"bytes"
	"crypto/sha256"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/syntax"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

func collectNodePointers(root *doc.Node) map[doc.ID]*doc.Node {
	out := map[doc.ID]*doc.Node{}
	var walk func(*doc.Node)
	walk = func(n *doc.Node) {
		out[n.ID()] = n
		for _, sl := range n.Slots() {
			if sl.IsInline() {
				sl.Content().Each(func(_ int, it doc.Item) bool {
					if it.Node != nil {
						walk(it.Node)
					}
					return true
				})
			} else {
				for _, c := range sl.Children() {
					walk(c)
				}
			}
		}
	}
	walk(root)
	return out
}

func TestDetectFormat(t *testing.T) {
	t.Parallel()
	cases := []struct {
		path string
		want syntax.FormatID
		ok   bool
	}{
		{"note.in", FormatIn, true},
		{"NOTE.IN", FormatIn, true},
		{"readme.md", FormatMarkdown, true},
		{"doc.markdown", FormatMarkdown, true},
		{"plain.txt", 0, false},
	}
	for _, tc := range cases {
		got, ok := DetectFormat(tc.path)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("DetectFormat(%q) = (%v, %v), want (%v, %v)", tc.path, got, ok, tc.want, tc.ok)
		}
	}
}

func TestSaveAndLoadInFileZeroNodeChurn(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "Essays", "tides.in")

	src := []byte("/meta\ntitle: Tides\n/\n\n# Tides\n\nSome **strong** and *em* text #ocean\n\n- [ ] low tide\n- [x] high tide\n")
	snap, err := syntax.CodecFor(FormatIn).Parse(src)
	if err != nil {
		t.Fatal(err)
	}
	ptrsBefore := collectNodePointers(snap.Root())
	echo := NewEchoTable()

	saved, err := SaveFile(path, FormatIn, snap, echo)
	if err != nil {
		t.Fatal(err)
	}
	if !echo.IsSelfWrite(path, saved.Hash) {
		t.Fatal("EchoTable did not record self-write")
	}
	if saved.Compacted == nil {
		t.Fatal("Compacted snapshot is nil")
	}
	if saved.Compacted.Root() != snap.Root() || saved.Compacted.Shape() != snap.Shape() {
		t.Fatal("Compacted snapshot churned root/shape pointer")
	}
	ptrsAfter := collectNodePointers(saved.Compacted.Root())
	if !reflect.DeepEqual(ptrsBefore, ptrsAfter) {
		t.Fatal("Compacted snapshot did not preserve exact *doc.Node pointers")
	}
	if saved.Compacted.SourceFile() == nil || saved.Compacted.SourceFile().Hash != saved.Hash {
		t.Fatal("Compacted snapshot SourceFile hash mismatch")
	}
	// Re-emitting Compacted must be a 0-byte diff against saved bytes.
	reemitted, err := syntax.CodecFor(FormatIn).EmitBytes(saved.Compacted)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(reemitted, saved.Bytes) {
		t.Fatalf("re-emit after compaction diverged:\ngot:\n%s\nwant:\n%s", reemitted, saved.Bytes)
	}

	// Reload from disk and verify content + hash match.
	loaded, err := LoadFile(path, vocab.CapsIn)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Format != FormatIn || loaded.Hash != saved.Hash {
		t.Fatalf("loaded format=%v hash match=%v", loaded.Format, loaded.Hash == saved.Hash)
	}
	if !Summarize(loaded.Snapshot.Root()).Equal(Summarize(snap.Root())) {
		t.Fatalf("loaded summary %+v != saved %+v", Summarize(loaded.Snapshot.Root()), Summarize(snap.Root()))
	}
}

func TestUntouchedMarkdownRoundTripZeroByteDiff(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "quirky.md")

	// Preserve author's exact Markdown style: setext heading, underscores, + list, reference link.
	original := []byte("Quirky Title\n============\n\nSome _em_ and __strong__ with [a ref][1].\n\n+ first item\n+ second item\n\n[1]: https://example.com \"Example\"\n")
	if err := os.WriteFile(path, original, 0o644); err != nil {
		t.Fatal(err)
	}

	loaded, err := LoadFile(path, vocab.CapsMarkdown)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Format != FormatMarkdown {
		t.Fatalf("format = %v, want FormatMarkdown", loaded.Format)
	}
	ptrsBefore := collectNodePointers(loaded.Snapshot.Root())

	echo := NewEchoTable()
	saved, err := SaveFile(path, FormatMarkdown, loaded.Snapshot, echo)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(saved.Bytes, original) {
		t.Fatalf("untouched markdown save altered bytes:\ngot:\n%q\nwant:\n%q", saved.Bytes, original)
	}
	onDisk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(onDisk, original) {
		t.Fatalf("on-disk markdown differs from original")
	}
	if !reflect.DeepEqual(ptrsBefore, collectNodePointers(saved.Compacted.Root())) {
		t.Fatal("Compacted markdown snapshot churned *doc.Node pointers")
	}
	if !echo.Consume(path, sha256.Sum256(original)) {
		t.Fatal("EchoTable did not match saved markdown hash")
	}
	if echo.IsSelfWrite(path, sha256.Sum256(original)) {
		t.Fatal("EchoTable entry survived Consume")
	}
}

func TestEchoTableTTLBoundsSymlinkAndConcurrency(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	realDir := filepath.Join(dir, "real")
	linkDir := filepath.Join(dir, "link")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}

	now := time.Unix(1000, 0)
	echo := &EchoTable{
		ttl:     5 * time.Second,
		maxSize: 4,
		now:     func() time.Time { return now },
	}
	h := sha256.Sum256([]byte("hello"))
	echo.Record(filepath.Join(realDir, "a.in"), h)
	if !echo.IsSelfWrite(filepath.Join(linkDir, "a.in"), h) {
		t.Fatal("symlink path did not match recorded real path")
	}

	// Expiry past TTL.
	now = now.Add(6 * time.Second)
	if echo.IsSelfWrite(filepath.Join(realDir, "a.in"), h) {
		t.Fatal("expired entry reported as self-write")
	}

	// Capacity bound evicts oldest entries.
	for i := range 8 {
		now = now.Add(time.Millisecond)
		hi := sha256.Sum256([]byte{byte(i)})
		echo.Record(filepath.Join(realDir, "f.in"), hi)
	}
	if echo.IsSelfWrite(filepath.Join(realDir, "f.in"), sha256.Sum256([]byte{0})) {
		t.Fatal("oldest entry was not evicted past maxSize")
	}
	if !echo.IsSelfWrite(filepath.Join(realDir, "f.in"), sha256.Sum256([]byte{7})) {
		t.Fatal("newest entry missing")
	}

	// Concurrent safety under -race.
	live := NewEchoTable()
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			p := filepath.Join(realDir, "concurrent.in")
			for i := range 50 {
				hi := sha256.Sum256([]byte{byte(id), byte(i)})
				live.Record(p, hi)
				_ = live.IsSelfWrite(p, hi)
				if i%3 == 0 {
					_ = live.Consume(p, hi)
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestWorkspaceMetaTOMLRoundTrip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	// Missing file returns clean default.
	empty, err := LoadWorkspaceMeta(dir)
	if err != nil {
		t.Fatal(err)
	}
	if empty.Version != workspaceMetaVer || len(empty.Folders) != 0 || len(empty.SmartFolders) != 0 || len(empty.Sheets) != 0 {
		t.Fatalf("unexpected default meta: %+v", empty)
	}

	want := &WorkspaceMeta{
		Version: 1,
		SmartFolders: []SmartFolderMeta{
			{ID: 10, Name: "Open \"Tasks\" #1", Query: "tag:#work status:open", displayMeta: displayMeta{Icon: "check", Color: 3, Position: 0, Pinned: true, Listed: true}},
			{ID: 11, Parent: 10, Name: "Nested", Query: "has:task", displayMeta: displayMeta{Position: 1}},
		},
		Folders: []FolderMeta{
			{Path: "Essays", ID: 2, displayMeta: displayMeta{Icon: "book", Color: 5, Position: 0, Pinned: true, Listed: false}},
			{Path: "Essays/Drafts", ID: 3, displayMeta: displayMeta{Position: 1, Listed: true}},
		},
		Sheets: []SheetMeta{
			{Path: "Essays/Drafts/note.md", ID: 42, Position: 0, Pinned: true},
			{Path: "Essays/tides.in", ID: 41, Position: 1},
		},
		Trash: []TrashMeta{
			{TrashPath: ".trash/old.in", OriginalPath: "Essays/old.in", ID: 99, TrashedMS: 1700000000000, displayMeta: displayMeta{Position: 2}},
		},
	}

	echo := NewEchoTable()
	if err := SaveWorkspaceMeta(dir, want, echo); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(WorkspaceMetaPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if !echo.IsSelfWrite(WorkspaceMetaPath(dir), sha256.Sum256(raw)) {
		t.Fatal("SaveWorkspaceMeta did not record write in EchoTable")
	}

	got, err := LoadWorkspaceMeta(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round-trip mismatch:\ngot:  %+v\nwant: %+v\nraw:\n%s", got, want, raw)
	}
}

func TestLoadFileSingleOpenSizesAndHashes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	cases := []struct {
		name string
		data []byte
		caps vocab.CapabilitySet
		want syntax.FormatID
	}{
		{"empty.in", nil, vocab.CapsIn, FormatIn},
		{"small.in", []byte("= Small\n\nBody.\n"), vocab.CapsIn, FormatIn},
		{"large.md", []byte("# Large\n\n" + strings.Repeat("Waves across the harbor stones.\n\n", 200)), vocab.CapsMarkdown, FormatMarkdown},
	}
	for _, tc := range cases {
		p := filepath.Join(dir, tc.name)
		if err := os.WriteFile(p, tc.data, 0o644); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		loaded, err := LoadFile(p, tc.caps)
		if err != nil {
			t.Fatalf("%s: LoadFile error: %v", tc.name, err)
		}
		if loaded.Format != tc.want {
			t.Fatalf("%s: format = %v, want %v", tc.name, loaded.Format, tc.want)
		}
		if wantHash := sha256.Sum256(tc.data); loaded.Hash != wantHash {
			t.Fatalf("%s: hash mismatch", tc.name)
		}
		if loaded.Size != info.Size() || loaded.MtimeNS != info.ModTime().UnixNano() {
			t.Fatalf("%s: stat mismatch got (%d, %d) want (%d, %d)", tc.name, loaded.Size, loaded.MtimeNS, info.Size(), info.ModTime().UnixNano())
		}
	}
}

func TestScanMetaOnlyUnifiedInAndMarkdown(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	bigBody := strings.Repeat("The tide rises and falls across the harbor stones.\n\n", 1200)

	// 1. Markdown YAML frontmatter within 512 B + 64 KiB body.
	yamlShort := filepath.Join(dir, "yaml_short.md")
	yamlShortContent := "---\ntitle: YAML Short\ncreated: 2026-01-02T03:04:05Z\nupdated: 2026-02-03T04:05:06Z\ntags: [harbor, tide]\n---\n\n" + bigBody
	if err := os.WriteFile(yamlShort, []byte(yamlShortContent), 0o644); err != nil {
		t.Fatal(err)
	}
	hdr, ok, err := ScanMetaOnly(yamlShort)
	if err != nil || !ok {
		t.Fatalf("yamlShort ScanMetaOnly = (%+v, %v, %v)", hdr, ok, err)
	}
	if hdr.Title != "YAML Short" || hdr.Created != "2026-01-02T03:04:05Z" || hdr.Updated != "2026-02-03T04:05:06Z" || len(hdr.Tags) != 2 {
		t.Fatalf("yamlShort hdr = %+v", hdr)
	}

	// 2. Markdown TOML frontmatter within 512 B + 64 KiB body.
	tomlShort := filepath.Join(dir, "toml_short.md")
	tomlShortContent := "+++\ntitle = \"TOML Short\"\ncreated = \"2026-03-01T00:00:00Z\"\nupdated = \"2026-03-05T12:00:00Z\"\ntags = [\"north\", \"south\"]\n+++\n\n" + bigBody
	if err := os.WriteFile(tomlShort, []byte(tomlShortContent), 0o644); err != nil {
		t.Fatal(err)
	}
	hdr, ok, err = ScanMetaOnly(tomlShort)
	if err != nil || !ok {
		t.Fatalf("tomlShort ScanMetaOnly = (%+v, %v, %v)", hdr, ok, err)
	}
	if hdr.Title != "TOML Short" || hdr.Created != "2026-03-01T00:00:00Z" || hdr.Updated != "2026-03-05T12:00:00Z" || len(hdr.Tags) != 2 {
		t.Fatalf("tomlShort hdr = %+v", hdr)
	}

	// 3. Markdown YAML frontmatter exceeding 512 B (triggers 4 KiB expansion), with UTF-8 BOM & CRLF.
	yamlLong := filepath.Join(dir, "yaml_long.markdown")
	var yl bytes.Buffer
	yl.WriteString("\xEF\xBB\xBF---\r\n")
	for i := range 16 {
		yl.WriteString("note_pad_" + string(rune('a'+i)) + ": " + strings.Repeat("x", 36) + "\r\n")
	}
	yl.WriteString("title: Expanded YAML\r\ncreated: 2026-04-01T00:00:00Z\r\n---\r\n\r\n")
	yl.WriteString(bigBody)
	if err := os.WriteFile(yamlLong, yl.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	hdr, ok, err = ScanMetaOnly(yamlLong)
	if err != nil || !ok {
		t.Fatalf("yamlLong ScanMetaOnly = (%+v, %v, %v)", hdr, ok, err)
	}
	if hdr.Title != "Expanded YAML" || hdr.Created != "2026-04-01T00:00:00Z" {
		t.Fatalf("yamlLong hdr = %+v", hdr)
	}

	// 4. Markdown TOML frontmatter exceeding 512 B (triggers 4 KiB expansion).
	tomlLong := filepath.Join(dir, "toml_long.md")
	var tl bytes.Buffer
	tl.WriteString("+++\n")
	for i := range 16 {
		tl.WriteString("pad_" + string(rune('a'+i)) + " = \"" + strings.Repeat("y", 36) + "\"\n")
	}
	tl.WriteString("title = \"Expanded TOML\"\nupdated = \"2026-05-01T00:00:00Z\"\n+++\n\n")
	tl.WriteString(bigBody)
	if err := os.WriteFile(tomlLong, tl.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	hdr, ok, err = ScanMetaOnly(tomlLong)
	if err != nil || !ok {
		t.Fatalf("tomlLong ScanMetaOnly = (%+v, %v, %v)", hdr, ok, err)
	}
	if hdr.Title != "Expanded TOML" || hdr.Updated != "2026-05-01T00:00:00Z" {
		t.Fatalf("tomlLong hdr = %+v", hdr)
	}

	// 5. .in /meta exceeding 512 B with CRLF (must expand to 4 KiB instead of truncating at 512 B).
	inLong := filepath.Join(dir, "in_long.in")
	var il bytes.Buffer
	il.WriteString("/meta\r\n")
	for i := range 16 {
		il.WriteString("/pad_" + string(rune('a'+i)) + " = " + strings.Repeat("z", 36) + "\r\n")
	}
	il.WriteString("/title = Expanded In\r\n/created = 2026-06-01T00:00:00Z\r\n/\r\n\r\n")
	il.WriteString(bigBody)
	if err := os.WriteFile(inLong, il.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	hdr, ok, err = ScanMetaOnly(inLong)
	if err != nil || !ok {
		t.Fatalf("inLong ScanMetaOnly = (%+v, %v, %v)", hdr, ok, err)
	}
	if hdr.Title != "Expanded In" || hdr.Created != "2026-06-01T00:00:00Z" {
		t.Fatalf("inLong hdr = %+v", hdr)
	}

	// 6. Plain Markdown without frontmatter and unrecognized extension return (nil, false, nil).
	noMeta := filepath.Join(dir, "plain.md")
	if err := os.WriteFile(noMeta, []byte("# Just a Heading\n\nBody.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if hdr, ok, err := ScanMetaOnly(noMeta); err != nil || ok || hdr != nil {
		t.Fatalf("noMeta ScanMetaOnly = (%+v, %v, %v), want (nil, false, nil)", hdr, ok, err)
	}
	txtFile := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(txtFile, []byte("---\ntitle: Ignored\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if hdr, ok, err := ScanMetaOnly(txtFile); err != nil || ok || hdr != nil {
		t.Fatalf("txtFile ScanMetaOnly = (%+v, %v, %v), want (nil, false, nil)", hdr, ok, err)
	}
}

func TestSaveFileUntouchedSkipAndFormatGuard(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	// Untouched .in snapshot skips re-parsing/compaction and returns the exact same *doc.Snapshot.
	inSrc := []byte("= Title\n\nParagraph text.\n")
	inSnap, err := syntax.CodecFor(FormatIn).Parse(inSrc)
	if err != nil {
		t.Fatal(err)
	}
	echo := NewEchoTable()
	inPath := filepath.Join(dir, "untouched.in")
	savedIn, err := SaveFile(inPath, FormatIn, inSnap, echo)
	if err != nil {
		t.Fatal(err)
	}
	if savedIn.Compacted != inSnap {
		t.Fatal("expected SaveFile on untouched .in snapshot to skip compaction and return input snapshot")
	}
	// Mutating SavedFile.Bytes must not corrupt inSnap.SourceFile().Bytes.
	savedIn.Bytes[0] = 'X'
	if inSnap.SourceFile().Bytes[0] != '=' {
		t.Fatal("mutating SavedFile.Bytes corrupted snapshot SourceFile.Bytes")
	}

	// Untouched .md snapshot saved as FormatMarkdown skips compaction too.
	mdSrc := []byte("# Heading\n\nSome _em_ text.\n")
	mdSnap, err := syntax.CodecFor(FormatMarkdown).Parse(mdSrc)
	if err != nil {
		t.Fatal(err)
	}
	mdPath := filepath.Join(dir, "untouched.md")
	savedMD, err := SaveFile(mdPath, FormatMarkdown, mdSnap, echo)
	if err != nil {
		t.Fatal(err)
	}
	if savedMD.Compacted != mdSnap {
		t.Fatal("expected SaveFile on untouched .md snapshot to skip compaction and return input snapshot")
	}

	// Format guard: saving an untouched .md snapshot as FormatIn must NOT reuse raw .md bytes.
	crossPath := filepath.Join(dir, "cross.in")
	savedCross, err := SaveFile(crossPath, FormatIn, mdSnap, echo)
	if err != nil {
		t.Fatal(err)
	}
	if savedCross.Compacted == mdSnap {
		t.Fatal("cross-format save must not reuse source snapshot without re-compacting")
	}
	if !bytes.HasPrefix(savedCross.Bytes, []byte("= Heading")) {
		t.Fatalf("cross-format .md -> .in leaked raw markdown bytes: %q", savedCross.Bytes)
	}
}

func TestAutosaveSingleEmitCompactionAndUntouchedSkip(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := openStore(t, root)
	defer s.Close()

	// Test both .in and .md modified -> compacted -> untouched-skip lifecycle.
	cases := []struct {
		name   string
		key    PageKey
		format syntax.FormatID
		src    []byte
		edit   string
	}{
		{"in", 1, FormatIn, []byte("= First\n\nOriginal paragraph.\n"), "Edited .in paragraph."},
		{"md", 2, FormatMarkdown, []byte("# Second\n\nOriginal _markdown_ paragraph.\n"), "Edited .md paragraph."},
	}

	saver := s.Autosave()
	defer saver.Close()

	var mu sync.Mutex
	gotCompacted := map[PageKey]*doc.Snapshot{}
	saver.OnCompacted(func(key PageKey, compacted *doc.Snapshot) {
		mu.Lock()
		gotCompacted[key] = compacted
		mu.Unlock()
	})

	for _, tc := range cases {
		base, err := syntax.CodecFor(tc.format).Parse(tc.src)
		if err != nil {
			t.Fatalf("%s: parse: %v", tc.name, err)
		}
		// Mutate the second block (paragraph) so UntouchedSource() becomes false.
		para := base.Root().Slot(0).Child(1)
		tx := base.Begin(doc.Origin{Class: doc.OriginTyping})
		if err := tx.Apply(doc.EditText{
			At:    doc.SlotRef{Node: para.ID()},
			To:    para.Slot(0).Len(),
			Items: []doc.Item{doc.TextItem(tc.edit, nil)},
		}); err != nil {
			t.Fatalf("%s: edit: %v", tc.name, err)
		}
		edited, _ := tx.Commit()
		if _, ok := edited.UntouchedSource(); ok {
			t.Fatalf("%s: edited snapshot unexpectedly reports UntouchedSource", tc.name)
		}
		ptrsBefore := collectNodePointers(edited.Root())

		saver.ContentWithFormat(tc.key, tc.format, Summarize(edited.Root()), edited)
		if err := saver.Flush(); err != nil {
			t.Fatalf("%s: flush edited: %v", tc.name, err)
		}

		mu.Lock()
		comp := gotCompacted[tc.key]
		mu.Unlock()
		if comp == nil || comp == edited {
			t.Fatalf("%s: expected fresh compacted snapshot, got %v", tc.name, comp)
		}
		if comp.Root() != edited.Root() || comp.Shape() != edited.Shape() {
			t.Fatalf("%s: compacted snapshot churned Root/Shape", tc.name)
		}
		if !reflect.DeepEqual(ptrsBefore, collectNodePointers(comp.Root())) {
			t.Fatalf("%s: compacted snapshot churned *doc.Node pointers", tc.name)
		}
		sf, ok := comp.UntouchedSource()
		if !ok || sf == nil || sf.Format != uint8(tc.format) {
			t.Fatalf("%s: compacted snapshot missing untouched SourceFile for format %v", tc.name, tc.format)
		}

		// Verify disk bytes, SHA-256, and cleared wal_drafts.
		rel, _, found := s.PagePath(tc.key)
		if !found {
			t.Fatalf("%s: PagePath not found", tc.name)
		}
		onDisk, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("%s: read disk: %v", tc.name, err)
		}
		if !bytes.Equal(onDisk, sf.Bytes) || sf.Hash != sha256.Sum256(onDisk) {
			t.Fatalf("%s: compacted SourceFile bytes/hash mismatch disk", tc.name)
		}
		var walCount int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM wal_drafts WHERE page_key = ?`, tc.key).Scan(&walCount); err != nil || walCount != 0 {
			t.Fatalf("%s: wal_drafts count = %d, err = %v, want 0", tc.name, walCount, err)
		}

		// Second save with the already-compacted untouched snapshot must skip
		// compaction and return the exact same *doc.Snapshot pointer.
		mu.Lock()
		delete(gotCompacted, tc.key)
		mu.Unlock()
		saver.ContentWithFormat(tc.key, tc.format, Summarize(comp.Root()), comp)
		if err := saver.Flush(); err != nil {
			t.Fatalf("%s: flush untouched: %v", tc.name, err)
		}
		mu.Lock()
		comp2 := gotCompacted[tc.key]
		mu.Unlock()
		if comp2 != comp {
			t.Fatalf("%s: untouched autosave did not skip compaction (returned new snapshot)", tc.name)
		}

		// Reloading from disk must preserve edited content.
		schema := profile.SchemaFor(tc.format.Capabilities())
		reloaded, err := s.LoadPage(tc.key, schema, doc.NewInterner())
		if err != nil || reloaded == nil {
			t.Fatalf("%s: LoadPage: %v, %v", tc.name, reloaded, err)
		}
		if got := reloaded.Root().Slot(0).Child(1).Text(); got != tc.edit {
			t.Fatalf("%s: reloaded text = %q, want %q", tc.name, got, tc.edit)
		}
	}
}

func TestIgnoreWatchPath(t *testing.T) {
	t.Parallel()
	cases := []struct {
		path  string
		isDir bool
		want  bool
	}{
		{"/nb/.nosync/cache.sqlite-wal", false, true},
		{"/nb/.nosync", true, true},
		{"/nb/.git/objects/ab/cd", false, true},
		{"/nb/.incipit/workspace.toml", false, true},
		{"/nb/Backups/2027.tar.gz", false, true},
		{"/nb/Recovery/2027/workspace.toml", false, true},
		{"/nb/Media/aa/hash.png", false, true},
		{"/nb/Search Index/segment", false, true},
		{"/nb/search/store", false, true},
		{"/nb/.DS_Store", false, true},
		{"/nb/.hidden.in", false, true},
		{"/nb/note.in.tmp.1234", false, true},
		{"/nb/note.in.tmp", false, true},
		{"/nb/note.in.partial", false, true},
		{"/nb/.trash/old.in", false, false},
		{"/nb/.trash", true, false},
		{"/nb/note.in", false, false},
		{"/nb/notes/draft.md", false, false},
		{"/nb/notes", true, false},
		{"/Users/dev/.gemini/tmp/nb/note.in", false, false},
	}
	for _, tc := range cases {
		if got := IgnoreWatchPath(tc.path, tc.isDir); got != tc.want {
			t.Errorf("IgnoreWatchPath(%q, %v) = %v, want %v", tc.path, tc.isDir, got, tc.want)
		}
	}
}

func TestOpenSkipsSyncWhenNoExpiredMediaAndSyncExternalPopulatesSnapshot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "alpha.in"), []byte("= Alpha\n\nBody.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// No expired media => Open must not have triggered an extra syncIndex.
	var cachedCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM files`).Scan(&cachedCount); err != nil {
		t.Fatal(err)
	}
	if cachedCount != 0 {
		t.Fatalf("Open synced %d files eagerly with no expired media, want 0", cachedCount)
	}

	nb, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(nb.Pages) != 1 {
		t.Fatalf("Load pages = %d, want 1", len(nb.Pages))
	}

	// Add an external full file + a meta-only stub, and verify Snapshot population.
	if err := os.WriteFile(filepath.Join(root, "beta.md"), []byte("# Beta\n\nHello external.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "stub.in"), []byte("/meta\n/title = StubOnly\n/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ext, err := s.SyncExternal(nb.NextKey)
	if err != nil {
		t.Fatal(err)
	}
	if len(ext.Added) != 2 {
		t.Fatalf("SyncExternal Added = %d, want 2", len(ext.Added))
	}
	for _, ch := range ext.Added {
		switch ch.RelPath {
		case "beta.md":
			if ch.Snapshot == nil {
				t.Fatal("SyncExternal did not populate Snapshot for non-stub beta.md")
			}
		case "stub.in":
			if ch.Snapshot != nil {
				t.Fatal("SyncExternal populated Snapshot for meta-only stub.in")
			}
		default:
			t.Fatalf("unexpected added path %q", ch.RelPath)
		}
	}

	// Pure rename (unchanged bytes) => Modified with nil Snapshot (moveOnly).
	if err := os.Rename(filepath.Join(root, "beta.md"), filepath.Join(root, "beta-renamed.md")); err != nil {
		t.Fatal(err)
	}
	ext2, err := s.SyncExternal(ext.NextKey)
	if err != nil {
		t.Fatal(err)
	}
	if len(ext2.Modified) != 1 || ext2.Modified[0].RelPath != "beta-renamed.md" || ext2.Modified[0].Snapshot != nil {
		t.Fatalf("rename SyncExternal = %+v, want 1 moveOnly Modified with nil Snapshot", ext2.Modified)
	}

	// External content edit => Modified with non-nil Snapshot.
	if err := os.WriteFile(filepath.Join(root, "beta-renamed.md"), []byte("# Beta\n\nUpdated body.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ext3, err := s.SyncExternal(ext2.NextKey)
	if err != nil {
		t.Fatal(err)
	}
	if len(ext3.Modified) != 1 || ext3.Modified[0].Snapshot == nil {
		t.Fatalf("edit SyncExternal = %+v, want 1 Modified with non-nil Snapshot", ext3.Modified)
	}
}
