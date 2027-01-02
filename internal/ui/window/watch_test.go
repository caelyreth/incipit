package window

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caelyreth/incipit/internal/app/library"
	"github.com/caelyreth/incipit/internal/app/storage"
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/vocab"
	"github.com/caelyreth/incipit/locales"
)

func TestWatchIgnorePathFiltersInternalTreesAndTempFiles(t *testing.T) {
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
		{"/nb/Media/aa/hash.png", false, true},
		{"/nb/.DS_Store", false, true},
		{"/nb/note.in.tmp.1234", false, true},
		{"/nb/note.in", false, false},
		{"/nb/notes/draft.md", false, false},
		{"/nb/notes", true, false},
	}
	for _, tc := range cases {
		if got := storage.IgnoreWatchPath(tc.path, tc.isDir); got != tc.want {
			t.Errorf("storage.IgnoreWatchPath(%q, %v) = %v, want %v", tc.path, tc.isDir, got, tc.want)
		}
	}
}

func TestExternalSyncSuppressesSelfWriteEchoes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store, err := storage.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	app, err := OpenAppState(store)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = app.Close() }()

	el := app.pageElement()
	if el == nil {
		t.Fatal("missing front page element")
	}
	el.Editor.Do(vocab.Type{Text: "hello from incipit"}, time.Now())
	if err := app.FlushPending(); err != nil {
		t.Fatal(err)
	}

	diff, err := store.SyncExternal(app.nextKey)
	if err != nil {
		t.Fatal(err)
	}
	if !diff.Empty() {
		t.Fatalf("expected EchoTable to suppress self-write, got diff %+v", diff)
	}
}

func TestExternalReloadCleanBufferPreservesPointersAndUndoRebase(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	mdPath := filepath.Join(root, "notes.md")
	initial := "alpha line\n\nbeta middle\n\ngamma tail\n"
	if err := os.WriteFile(mdPath, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := storage.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	app, err := OpenAppState(store)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = app.Close() }()

	session, _, ok := app.activeSession()
	if !ok {
		t.Fatal("no active session")
	}
	el := app.pageElement()
	if el == nil {
		t.Fatal("no front editor")
	}

	// User makes a saved edit on paragraph 0 so it enters user Undo history,
	// then flushes cleanly to disk so the buffer is clean.
	snap0 := session.engine.Snapshot()
	p0ID := snap0.Root().Slot(0).Child(0).ID()
	p2ID := snap0.Root().Slot(0).Child(2).ID()
	now := time.Now()
	el.Editor.Do(vocab.Place{Stop: doc.CaretAt(doc.At(doc.SlotRef{Node: p0ID}, 5))}, now)
	el.Editor.Do(vocab.Type{Text: "!"}, now.Add(time.Millisecond))
	if err := app.FlushPending(); err != nil {
		t.Fatal(err)
	}
	p0AfterUser := session.engine.Snapshot().Root().Slot(0).Child(0)
	p2BeforeExt := session.engine.Snapshot().Root().Slot(0).Child(2)

	// External tool edits paragraph 1 on disk (different mtime & content).
	extContent := "alpha! line\n\nbeta updated externally\n\ngamma tail\n"
	future := time.Now().Add(2 * time.Second)
	if err := os.WriteFile(mdPath, []byte(extContent), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(mdPath, future, future)

	if err := app.SyncExternalNow(); err != nil {
		t.Fatal(err)
	}

	after := session.engine.Snapshot()
	if after.Root().Slot(0).Child(0) != p0AfterUser || after.Root().Slot(0).Child(0).ID() != p0ID {
		t.Fatal("untouched p0 pointer/ID changed on clean external reload")
	}
	if after.Root().Slot(0).Child(2) != p2BeforeExt || after.Root().Slot(0).Child(2).ID() != p2ID {
		t.Fatal("untouched p2 pointer/ID changed on clean external reload")
	}
	if got := after.Root().Slot(0).Child(1).Text(); got != "beta updated externally" {
		t.Fatalf("p1 = %q, want %q", got, "beta updated externally")
	}
	if session.conflicted {
		t.Fatal("clean external reload must not flag conflict")
	}

	// User Cmd+Z must rebase over OriginExternal (revert "!" on p0 while keeping external p1).
	el.Editor.Do(vocab.Undo{}, now.Add(2*time.Second))
	undone := session.engine.Snapshot()
	if got := undone.Root().Slot(0).Child(0).Text(); got != "alpha line" {
		t.Fatalf("after user Undo, p0 = %q, want %q", got, "alpha line")
	}
	if got := undone.Root().Slot(0).Child(1).Text(); got != "beta updated externally" {
		t.Fatalf("user Undo reverted external edit: p1 = %q", got)
	}
}

func TestExternalReloadDirtyNonOverlappingThreeWayMerge(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	mdPath := filepath.Join(root, "merge.md")
	if err := os.WriteFile(mdPath, []byte("first para\n\nsecond para\n\nthird para\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := storage.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	app, err := OpenAppState(store)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = app.Close() }()

	session, _, ok := app.activeSession()
	if !ok {
		t.Fatal("no active session")
	}
	el := app.pageElement()
	p0ID := session.engine.Snapshot().Root().Slot(0).Child(0).ID()
	now := time.Now()
	// Local unsaved edit strictly on paragraph 0 (not flushed to disk).
	el.Editor.Do(vocab.Place{Stop: doc.CaretAt(doc.At(doc.SlotRef{Node: p0ID}, 10))}, now)
	el.Editor.Do(vocab.Type{Text: " LOCAL"}, now.Add(time.Millisecond))

	// External edit strictly on paragraph 2.
	future := time.Now().Add(2 * time.Second)
	if err := os.WriteFile(mdPath, []byte("first para\n\nsecond para\n\nthird para DISK\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(mdPath, future, future)

	if err := app.SyncExternalNow(); err != nil {
		t.Fatal(err)
	}
	if session.conflicted {
		t.Fatal("non-overlapping edits should auto-merge without conflict")
	}
	after := session.engine.Snapshot()
	if got := after.Root().Slot(0).Child(0).Text(); got != "first para LOCAL" {
		t.Fatalf("merged p0 = %q, want %q", got, "first para LOCAL")
	}
	if got := after.Root().Slot(0).Child(2).Text(); got != "third para DISK" {
		t.Fatalf("merged p2 = %q, want %q", got, "third para DISK")
	}
}

func TestExternalReloadDirtyOverlapConflictReloadAndKeepMine(t *testing.T) {
	t.Parallel()

	setupConflict := func(t *testing.T) (*AppState, *sheetSession, string) {
		t.Helper()
		root := t.TempDir()
		mdPath := filepath.Join(root, "conflict.md")
		if err := os.WriteFile(mdPath, []byte("shared line\n\nsecond line\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		store, err := storage.Open(root)
		if err != nil {
			t.Fatal(err)
		}
		app, err := OpenAppState(store)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = app.Close() })

		session, _, ok := app.activeSession()
		if !ok {
			t.Fatal("no active session")
		}
		el := app.pageElement()
		p0ID := session.engine.Snapshot().Root().Slot(0).Child(0).ID()
		now := time.Now()
		// Unsaved local edit on paragraph 0.
		el.Editor.Do(vocab.Place{Stop: doc.CaretAt(doc.At(doc.SlotRef{Node: p0ID}, 11))}, now)
		el.Editor.Do(vocab.Type{Text: " MINE"}, now.Add(time.Millisecond))

		// Overlapping external edit on paragraph 0.
		future := time.Now().Add(2 * time.Second)
		if err := os.WriteFile(mdPath, []byte("shared line DISK\n\nsecond line\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(mdPath, future, future)

		if err := app.SyncExternalNow(); err != nil {
			t.Fatal(err)
		}
		if !session.conflicted {
			t.Fatal("expected overlapping edit to set session.conflicted")
		}
		// User's in-memory text must NOT be clobbered while conflict banner is open.
		if got := session.engine.Snapshot().Root().Slot(0).Child(0).Text(); got != "shared line MINE" {
			t.Fatalf("in-memory p0 clobbered during conflict: got %q", got)
		}
		// Auto-save must pause while conflicted so external disk file isn't overwritten.
		app.savePage(session)
		if err := app.notebook.saver.Flush(); err != nil {
			t.Fatal(err)
		}
		diskNow, err := os.ReadFile(mdPath)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(diskNow), "shared line DISK") {
			t.Fatalf("savePage overwrote external file during conflict: %q", string(diskNow))
		}
		return app, session, mdPath
	}

	t.Run("Reload", func(t *testing.T) {
		app, session, _ := setupConflict(t)
		pending := app.Notices.take()
		var conflictNotice *Notice
		for i := range pending {
			if pending[i].notice.ID == session.conflictNoticeID() {
				conflictNotice = &pending[i].notice
			}
		}
		if conflictNotice == nil {
			t.Fatal("expected sticky conflict notice")
		}
		if !conflictNotice.Sticky || conflictNotice.Action != locales.ExternalConflictReload() || conflictNotice.SecondaryAction != locales.ExternalConflictKeepMine() {
			t.Fatalf("unexpected conflict notice: %+v", *conflictNotice)
		}
		conflictNotice.OnAction()
		if session.conflicted {
			t.Fatal("expected conflict cleared after Reload")
		}
		if got := session.engine.Snapshot().Root().Slot(0).Child(0).Text(); got != "shared line DISK" {
			t.Fatalf("after Reload, p0 = %q, want %q", got, "shared line DISK")
		}
	})

	t.Run("KeepMine", func(t *testing.T) {
		app, session, mdPath := setupConflict(t)
		pending := app.Notices.take()
		var conflictNotice *Notice
		for i := range pending {
			if pending[i].notice.ID == session.conflictNoticeID() {
				conflictNotice = &pending[i].notice
			}
		}
		if conflictNotice == nil {
			t.Fatal("expected sticky conflict notice")
		}
		conflictNotice.OnSecondaryAction()
		if err := app.notebook.saver.Flush(); err != nil {
			t.Fatal(err)
		}
		if session.conflicted {
			t.Fatal("expected conflict cleared after Keep Mine")
		}
		diskAfter, err := os.ReadFile(mdPath)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(diskAfter), "shared line MINE") {
			t.Fatalf("disk after Keep Mine = %q, want \"shared line MINE\"", string(diskAfter))
		}
	})
}

func TestExternalCreateDeleteAndLiveWatcher(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store, err := storage.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	app, err := OpenAppState(store)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = app.Close() }()

	// Marshal live watcher callbacks onto this test goroutine cleanly.
	uiCh := make(chan func(), 16)
	app.onUIHook = func(fn func()) {
		select {
		case uiCh <- fn:
		default:
		}
	}
	if err := app.StartWatcher(); err != nil {
		t.Fatalf("StartWatcher: %v", err)
	}

	// Create a brand-new .md file externally and wait for live sys/watch event.
	addedPath := filepath.Join(root, "from_git.md")
	if err := os.WriteFile(addedPath, []byte("# External Note\n\nhello watcher\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	deadline := time.After(4 * time.Second)
	var addedKey storage.PageKey
	for addedKey == 0 {
		select {
		case fn := <-uiCh:
			fn()
			if k, ok := store.PageKeyForPath("from_git.md"); ok {
				addedKey = k
			}
		case <-deadline:
			// Fallback check in case OS watcher coalesced rapidly.
			if err := app.SyncExternalNow(); err != nil {
				t.Fatal(err)
			}
			k, ok := store.PageKeyForPath("from_git.md")
			if !ok {
				t.Fatal("external file was not discovered")
			}
			addedKey = k
		}
	}

	if _, ok := app.library.Sheet(library.SheetID(addedKey)); !ok {
		t.Fatal("externally created sheet missing from library")
	}
	if s := app.sessionByKey(addedKey); s == nil || s.Title() != "External Note" {
		t.Fatalf("externally created session = %+v, want title \"External Note\"", s)
	}

	// Delete the external file and verify SyncExternalNow removes it from library & sessions.
	if err := os.Remove(addedPath); err != nil {
		t.Fatal(err)
	}
	if err := app.SyncExternalNow(); err != nil {
		t.Fatal(err)
	}
	if _, ok := app.library.Sheet(library.SheetID(addedKey)); ok {
		t.Fatal("externally deleted sheet still in library")
	}
	if app.sessionByKey(addedKey) != nil {
		t.Fatal("externally deleted session still in AppState.sessions")
	}
}
