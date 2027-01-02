package storage

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/syntax"
)

type diskFile struct {
	relPath string
	format  syntax.FormatID
	mtimeNS int64
	size    int64
	inTrash bool
	fid     fileID
}

type diskScan struct {
	folders      []string
	trashFolders []string
	files        []diskFile
}

type syncResult struct {
	scan  diskScan
	meta  *WorkspaceMeta
	pages []Page
	byRel map[string]cachedFileRow
}

type pendingDiskFile struct {
	df       diskFile
	fullPath string
	raw      []byte
	sum      [32]byte
	hdr      syntax.MetaHeader
	hasHdr   bool
}

type pathRename struct {
	key                PageKey
	oldRel, newRel     string
	oldTrash, newTrash bool
}

type indexedUpdate struct {
	row      cachedFileRow
	tasks    []CachedTask
	statOnly bool
	moveOnly bool
}

type reconcileOpts struct {
	filterSelfWrites bool
	minNextKey       PageKey
	collectPages     bool
	collectExternal  bool
}

type reconcileResult struct {
	sync     syncResult
	external *ExternalSync
}

// scanNotebookDisk walks root for real folders and plain .in/.md documents,
// skipping reserved directories (.nosync, .incipit, Media, Backups, Recovery).
func scanNotebookDisk(root string) (diskScan, error) {
	var out diskScan
	err := filepath.WalkDir(root, func(full string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		if full == root {
			return nil
		}
		rel, err := filepath.Rel(root, full)
		if err != nil {
			return err
		}
		slash := filepath.ToSlash(rel)
		top := slash
		if i := strings.IndexByte(top, '/'); i >= 0 {
			top = top[:i]
		}
		if isReservedTopEntry(top) || top == workspaceMetaDir {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".") && slash != trashDir {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if slash == trashDir {
				return nil
			}
			if strings.HasPrefix(slash, trashDir+"/") {
				out.trashFolders = append(out.trashFolders, slash)
			} else {
				out.folders = append(out.folders, slash)
			}
			return nil
		}
		format, ok := DetectFormat(name)
		if !ok {
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		out.files = append(out.files, diskFile{
			relPath: slash,
			format:  format,
			mtimeNS: info.ModTime().UnixNano(),
			size:    info.Size(),
			inTrash: strings.HasPrefix(slash, trashDir+"/"),
			fid:     fileIDFromInfo(full, info),
		})
		return nil
	})
	return out, err
}

func scanDocID(ms *syntax.MetaScanner, format syntax.FormatID, raw []byte) string {
	if ms != nil {
		if hdr, ok := ms.Scan(format, raw); ok {
			return hdr.ID
		}
		return ""
	}
	if codec := syntax.CodecFor(format); codec != nil {
		if hdr, ok := codec.ScanMeta(raw); ok {
			return hdr.ID
		}
	}
	return ""
}

// matchRenamedFiles reconciles newly appeared disk paths against vanished cache
// rows in three tiers:
//  1. Unique non-empty document /id (.in /meta /id or .md frontmatter id)
//  2. Unique content SHA-256 (exact rename/move with unchanged bytes)
//  3. Unique local OS (dev_id, file_id) (same-machine rename + in-place edit)
//
// Matched rows are removed from stale; the returned map keys are indices into added.
func matchRenamedFiles(added []pendingDiskFile, stale map[string]cachedFileRow) map[int]cachedFileRow {
	if len(added) == 0 || len(stale) == 0 {
		return nil
	}
	matched := make(map[int]cachedFileRow)
	matchUniqueByKey(added, stale, matched,
		func(r cachedFileRow) (string, bool) { return r.docID, r.docID != "" },
		func(a *pendingDiskFile) (string, bool) { return a.hdr.ID, a.hdr.ID != "" },
	)
	if len(matched) < len(added) && len(stale) > 0 {
		matchUniqueByKey(added, stale, matched,
			func(r cachedFileRow) ([32]byte, bool) {
				if len(r.hash) != 32 {
					return [32]byte{}, false
				}
				var h [32]byte
				copy(h[:], r.hash)
				return h, true
			},
			func(a *pendingDiskFile) ([32]byte, bool) { return a.sum, true },
		)
	}
	if len(matched) < len(added) && len(stale) > 0 {
		matchUniqueByKey(added, stale, matched,
			func(r cachedFileRow) (fileID, bool) { return r.fid, r.fid.valid() },
			func(a *pendingDiskFile) (fileID, bool) {
				if !a.df.fid.valid() {
					a.df.fid = fileIDForPath(a.fullPath)
				}
				return a.df.fid, a.df.fid.valid()
			},
		)
	}
	return matched
}

func matchUniqueByKey[K comparable](
	added []pendingDiskFile,
	stale map[string]cachedFileRow,
	matched map[int]cachedFileRow,
	staleKey func(cachedFileRow) (K, bool),
	addedKey func(*pendingDiskFile) (K, bool),
) {
	staleByKey := make(map[K]string, len(stale))
	dupStale := map[K]bool{}
	for rel, r := range stale {
		k, ok := staleKey(r)
		if !ok {
			continue
		}
		if _, exists := staleByKey[k]; exists {
			dupStale[k] = true
		} else {
			staleByKey[k] = rel
		}
	}
	if len(staleByKey) == 0 {
		return
	}
	addCount := make(map[K]int, len(added))
	addKeys := make([]K, len(added))
	addOK := make([]bool, len(added))
	for i := range added {
		if _, done := matched[i]; done {
			continue
		}
		if k, ok := addedKey(&added[i]); ok {
			addKeys[i], addOK[i] = k, true
			addCount[k]++
		}
	}
	for i := range added {
		if !addOK[i] {
			continue
		}
		k := addKeys[i]
		if dupStale[k] || addCount[k] != 1 {
			continue
		}
		if rel, ok := staleByKey[k]; ok {
			if prev, still := stale[rel]; still {
				matched[i] = prev
				delete(stale, rel)
			}
		}
	}
}

func rewriteWorkspaceMetaRenames(meta *WorkspaceMeta, renames []pathRename) bool {
	if meta == nil || len(renames) == 0 {
		return false
	}
	changed := false
	for _, rn := range renames {
		if !rn.oldTrash && !rn.newTrash {
			for i := range meta.Sheets {
				if filepath.ToSlash(meta.Sheets[i].Path) == rn.oldRel || (rn.key > 0 && meta.Sheets[i].ID == int64(rn.key)) {
					if meta.Sheets[i].Path != rn.newRel {
						meta.Sheets[i].Path = rn.newRel
						changed = true
					}
				}
			}
		} else if rn.oldTrash && rn.newTrash {
			for i := range meta.Trash {
				if !meta.Trash[i].IsFolder && (filepath.ToSlash(meta.Trash[i].TrashPath) == rn.oldRel || (rn.key > 0 && meta.Trash[i].ID == int64(rn.key))) {
					if meta.Trash[i].TrashPath != rn.newRel {
						meta.Trash[i].TrashPath = rn.newRel
						changed = true
					}
				}
			}
		}
	}
	return changed
}

// syncIndex stat-diffs plain files on disk against .nosync/cache.sqlite,
// reading and SHA-256 hashing each changed file once, reconciling offline
// renames across 3 tiers (doc_id -> sha256 -> OS fileID), scanning byte-0
// metadata uniformly for .in and .md (fast-pathing metadata-only stubs), and
// full-parsing changed body content to keep summaries, tasks, and media_refs up to date.
func (s *Store) syncIndex(ctx context.Context) (syncResult, error) {
	res, err := s.reconcileDisk(ctx, reconcileOpts{collectPages: true})
	if err != nil {
		return syncResult{}, err
	}
	return res.sync, nil
}

// SyncExternal rescans plain files on disk against .nosync/cache.sqlite,
// ignoring files whose current SHA-256 matches EchoTable.IsSelfWrite, updates
// the local cache for external changes, and returns the diff. minNextKey
// (when > 0) sets a floor on newly allocated PageKeys so externally discovered
// files never collide with unsaved in-memory pages.
func (s *Store) SyncExternal(minNextKey PageKey) (*ExternalSync, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return nil, ErrClosed
	}
	res, err := s.reconcileDisk(context.Background(), reconcileOpts{
		filterSelfWrites: true,
		minNextKey:       minNextKey,
		collectExternal:  true,
	})
	if err != nil {
		return nil, err
	}
	return res.external, nil
}

func makeExternalChange(row cachedFileRow, fullPath string, sum [32]byte, snap *doc.Snapshot) ExternalChange {
	return ExternalChange{
		Key:      row.key,
		RelPath:  row.relPath,
		FullPath: fullPath,
		Format:   row.format,
		Summary:  row.summary,
		Created:  time.UnixMilli(row.createdMS),
		Updated:  time.UnixMilli(row.updatedMS),
		Hash:     sum,
		Snapshot: snap,
	}
}

func (s *Store) reconcileDisk(ctx context.Context, opts reconcileOpts) (reconcileResult, error) {
	meta, err := LoadWorkspaceMeta(s.root)
	if err != nil {
		return reconcileResult{}, err
	}
	scan, err := scanNotebookDisk(s.root)
	if err != nil {
		return reconcileResult{}, err
	}
	cached, err := s.loadCachedFiles(ctx)
	if err != nil {
		return reconcileResult{}, err
	}

	// Build stable path -> PageKey hints from workspace.toml.
	metaKeyByRel := map[string]PageKey{}
	usedKeys := map[PageKey]bool{}
	var maxKey PageKey
	if opts.minNextKey > 1 {
		maxKey = opts.minNextKey - 1
	}
	for _, r := range cached {
		usedKeys[r.key] = true
		maxKey = max(maxKey, r.key)
	}
	for _, sm := range meta.Sheets {
		if sm.ID > 0 {
			metaKeyByRel[filepath.ToSlash(sm.Path)] = PageKey(sm.ID)
			maxKey = max(maxKey, PageKey(sm.ID))
		}
	}
	for _, tr := range meta.Trash {
		if !tr.IsFolder && tr.ID > 0 {
			metaKeyByRel[filepath.ToSlash(tr.TrashPath)] = PageKey(tr.ID)
			maxKey = max(maxKey, PageKey(tr.ID))
		}
	}
	allocKey := func(rel string) PageKey {
		if k, ok := metaKeyByRel[rel]; ok && k > 0 && !usedKeys[k] {
			usedKeys[k] = true
			maxKey = max(maxKey, k)
			return k
		}
		maxKey++
		for usedKeys[maxKey] {
			maxKey++
		}
		usedKeys[maxKey] = true
		return maxKey
	}

	diskSet := make(map[string]bool, len(scan.files))
	var updates []indexedUpdate
	var added []pendingDiskFile
	var resultByRel map[string]cachedFileRow
	if opts.collectPages {
		resultByRel = make(map[string]cachedFileRow, len(scan.files))
	}
	var ext *ExternalSync
	if opts.collectExternal {
		ext = &ExternalSync{}
	}
	recordRow := func(u indexedUpdate, fullPath string, sum [32]byte, snap *doc.Snapshot, isAdded bool) {
		updates = append(updates, u)
		if opts.collectPages {
			resultByRel[u.row.relPath] = u.row
		}
		if opts.collectExternal && !u.statOnly {
			ch := makeExternalChange(u.row, fullPath, sum, snap)
			if isAdded {
				ext.Added = append(ext.Added, ch)
			} else {
				ext.Modified = append(ext.Modified, ch)
			}
		}
	}
	var ms syntax.MetaScanner

	for _, df := range scan.files {
		diskSet[df.relPath] = true
		prev, hadPrev := cached[df.relPath]
		if hadPrev && prev.mtimeNS == df.mtimeNS && prev.size == df.size {
			if opts.collectPages {
				resultByRel[df.relPath] = prev
			}
			continue
		}
		fullPath := filepath.Join(s.root, filepath.FromSlash(df.relPath))
		raw, err := os.ReadFile(fullPath)
		if err != nil {
			continue
		}
		sum := sha256.Sum256(raw)
		if opts.filterSelfWrites && s.echo != nil && s.echo.IsSelfWrite(fullPath, sum) {
			continue
		}
		if !hadPrev {
			var hdrCopy syntax.MetaHeader
			var hasHdr bool
			if h, ok := ms.Scan(df.format, raw); ok {
				hdrCopy = syntax.MetaHeader{ID: h.ID, Title: h.Title, Created: h.Created, Updated: h.Updated, EndByte: h.EndByte}
				hasHdr = true
			}
			added = append(added, pendingDiskFile{df: df, fullPath: fullPath, raw: raw, sum: sum, hdr: hdrCopy, hasHdr: hasHdr})
			continue
		}
		if bytes.Equal(prev.hash, sum[:]) {
			prev.mtimeNS, prev.size = df.mtimeNS, df.size
			if df.fid.valid() {
				prev.fid = df.fid
			} else if !prev.fid.valid() {
				prev.fid = fileIDForPath(fullPath)
			}
			recordRow(indexedUpdate{row: prev, statOnly: true}, fullPath, sum, nil, false)
			continue
		}
		if !df.fid.valid() {
			df.fid = fileIDForPath(fullPath)
		}
		row, tasks, snap, err := indexDiskBytes(raw, sum, df, prev.key, prev, true, nil, false, &ms, opts.collectExternal)
		if err != nil {
			continue
		}
		recordRow(indexedUpdate{row: row, tasks: tasks}, fullPath, sum, snap, false)
	}

	staleByRel := make(map[string]cachedFileRow)
	for rel, prev := range cached {
		if !diskSet[rel] {
			staleByRel[rel] = prev
		}
	}

	renamesMatched := matchRenamedFiles(added, staleByRel)
	var renames []pathRename
	for i := range added {
		a := &added[i]
		var hdrPtr *syntax.MetaHeader
		if a.hasHdr {
			hdrPtr = &a.hdr
		}
		if !a.df.fid.valid() {
			a.df.fid = fileIDForPath(a.fullPath)
		}
		if prev, renamed := renamesMatched[i]; renamed {
			renames = append(renames, pathRename{
				key: prev.key, oldRel: prev.relPath, newRel: a.df.relPath,
				oldTrash: strings.HasPrefix(prev.relPath, trashDir+"/"), newTrash: a.df.inTrash,
			})
			if bytes.Equal(prev.hash, a.sum[:]) && prev.format == a.df.format {
				prev.relPath, prev.mtimeNS, prev.size, prev.docID = a.df.relPath, a.df.mtimeNS, a.df.size, a.hdr.ID
				if a.df.fid.valid() {
					prev.fid = a.df.fid
				}
				recordRow(indexedUpdate{row: prev, moveOnly: true}, a.fullPath, a.sum, nil, false)
				continue
			}
			row, tasks, snap, err := indexDiskBytes(a.raw, a.sum, a.df, prev.key, prev, true, hdrPtr, true, &ms, opts.collectExternal)
			if err == nil {
				recordRow(indexedUpdate{row: row, tasks: tasks}, a.fullPath, a.sum, snap, false)
			}
			continue
		}
		key := allocKey(a.df.relPath)
		row, tasks, snap, err := indexDiskBytes(a.raw, a.sum, a.df, key, cachedFileRow{}, false, hdrPtr, true, &ms, opts.collectExternal)
		if err == nil {
			recordRow(indexedUpdate{row: row, tasks: tasks}, a.fullPath, a.sum, snap, true)
		}
	}

	var staleKeys []PageKey
	for _, prev := range staleByRel {
		staleKeys = append(staleKeys, prev.key)
	}
	if rewriteWorkspaceMetaRenames(meta, renames) {
		_ = SaveWorkspaceMeta(s.root, meta, s.echo)
	}
	if len(updates) > 0 || len(staleKeys) > 0 {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return reconcileResult{}, err
		}
		defer func() { _ = tx.Rollback() }()
		for _, key := range staleKeys {
			if err := deleteCachePageTx(ctx, tx, key); err != nil {
				return reconcileResult{}, err
			}
		}
		for _, u := range updates {
			switch {
			case u.moveOnly:
				err = moveCacheFileTx(ctx, tx, u.row)
			case u.statOnly:
				err = refreshCacheFileStatTx(ctx, tx, u.row.key, u.row.mtimeNS, u.row.size, u.row.fid)
			default:
				err = upsertCachePageTx(ctx, tx, u.row, u.tasks)
			}
			if err != nil {
				return reconcileResult{}, err
			}
		}
		if err := tx.Commit(); err != nil {
			return reconcileResult{}, err
		}
	}

	var out reconcileResult
	if opts.collectPages {
		pages := make([]Page, 0, len(resultByRel))
		for _, r := range resultByRel {
			pages = append(pages, Page{
				Key: r.key, Path: r.relPath, Format: r.format, Summary: r.summary,
				Created: time.UnixMilli(r.createdMS), Updated: time.UnixMilli(r.updatedMS), Viewed: timeOf(r.viewedMS),
			})
		}
		slices.SortFunc(pages, func(a, b Page) int { return cmp.Compare(a.Key, b.Key) })
		out.sync = syncResult{scan: scan, meta: meta, pages: pages, byRel: resultByRel}
	}
	if opts.collectExternal {
		slices.Sort(staleKeys)
		ext.Deleted = staleKeys
		ext.NextKey = maxKey + 1
		out.external = ext
	}
	return out, nil
}

func indexDiskBytes(
	raw []byte,
	sum [32]byte,
	df diskFile,
	key PageKey,
	prev cachedFileRow,
	hadPrev bool,
	hdr *syntax.MetaHeader,
	scanned bool,
	ms *syntax.MetaScanner,
	keepSnap bool,
) (cachedFileRow, []CachedTask, *doc.Snapshot, error) {
	mtimeMS := time.Unix(0, df.mtimeNS).UnixMilli()
	createdMS, updatedMS := mtimeMS, mtimeMS
	if hadPrev && prev.createdMS > 0 {
		createdMS = prev.createdMS
	}
	if !scanned {
		if ms != nil {
			if h, ok := ms.Scan(df.format, raw); ok {
				hdr = h
			}
		} else if codec := syntax.CodecFor(df.format); codec != nil {
			if h, ok := codec.ScanMeta(raw); ok {
				hdr = h
			}
		}
	}
	row := cachedFileRow{
		key: key, relPath: df.relPath, format: df.format,
		mtimeNS: df.mtimeNS, size: df.size, hash: sum[:],
		createdMS: createdMS, updatedMS: updatedMS, viewedMS: prev.viewedMS,
		fid: df.fid,
	}
	if hdr != nil {
		row.docID = hdr.ID
		if t := parseMetaTime(hdr.Created); !t.IsZero() {
			row.createdMS = t.UnixMilli()
		}
		if t := parseMetaTime(hdr.Updated); !t.IsZero() {
			row.updatedMS = t.UnixMilli()
		}
		// Fast path: metadata-only stub file (no body bytes after byte-0 header).
		if syntax.IsMetaOnlyStub(df.format, raw, hdr.EndByte) {
			row.isStub = true
			row.summary = Summary{Title: hdr.Title}
			return row, nil, nil, nil
		}
	}

	snap, err := parsePlainBytes(raw, df.format, 0)
	if err != nil {
		return cachedFileRow{}, nil, nil, err
	}
	summary, tasks, mediaRefs := extractPageFacts(snap.Root())
	if hdr != nil && summary.Title == "" && hdr.Title != "" {
		summary.Title = hdr.Title
	}
	row.summary = summary
	row.mediaRefs = mediaRefs
	if hadPrev && bytes.Equal(prev.hash, sum[:]) {
		row.seed = prev.seed
	}
	if !keepSnap {
		snap = nil
	}
	return row, tasks, snap, nil
}

func parseMetaTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, time.DateOnly} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}
