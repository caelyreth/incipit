package window

import (
	"context"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"ekesti.dev/etch/sys/watch"
	"github.com/caelyreth/incipit/internal/app/library"
	"github.com/caelyreth/incipit/internal/app/storage"
	"github.com/caelyreth/incipit/internal/app/workspace"
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/vocab"
	"github.com/caelyreth/incipit/locales"
)

const watchDebounce = 150 * time.Millisecond

// notebookWatcher observes the notebook directory with ekesti.dev/etch/sys/watch,
// debouncing bursts of native OS filesystem notifications and marshaling
// external reloads onto the UI thread.
type notebookWatcher struct {
	root   string
	cancel context.CancelFunc
	w      *watch.Watcher
	done   chan struct{}
	once   sync.Once
}

// watchIgnorePath filters out internal caches, git metadata, backups, media,
// and atomic staging temporary files so only user-facing notebook changes
// trigger rescans.
func watchIgnorePath(path string, isDir bool) bool {
	cleaned := filepath.Clean(path)
	for _, seg := range strings.Split(filepath.ToSlash(cleaned), "/") {
		switch seg {
		case ".nosync", ".git", ".incipit", "Backups", "Recovery", "Media":
			return true
		}
	}
	if isDir {
		return false
	}
	base := filepath.Base(cleaned)
	if base == ".DS_Store" || strings.HasPrefix(base, ".") || strings.Contains(base, ".tmp.") || strings.HasSuffix(base, ".tmp") {
		return true
	}
	return false
}

// StartWatcher opens a live recursive filesystem watcher on the open notebook
// directory. It is safe to call when no disk notebook is open (no-op) or if
// already running.
func (a *AppState) StartWatcher() error {
	if a == nil || a.notebook == nil || a.notebook.store == nil || a.notebook.closed {
		return nil
	}
	if a.watcher != nil {
		return nil
	}
	root := a.notebook.store.Root()
	if root == "" {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	w, err := watch.Open(ctx, []string{root},
		watch.WithLatency(watchDebounce),
		watch.WithIgnore(watchIgnorePath),
	)
	if err != nil {
		cancel()
		return err
	}
	nw := &notebookWatcher{
		root:   root,
		cancel: cancel,
		w:      w,
		done:   make(chan struct{}),
	}
	a.watcher = nw
	go a.runWatchLoop(ctx, nw)
	return nil
}

func (a *AppState) stopWatcher() {
	if a == nil || a.watcher == nil {
		return
	}
	nw := a.watcher
	a.watcher = nil
	nw.once.Do(func() {
		nw.cancel()
		_ = nw.w.Close()
		<-nw.done
	})
}

func (a *AppState) runWatchLoop(ctx context.Context, nw *notebookWatcher) {
	defer close(nw.done)
	var timer *time.Timer
	var timerC <-chan time.Time
	resetDebounce := func() {
		if timer == nil {
			timer = time.NewTimer(watchDebounce)
			timerC = timer.C
			return
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(watchDebounce)
	}
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-nw.w.Events():
			if !ok {
				return
			}
			if !ev.Overflow && watchIgnorePath(ev.Path, ev.IsDir) {
				continue
			}
			if !ev.Overflow && !ev.IsDir {
				if _, isDoc := storage.DetectFormat(ev.Path); !isDoc {
					continue
				}
			}
			resetDebounce()
		case <-timerC:
			timerC = nil
			a.onUI(func() {
				if a.closing.Load() || a.notebook == nil || a.notebook.closed {
					return
				}
				if err := a.SyncExternalNow(); err != nil {
					log.Printf("external notebook sync: %v", err)
				}
			})
		}
	}
}

// SyncExternalNow rescans the notebook directory for external file additions,
// modifications, and deletions (skipping EchoTable self-writes), reconciling
// clean open editors via OriginExternal, auto-merging non-overlapping dirty
// edits, and surfacing a non-blocking Reload / Keep Mine notice on overlap.
func (a *AppState) SyncExternalNow() error {
	if a == nil || a.notebook == nil || a.notebook.store == nil || a.notebook.closed {
		return nil
	}
	diff, err := a.notebook.store.SyncExternal(a.nextKey)
	if err != nil {
		return err
	}
	if diff.NextKey > a.nextKey {
		a.nextKey = diff.NextKey
	}
	if diff.Empty() {
		return nil
	}

	changedShell := false
	now := time.Now()

	// 1. Externally added plain files.
	for _, added := range diff.Added {
		if a.sessionByKey(added.Key) != nil {
			continue
		}
		if a.addExternalSession(added) != nil {
			changedShell = true
		}
	}

	// 2. Externally deleted plain files.
	deletedAny := false
	for _, key := range diff.Deleted {
		session := a.sessionByKey(key)
		if session == nil {
			continue
		}
		if session.engine != nil && a.isSessionDirty(session) {
			// Preserve unsaved local buffer in memory: next save will recreate
			// the file cleanly rather than destroying user work.
			session.handed = nil
			session.saved = false
			continue
		}
		a.Notices.Dismiss(session.conflictNoticeID())
		a.unregisterEngine(key)
		if a.Workspace != nil {
			_ = a.Workspace.Discard(session.page)
		}
		session.close()
		_ = a.library.TrashSheet(library.SheetID(key), now)
		_ = a.library.DeleteSheet(library.SheetID(key))
		a.dropSession(session.page)
		deletedAny = true
		changedShell = true
	}
	if deletedAny {
		a.selectMounted()
		a.libraryChanged()
	}

	// 3. Externally modified plain files.
	for _, mod := range diff.Modified {
		session := a.sessionByKey(mod.Key)
		if session == nil {
			if a.addExternalSession(mod) != nil {
				changedShell = true
			}
			continue
		}

		// Closed sheet: refresh cached summary/tasks only.
		if session.engine == nil {
			session.format = mod.Format
			session.summary = mod.Summary
			a.library.SetTasks(library.SheetID(mod.Key), mod.Summary.Tasks)
			a.sessionsRev++
			changedShell = true
			continue
		}

		// Open sheet: parse external file with matching capabilities.
		loaded, err := storage.LoadFile(mod.FullPath, capsForFormat(session.effectiveFormat()))
		if err != nil {
			log.Printf("external reload %s: %v", mod.RelPath, err)
			continue
		}
		if a.reconcileOpenSession(session, loaded.Snapshot, now) {
			changedShell = true
		}
	}

	if changedShell {
		a.refreshShell()
		a.refreshEditorChrome()
		a.reindex()
		a.bump()
		a.wake()
	}
	return nil
}

func (a *AppState) sessionByKey(key storage.PageKey) *sheetSession {
	for _, s := range a.sessions {
		if s.key == key {
			return s
		}
	}
	return nil
}

func (a *AppState) addExternalSession(ch storage.ExternalChange) *sheetSession {
	if a.Workspace == nil {
		return nil
	}
	var created *sheetSession
	_, err := a.Workspace.CreatePageFrom(func(id workspace.PageID) (workspace.Session, error) {
		session := &sheetSession{
			page:    id,
			key:     ch.Key,
			format:  ch.Format,
			summary: ch.Summary,
			saved:   true,
		}
		created = session
		return session, nil
	})
	if err != nil || created == nil {
		return nil
	}
	a.putSession(created.page, created)
	if _, ok := a.library.Sheet(library.SheetID(ch.Key)); !ok {
		_ = a.library.AddSheet(library.SheetID(ch.Key), library.Inbox, ch.Created)
	}
	a.library.SetTasks(library.SheetID(ch.Key), ch.Summary.Tasks)
	return created
}

// isSessionDirty reports whether an open session holds local edits not yet
// reflected in its last diskBase snapshot.
func (a *AppState) isSessionDirty(session *sheetSession) bool {
	if session == nil || session.engine == nil {
		return false
	}
	cur := session.engine.Snapshot()
	base := a.diskBaseFor(session.key)
	if base == nil {
		// Never synced from/to disk yet; treat as dirty if edited past handed.
		return session.handed != nil && cur.Root() != session.handed.Root()
	}
	return !blocksSliceEqual(base.Root().Slot(0).Children(), cur.Root().Slot(0).Children())
}

// reconcileOpenSession reconciles an externally modified disk snapshot into an
// open sheetSession:
//   - Clean buffer -> ApplyExternal (OriginExternal, preserves untouched *doc.Node pointers).
//   - Dirty buffer with non-overlapping block edits -> 3-way merge via ApplyExternal.
//   - Dirty buffer with overlapping block edits -> non-blocking Reload / Keep Mine banner.
func (a *AppState) reconcileOpenSession(session *sheetSession, diskSnap *doc.Snapshot, now time.Time) bool {
	cur := session.engine.Snapshot()
	if blocksSliceEqual(cur.Root().Slot(0).Children(), diskSnap.Root().Slot(0).Children()) {
		// Identical content: reconcile provenance silently.
		if _, err := session.engine.ApplyExternal(diskSnap, now); err == nil {
			snap := session.engine.Snapshot()
			a.setDiskBase(session.key, diskSnap)
			session.handed = snap
			a.clearConflict(session)
		}
		return false
	}

	if !a.isSessionDirty(session) {
		if _, err := session.engine.ApplyExternal(diskSnap, now); err != nil {
			log.Printf("ApplyExternal page %d: %v", session.key, err)
			return false
		}
		snap := session.engine.Snapshot()
		a.setDiskBase(session.key, diskSnap)
		session.handed = snap
		a.clearConflict(session)
		a.refreshOpenSessionSummary(session, snap)
		return true
	}

	// Dirty open buffer: try non-overlapping block 3-way merge against diskBase.
	base := a.diskBaseFor(session.key)
	if base != nil {
		if merged, ok := mergeSnapshots3Way(base, cur, diskSnap); ok {
			if _, err := session.engine.ApplyExternal(merged, now); err == nil {
				snap := session.engine.Snapshot()
				a.setDiskBase(session.key, diskSnap)
				// Mark handed = nil so Saver persists the merged document back to disk.
				session.handed = nil
				a.clearConflict(session)
				a.refreshOpenSessionSummary(session, snap)
				a.savePage(session)
				return true
			}
		}
	}

	// Overlapping edits: never discard user work; surface a sticky Reload / Keep Mine banner.
	// Cancel any pre-conflict queued autosave so flushing saver cannot overwrite disk.
	session.conflicted = true
	session.conflictSnap = diskSnap
	if a.notebook != nil && a.notebook.saver != nil {
		a.notebook.saver.CancelContent(session.key)
	}
	title := session.Title()
	if title == "" {
		title = locales.Untitled()
	}
	key := session.key
	a.Notices.Post(Notice{
		ID:                session.conflictNoticeID(),
		Kind:              NoticeWarning,
		Sticky:            true,
		Title:             locales.ExternalConflictTitle(),
		Description:       locales.ExternalConflictDescription(title),
		Action:            locales.ExternalConflictReload(),
		OnAction:          func() { a.reloadConflictedSheet(key) },
		SecondaryAction:   locales.ExternalConflictKeepMine(),
		OnSecondaryAction: func() { a.keepMineConflictedSheet(key) },
	})
	return true
}

func (a *AppState) clearConflict(session *sheetSession) {
	if !session.conflicted && session.conflictSnap == nil {
		return
	}
	session.conflicted = false
	session.conflictSnap = nil
	a.Notices.Dismiss(session.conflictNoticeID())
}

// reloadConflictedSheet accepts the external disk snapshot for a conflicted
// sheet via OriginExternal Reconcile.
func (a *AppState) reloadConflictedSheet(key storage.PageKey) {
	session := a.sessionByKey(key)
	if session == nil || session.engine == nil || session.conflictSnap == nil {
		return
	}
	diskSnap := session.conflictSnap
	if _, err := session.engine.ApplyExternal(diskSnap, time.Now()); err != nil {
		a.fail(locales.CouldntOpenPage(), err)
		return
	}
	snap := session.engine.Snapshot()
	a.setDiskBase(session.key, diskSnap)
	session.handed = snap
	a.clearConflict(session)
	a.refreshOpenSessionSummary(session, snap)
	a.refreshShell()
	a.reindex()
	a.bump()
}

// keepMineConflictedSheet keeps the user's in-memory buffer and writes it
// atomically to disk, dismissing the conflict notice.
func (a *AppState) keepMineConflictedSheet(key storage.PageKey) {
	session := a.sessionByKey(key)
	if session == nil || session.engine == nil {
		return
	}
	a.clearConflict(session)
	session.handed = nil
	a.savePage(session)
	a.refreshShell()
	a.reindex()
	a.bump()
}

func (a *AppState) refreshOpenSessionSummary(session *sheetSession, snap *doc.Snapshot) {
	session.summarized = snap
	summary := session.summarizer.Summarize(snap.Root())
	session.summary = summary
	a.library.SetTasks(library.SheetID(session.key), summary.Tasks)
	a.sessionsRev++
}

// --- Non-Overlapping Block 3-Way Merge -----------------------------------

// mergeSnapshots3Way merges local and disk against their common ancestor base
// at top-level block granularity. It returns (merged, true) only when local and
// disk modified strictly disjoint blocks; any overlapping edit returns (nil, false).
func mergeSnapshots3Way(base, local, disk *doc.Snapshot) (*doc.Snapshot, bool) {
	if base == nil || local == nil || disk == nil {
		return nil, false
	}
	baseKids := base.Root().Slot(0).Children()
	localKids := local.Root().Slot(0).Children()
	diskKids := disk.Root().Slot(0).Children()

	var merged []*doc.Node
	switch {
	case len(baseKids) == len(localKids) && len(baseKids) == len(diskKids):
		merged = make([]*doc.Node, len(baseKids))
		for i := range baseKids {
			lChanged := !blockNodeEqual(baseKids[i], localKids[i])
			dChanged := !blockNodeEqual(baseKids[i], diskKids[i])
			switch {
			case lChanged && dChanged:
				if !blockNodeEqual(localKids[i], diskKids[i]) {
					return nil, false
				}
				merged[i] = localKids[i]
			case dChanged:
				merged[i] = diskKids[i]
			default:
				merged[i] = localKids[i]
			}
		}
	case len(localKids) == len(baseKids) && len(diskKids) > len(baseKids):
		// Disk appended blocks while local only edited earlier blocks in base.
		if !blocksPrefixUnchanged(baseKids, diskKids[:len(baseKids)]) {
			// Check per-block disjointness across base range.
			merged = make([]*doc.Node, 0, len(diskKids))
			for i := range baseKids {
				lChanged := !blockNodeEqual(baseKids[i], localKids[i])
				dChanged := !blockNodeEqual(baseKids[i], diskKids[i])
				if lChanged && dChanged && !blockNodeEqual(localKids[i], diskKids[i]) {
					return nil, false
				}
				if dChanged {
					merged = append(merged, diskKids[i])
				} else {
					merged = append(merged, localKids[i])
				}
			}
			merged = append(merged, diskKids[len(baseKids):]...)
		} else {
			merged = make([]*doc.Node, 0, len(diskKids))
			merged = append(merged, localKids...)
			merged = append(merged, diskKids[len(baseKids):]...)
		}
	case len(diskKids) == len(baseKids) && len(localKids) > len(baseKids):
		// Local appended blocks while disk only edited earlier blocks in base.
		merged = make([]*doc.Node, 0, len(localKids))
		for i := range baseKids {
			lChanged := !blockNodeEqual(baseKids[i], localKids[i])
			dChanged := !blockNodeEqual(baseKids[i], diskKids[i])
			if lChanged && dChanged && !blockNodeEqual(localKids[i], diskKids[i]) {
				return nil, false
			}
			if dChanged {
				merged = append(merged, diskKids[i])
			} else {
				merged = append(merged, localKids[i])
			}
		}
		merged = append(merged, localKids[len(baseKids):]...)
	default:
		return nil, false
	}

	marks := doc.NewInterner()
	schema := local.Schema()
	freshKids := make([]*doc.Node, len(merged))
	for i, n := range merged {
		freshKids[i] = reInternNode(vocab.Fresh(n), marks)
	}
	root := doc.NewNodeWithID(local.Root().ID(), local.Root().Kind(), local.Root().Attrs(), "", doc.BlockSlot())
	snap, err := doc.NewSnapshot(schema, marks, root, 1)
	if err != nil {
		return nil, false
	}
	tx := snap.Begin(doc.Origin{Class: doc.OriginExternal})
	if err := tx.Apply(doc.Insert{Parent: root.ID(), Slot: 0, Index: 0, Nodes: freshKids}); err != nil {
		return nil, false
	}
	out, err := tx.Commit()
	if err != nil {
		return nil, false
	}
	return out, true
}

func blocksPrefixUnchanged(a, b []*doc.Node) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !blockNodeEqual(a[i], b[i]) {
			return false
		}
	}
	return true
}

func blocksSliceEqual(a, b []*doc.Node) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !blockNodeEqual(a[i], b[i]) {
			return false
		}
	}
	return true
}

func blockNodeEqual(a, b *doc.Node) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil || a.Kind() != b.Kind() || !a.Attrs().Equal(b.Attrs()) || a.NumSlots() != b.NumSlots() {
		return false
	}
	for i := range a.NumSlots() {
		sa, sb := a.Slot(i), b.Slot(i)
		if sa.IsInline() != sb.IsInline() || sa.Len() != sb.Len() {
			return false
		}
		if sa.IsInline() {
			var ia, ib []doc.Item
			sa.Content().Each(func(_ int, it doc.Item) bool { ia = append(ia, it); return true })
			sb.Content().Each(func(_ int, it doc.Item) bool { ib = append(ib, it); return true })
			if len(ia) != len(ib) {
				return false
			}
			for j := range ia {
				if ia[j].Text != ib[j].Text || !markSetsEqual(ia[j].Marks, ib[j].Marks) || !blockNodeEqual(ia[j].Node, ib[j].Node) {
					return false
				}
			}
		} else if !blocksSliceEqual(sa.Children(), sb.Children()) {
			return false
		}
	}
	return true
}

func markSetsEqual(a, b *doc.MarkSet) bool {
	if a == b {
		return true
	}
	var ma, mb []doc.Mark
	if a != nil {
		ma = a.Marks()
	}
	if b != nil {
		mb = b.Marks()
	}
	if len(ma) != len(mb) {
		return false
	}
	for i := range ma {
		if ma[i].Kind != mb[i].Kind || !ma[i].Attrs.Equal(mb[i].Attrs) {
			return false
		}
	}
	return true
}
