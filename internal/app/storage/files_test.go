package storage

import (
	"bytes"
	"crypto/sha256"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/caelyreth/incipit/internal/editor/doc"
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
			{ID: 10, Name: "Open \"Tasks\" #1", Query: "tag:#work status:open", Icon: "check", Color: 3, Position: 0, Pinned: true, Listed: true},
			{ID: 11, Parent: 10, Name: "Nested", Query: "has:task", Position: 1},
		},
		Folders: []FolderMeta{
			{Path: "Essays", ID: 2, Icon: "book", Color: 5, Position: 0, Pinned: true, Listed: false},
			{Path: "Essays/Drafts", ID: 3, Position: 1, Listed: true},
		},
		Sheets: []SheetMeta{
			{Path: "Essays/Drafts/note.md", ID: 42, Position: 0, Pinned: true},
			{Path: "Essays/tides.in", ID: 41, Position: 1},
		},
		Trash: []TrashMeta{
			{TrashPath: ".trash/old.in", OriginalPath: "Essays/old.in", ID: 99, TrashedMS: 1700000000000, Position: 2},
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
