package storage

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/caelyreth/incipit/internal/app/library"
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/syntax"
)

// PageKey is a page's identity in the notebook, kept for the page's life.
type PageKey int64

// Summary is what a page's record shows of it in the library: its title,
// an excerpt, how many words it holds, the tags it writes and its tasks.
type Summary struct {
	Title, Excerpt string
	Words          int
	// Tags are the tags the page writes, most written first.
	Tags []Tag
	// Tasks are its task items, open and done.
	Tasks library.Tasks
	// Picture is the media of its first figure with a picture, "" for none.
	Picture string
}

// Tag is a tag a page writes, as first written, and how often.
type Tag struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// Equal reports whether two summaries say the same thing.
func (s Summary) Equal(o Summary) bool {
	return s.Title == o.Title && s.Excerpt == o.Excerpt && s.Words == o.Words && slices.Equal(s.Tags, o.Tags) && s.Tasks == o.Tasks && s.Picture == o.Picture
}

func encodeTags(tags []Tag) string {
	if len(tags) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(tags)
	return string(b)
}

func encodeStringList(items []string) string {
	if len(items) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(items)
	return string(b)
}

// Page is one stored page's record.
type Page struct {
	Key    PageKey
	Path   string
	Format syntax.FormatID
	Summary
	Created time.Time
	Updated time.Time
	// Viewed is when the page was last in front of the writer, zero for
	// one not looked at since pages kept it.
	Viewed time.Time
}

// ViewCaret is one end of a saved selection, anchored structurally without
// volatile session doc.IDs.
type ViewCaret struct {
	BlockPath []int  `json:"blockPath,omitempty"`
	Anchor    string `json:"anchor,omitempty"`
	Slot      int    `json:"slot"`
	Offset    int    `json:"offset"`
	Stop      int    `json:"stop"`
}

func (c ViewCaret) equal(other ViewCaret) bool {
	return c.Anchor == other.Anchor && c.Slot == other.Slot &&
		c.Offset == other.Offset && c.Stop == other.Stop &&
		slices.Equal(c.BlockPath, other.BlockPath)
}

func (c ViewCaret) clone() ViewCaret {
	c.BlockPath = slices.Clone(c.BlockPath)
	return c
}

// ViewState is a page's selection as the workspace keeps it.
type ViewState struct {
	Kind       uint8     `json:"kind"`
	Anchor     ViewCaret `json:"anchor"`
	Head       ViewCaret `json:"head"`
	NodePath   []int     `json:"nodePath,omitempty"`
	NodeAnchor string    `json:"nodeAnchor,omitempty"`
}

func (v ViewState) equal(other ViewState) bool {
	return v.Kind == other.Kind &&
		v.Anchor.equal(other.Anchor) &&
		v.Head.equal(other.Head) &&
		v.NodeAnchor == other.NodeAnchor &&
		slices.Equal(v.NodePath, other.NodePath)
}

func (v ViewState) clone() ViewState {
	v.Anchor = v.Anchor.clone()
	v.Head = v.Head.clone()
	v.NodePath = slices.Clone(v.NodePath)
	return v
}

// Layout is how the notebook was left: its open columns in order, each
// with its page and where it stood there, the column in front, and where
// each page was last shown, scrolled and selected.
type Layout struct {
	Columns  []Column              `json:"columns"`
	Front    int                   `json:"front"`
	HasFront bool                  `json:"hasFront"`
	Scroll   map[PageKey]float32   `json:"scroll,omitempty"`
	Views    map[PageKey]ViewState `json:"views,omitempty"`
}

// Column is one open column: its page, and how far it was scrolled and
// what it selected there.
type Column struct {
	Page   PageKey   `json:"page"`
	Scroll float32   `json:"scroll,omitempty"`
	View   ViewState `json:"view"`
}

func (c Column) equal(other Column) bool {
	return c.Page == other.Page && c.Scroll == other.Scroll && c.View.equal(other.View)
}

// Equal reports whether two layouts say the same thing.
func (l Layout) Equal(other Layout) bool {
	return l.Front == other.Front && l.HasFront == other.HasFront &&
		slices.EqualFunc(l.Columns, other.Columns, Column.equal) &&
		maps.Equal(l.Scroll, other.Scroll) &&
		maps.EqualFunc(l.Views, other.Views, ViewState.equal)
}

func (l Layout) clone() Layout {
	if l.Columns != nil {
		cols := make([]Column, len(l.Columns))
		for i, c := range l.Columns {
			c.View = c.View.clone()
			cols[i] = c
		}
		l.Columns = cols
	}
	l.Scroll = maps.Clone(l.Scroll)
	if l.Views != nil {
		views := make(map[PageKey]ViewState, len(l.Views))
		for k, v := range l.Views {
			views[k] = v.clone()
		}
		l.Views = views
	}
	return l
}

// Notebook is everything a launch restores.
type Notebook struct {
	// Pages are the sound pages, oldest/lowest key first.
	Pages  []Page
	Layout Layout
	// HasLayout reports whether a layout was saved at all.
	HasLayout bool
	// Library is how the pages are filed.
	Library library.Records
	// NextKey is the key the next new page takes.
	NextKey PageKey
	// Written is the words written each day, by DayOf.
	Written map[string]int
}

const layoutKey = "workspace"

type cachedFileRow struct {
	key       PageKey
	relPath   string
	format    syntax.FormatID
	mtimeNS   int64
	size      int64
	hash      []byte
	createdMS int64
	updatedMS int64
	viewedMS  sql.NullInt64
	metaOnly  bool
	isStub    bool
	seed      uint64
	docID     string
	fid       fileID
	summary   Summary
	mediaRefs []string
}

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

func (s *Store) loadCachedFiles(ctx context.Context) (map[string]cachedFileRow, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT f.page_key, f.rel_path, f.format, f.mtime_ns, f.size, f.sha256,
		       f.created, f.updated, f.viewed, f.meta_only, f.is_stub, f.seed,
		       f.doc_id, f.dev_id, f.file_id,
		       COALESCE(s.title, ''), COALESCE(s.excerpt, ''), COALESCE(s.words, 0),
		       COALESCE(s.tags, '[]'), COALESCE(s.open_tasks, 0), COALESCE(s.done_tasks, 0),
		       COALESCE(s.picture, ''), COALESCE(s.media_refs, '[]')
		FROM files f
		LEFT JOIN summaries s ON s.page_key = f.page_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]cachedFileRow{}
	for rows.Next() {
		var r cachedFileRow
		var fmtID, metaOnly, isStub int
		var seed, devID, inoID int64
		var tagsJSON, mediaJSON string
		if err := rows.Scan(
			&r.key, &r.relPath, &fmtID, &r.mtimeNS, &r.size, &r.hash,
			&r.createdMS, &r.updatedMS, &r.viewedMS, &metaOnly, &isStub, &seed,
			&r.docID, &devID, &inoID,
			&r.summary.Title, &r.summary.Excerpt, &r.summary.Words,
			&tagsJSON, &r.summary.Tasks.Open, &r.summary.Tasks.Done,
			&r.summary.Picture, &mediaJSON,
		); err != nil {
			return nil, err
		}
		r.format = syntax.FormatID(fmtID)
		r.metaOnly = metaOnly != 0
		r.isStub = isStub != 0
		r.seed = uint64(seed)
		r.fid = fileID{dev: uint64(devID), ino: uint64(inoID)}
		_ = json.Unmarshal([]byte(tagsJSON), &r.summary.Tags)
		_ = json.Unmarshal([]byte(mediaJSON), &r.mediaRefs)
		out[r.relPath] = r
	}
	return out, rows.Err()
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
	docID    string
}

type pathRename struct {
	key      PageKey
	oldRel   string
	newRel   string
	oldTrash bool
	newTrash bool
}

type indexedUpdate struct {
	row      cachedFileRow
	tasks    []CachedTask
	statOnly bool
	moveOnly bool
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

	// Tier 1: unique non-empty doc_id match.
	staleByDoc := make(map[string]string, len(stale))
	dupStaleDoc := map[string]bool{}
	for rel, r := range stale {
		if r.docID == "" {
			continue
		}
		if _, exists := staleByDoc[r.docID]; exists {
			dupStaleDoc[r.docID] = true
		} else {
			staleByDoc[r.docID] = rel
		}
	}
	addDocCount := make(map[string]int, len(added))
	for i := range added {
		if id := added[i].docID; id != "" {
			addDocCount[id]++
		}
	}
	for i := range added {
		id := added[i].docID
		if id == "" || dupStaleDoc[id] || addDocCount[id] != 1 {
			continue
		}
		if rel, ok := staleByDoc[id]; ok {
			if prev, still := stale[rel]; still {
				matched[i] = prev
				delete(stale, rel)
			}
		}
	}

	// Tier 2: unique content SHA-256 match.
	if len(matched) < len(added) && len(stale) > 0 {
		staleByHash := make(map[[32]byte]string, len(stale))
		dupStaleHash := map[[32]byte]bool{}
		for rel, r := range stale {
			if len(r.hash) != 32 {
				continue
			}
			var h [32]byte
			copy(h[:], r.hash)
			if _, exists := staleByHash[h]; exists {
				dupStaleHash[h] = true
			} else {
				staleByHash[h] = rel
			}
		}
		addHashCount := make(map[[32]byte]int, len(added))
		for i := range added {
			if _, done := matched[i]; !done {
				addHashCount[added[i].sum]++
			}
		}
		for i := range added {
			if _, done := matched[i]; done {
				continue
			}
			h := added[i].sum
			if dupStaleHash[h] || addHashCount[h] != 1 {
				continue
			}
			if rel, ok := staleByHash[h]; ok {
				if prev, still := stale[rel]; still {
					matched[i] = prev
					delete(stale, rel)
				}
			}
		}
	}

	// Tier 3: unique local OS (dev, file_id) match.
	if len(matched) < len(added) && len(stale) > 0 {
		staleByFID := make(map[fileID]string, len(stale))
		dupStaleFID := map[fileID]bool{}
		for rel, r := range stale {
			if !r.fid.valid() {
				continue
			}
			if _, exists := staleByFID[r.fid]; exists {
				dupStaleFID[r.fid] = true
			} else {
				staleByFID[r.fid] = rel
			}
		}
		if len(staleByFID) > 0 {
			addFIDCount := make(map[fileID]int, len(added))
			for i := range added {
				if _, done := matched[i]; done {
					continue
				}
				if !added[i].df.fid.valid() {
					added[i].df.fid = fileIDForPath(added[i].fullPath)
				}
				if added[i].df.fid.valid() {
					addFIDCount[added[i].df.fid]++
				}
			}
			for i := range added {
				if _, done := matched[i]; done {
					continue
				}
				fid := added[i].df.fid
				if !fid.valid() || dupStaleFID[fid] || addFIDCount[fid] != 1 {
					continue
				}
				if rel, ok := staleByFID[fid]; ok {
					if prev, still := stale[rel]; still {
						matched[i] = prev
						delete(stale, rel)
					}
				}
			}
		}
	}

	return matched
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
	meta, err := LoadWorkspaceMeta(s.root)
	if err != nil {
		return syncResult{}, err
	}
	scan, err := scanNotebookDisk(s.root)
	if err != nil {
		return syncResult{}, err
	}
	cached, err := s.loadCachedFiles(ctx)
	if err != nil {
		return syncResult{}, err
	}

	// Build stable path -> PageKey hints from workspace.toml.
	metaKeyByRel := map[string]PageKey{}
	usedKeys := map[PageKey]bool{}
	var maxKey PageKey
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
	resultByRel := make(map[string]cachedFileRow, len(scan.files))
	var ms syntax.MetaScanner

	for _, df := range scan.files {
		diskSet[df.relPath] = true
		prev, hadPrev := cached[df.relPath]
		if hadPrev && prev.mtimeNS == df.mtimeNS && prev.size == df.size && !prev.metaOnly {
			resultByRel[df.relPath] = prev
			continue
		}
		fullPath := filepath.Join(s.root, filepath.FromSlash(df.relPath))
		raw, err := os.ReadFile(fullPath)
		if err != nil {
			continue
		}
		sum := sha256.Sum256(raw)
		if !hadPrev {
			added = append(added, pendingDiskFile{
				df:       df,
				fullPath: fullPath,
				raw:      raw,
				sum:      sum,
				docID:    scanDocID(&ms, df.format, raw),
			})
			continue
		}
		if bytes.Equal(prev.hash, sum[:]) && !prev.metaOnly {
			prev.mtimeNS = df.mtimeNS
			prev.size = df.size
			if df.fid.valid() {
				prev.fid = df.fid
			} else if !prev.fid.valid() {
				prev.fid = fileIDForPath(fullPath)
			}
			updates = append(updates, indexedUpdate{row: prev, statOnly: true})
			resultByRel[df.relPath] = prev
			continue
		}
		if !df.fid.valid() {
			df.fid = fileIDForPath(fullPath)
		}
		row, tasks, err := indexDiskBytes(raw, sum, df, prev.key, prev, true, &ms)
		if err != nil {
			continue
		}
		updates = append(updates, indexedUpdate{row: row, tasks: tasks})
		resultByRel[df.relPath] = row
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
		if prev, renamed := renamesMatched[i]; renamed {
			renames = append(renames, pathRename{
				key:      prev.key,
				oldRel:   prev.relPath,
				newRel:   a.df.relPath,
				oldTrash: strings.HasPrefix(prev.relPath, trashDir+"/"),
				newTrash: a.df.inTrash,
			})
			if !a.df.fid.valid() {
				a.df.fid = fileIDForPath(a.fullPath)
			}
			if bytes.Equal(prev.hash, a.sum[:]) && !prev.metaOnly && prev.format == a.df.format {
				prev.relPath = a.df.relPath
				prev.mtimeNS = a.df.mtimeNS
				prev.size = a.df.size
				prev.docID = a.docID
				if a.df.fid.valid() {
					prev.fid = a.df.fid
				}
				updates = append(updates, indexedUpdate{row: prev, moveOnly: true})
				resultByRel[a.df.relPath] = prev
				continue
			}
			row, tasks, err := indexDiskBytes(a.raw, a.sum, a.df, prev.key, prev, true, &ms)
			if err != nil {
				continue
			}
			updates = append(updates, indexedUpdate{row: row, tasks: tasks})
			resultByRel[a.df.relPath] = row
			continue
		}
		if !a.df.fid.valid() {
			a.df.fid = fileIDForPath(a.fullPath)
		}
		key := allocKey(a.df.relPath)
		row, tasks, err := indexDiskBytes(a.raw, a.sum, a.df, key, cachedFileRow{}, false, &ms)
		if err != nil {
			continue
		}
		updates = append(updates, indexedUpdate{row: row, tasks: tasks})
		resultByRel[a.df.relPath] = row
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
			return syncResult{}, err
		}
		defer func() { _ = tx.Rollback() }()
		for _, key := range staleKeys {
			if err := deleteCachePageTx(ctx, tx, key); err != nil {
				return syncResult{}, err
			}
		}
		for _, u := range updates {
			switch {
			case u.moveOnly:
				if err := moveCacheFileTx(ctx, tx, u.row); err != nil {
					return syncResult{}, err
				}
			case u.statOnly:
				if err := refreshCacheFileStatTx(ctx, tx, u.row.key, u.row.mtimeNS, u.row.size, u.row.fid); err != nil {
					return syncResult{}, err
				}
			default:
				if err := upsertCachePageTx(ctx, tx, u.row, u.tasks); err != nil {
					return syncResult{}, err
				}
			}
		}
		if err := tx.Commit(); err != nil {
			return syncResult{}, err
		}
	}

	pages := make([]Page, 0, len(resultByRel))
	for _, r := range resultByRel {
		pages = append(pages, Page{
			Key:     r.key,
			Path:    r.relPath,
			Format:  r.format,
			Summary: r.summary,
			Created: time.UnixMilli(r.createdMS),
			Updated: time.UnixMilli(r.updatedMS),
			Viewed:  timeOf(r.viewedMS),
		})
	}
	slices.SortFunc(pages, func(a, b Page) int { return cmp.Compare(a.Key, b.Key) })
	return syncResult{scan: scan, meta: meta, pages: pages, byRel: resultByRel}, nil
}

// ExternalChange describes one plain-text file added or modified outside this
// process.
type ExternalChange struct {
	Key      PageKey
	RelPath  string
	FullPath string
	Format   syntax.FormatID
	Summary  Summary
	Created  time.Time
	Updated  time.Time
	Hash     [32]byte
}

// ExternalSync reports genuinely external plain-file additions, modifications,
// and deletions discovered by rescanning disk against .nosync/cache.sqlite
// while suppressing self-writes recorded in EchoTable.
type ExternalSync struct {
	Added    []ExternalChange
	Modified []ExternalChange
	Deleted  []PageKey
	NextKey  PageKey
}

// Empty reports whether no external plain-file changes were observed.
func (e *ExternalSync) Empty() bool {
	return e == nil || (len(e.Added) == 0 && len(e.Modified) == 0 && len(e.Deleted) == 0)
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

	ctx := context.Background()
	meta, err := LoadWorkspaceMeta(s.root)
	if err != nil {
		return nil, err
	}
	scan, err := scanNotebookDisk(s.root)
	if err != nil {
		return nil, err
	}
	cached, err := s.loadCachedFiles(ctx)
	if err != nil {
		return nil, err
	}

	metaKeyByRel := map[string]PageKey{}
	usedKeys := map[PageKey]bool{}
	var maxKey PageKey
	if minNextKey > 1 {
		maxKey = minNextKey - 1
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
	out := &ExternalSync{}
	var ms syntax.MetaScanner

	for _, df := range scan.files {
		diskSet[df.relPath] = true
		prev, hadPrev := cached[df.relPath]
		if hadPrev && prev.mtimeNS == df.mtimeNS && prev.size == df.size && !prev.metaOnly {
			continue
		}
		fullPath := filepath.Join(s.root, filepath.FromSlash(df.relPath))
		raw, err := os.ReadFile(fullPath)
		if err != nil {
			continue
		}
		sum := sha256.Sum256(raw)
		if s.echo != nil && s.echo.IsSelfWrite(fullPath, sum) {
			continue
		}
		if !hadPrev {
			added = append(added, pendingDiskFile{
				df:       df,
				fullPath: fullPath,
				raw:      raw,
				sum:      sum,
				docID:    scanDocID(&ms, df.format, raw),
			})
			continue
		}
		if bytes.Equal(prev.hash, sum[:]) && !prev.metaOnly {
			// Metadata-only touch (identical content): refresh stat in cache only.
			prev.mtimeNS = df.mtimeNS
			prev.size = df.size
			if df.fid.valid() {
				prev.fid = df.fid
			} else if !prev.fid.valid() {
				prev.fid = fileIDForPath(fullPath)
			}
			updates = append(updates, indexedUpdate{row: prev, statOnly: true})
			continue
		}
		if !df.fid.valid() {
			df.fid = fileIDForPath(fullPath)
		}
		row, tasks, err := indexDiskBytes(raw, sum, df, prev.key, prev, true, &ms)
		if err != nil {
			continue
		}
		updates = append(updates, indexedUpdate{row: row, tasks: tasks})
		out.Modified = append(out.Modified, ExternalChange{
			Key:      row.key,
			RelPath:  row.relPath,
			FullPath: fullPath,
			Format:   row.format,
			Summary:  row.summary,
			Created:  time.UnixMilli(row.createdMS),
			Updated:  time.UnixMilli(row.updatedMS),
			Hash:     sum,
		})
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
		if prev, renamed := renamesMatched[i]; renamed {
			renames = append(renames, pathRename{
				key:      prev.key,
				oldRel:   prev.relPath,
				newRel:   a.df.relPath,
				oldTrash: strings.HasPrefix(prev.relPath, trashDir+"/"),
				newTrash: a.df.inTrash,
			})
			if !a.df.fid.valid() {
				a.df.fid = fileIDForPath(a.fullPath)
			}
			if bytes.Equal(prev.hash, a.sum[:]) && !prev.metaOnly && prev.format == a.df.format {
				prev.relPath = a.df.relPath
				prev.mtimeNS = a.df.mtimeNS
				prev.size = a.df.size
				prev.docID = a.docID
				if a.df.fid.valid() {
					prev.fid = a.df.fid
				}
				updates = append(updates, indexedUpdate{row: prev, moveOnly: true})
				out.Modified = append(out.Modified, ExternalChange{
					Key:      prev.key,
					RelPath:  prev.relPath,
					FullPath: a.fullPath,
					Format:   prev.format,
					Summary:  prev.summary,
					Created:  time.UnixMilli(prev.createdMS),
					Updated:  time.UnixMilli(prev.updatedMS),
					Hash:     a.sum,
				})
				continue
			}
			row, tasks, err := indexDiskBytes(a.raw, a.sum, a.df, prev.key, prev, true, &ms)
			if err != nil {
				continue
			}
			updates = append(updates, indexedUpdate{row: row, tasks: tasks})
			out.Modified = append(out.Modified, ExternalChange{
				Key:      row.key,
				RelPath:  row.relPath,
				FullPath: a.fullPath,
				Format:   row.format,
				Summary:  row.summary,
				Created:  time.UnixMilli(row.createdMS),
				Updated:  time.UnixMilli(row.updatedMS),
				Hash:     a.sum,
			})
			continue
		}
		if !a.df.fid.valid() {
			a.df.fid = fileIDForPath(a.fullPath)
		}
		key := allocKey(a.df.relPath)
		row, tasks, err := indexDiskBytes(a.raw, a.sum, a.df, key, cachedFileRow{}, false, &ms)
		if err != nil {
			continue
		}
		updates = append(updates, indexedUpdate{row: row, tasks: tasks})
		out.Added = append(out.Added, ExternalChange{
			Key:      row.key,
			RelPath:  row.relPath,
			FullPath: a.fullPath,
			Format:   row.format,
			Summary:  row.summary,
			Created:  time.UnixMilli(row.createdMS),
			Updated:  time.UnixMilli(row.updatedMS),
			Hash:     a.sum,
		})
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
			return nil, err
		}
		defer func() { _ = tx.Rollback() }()
		for _, key := range staleKeys {
			if err := deleteCachePageTx(ctx, tx, key); err != nil {
				return nil, err
			}
		}
		for _, u := range updates {
			switch {
			case u.moveOnly:
				if err := moveCacheFileTx(ctx, tx, u.row); err != nil {
					return nil, err
				}
			case u.statOnly:
				if err := refreshCacheFileStatTx(ctx, tx, u.row.key, u.row.mtimeNS, u.row.size, u.row.fid); err != nil {
					return nil, err
				}
			default:
				if err := upsertCachePageTx(ctx, tx, u.row, u.tasks); err != nil {
					return nil, err
				}
			}
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
	}

	slices.Sort(staleKeys)
	out.Deleted = staleKeys
	out.NextKey = maxKey + 1
	return out, nil
}

func indexDiskBytes(raw []byte, sum [32]byte, df diskFile, key PageKey, prev cachedFileRow, hadPrev bool, ms *syntax.MetaScanner) (cachedFileRow, []CachedTask, error) {
	mtimeMS := time.Unix(0, df.mtimeNS).UnixMilli()
	createdMS := mtimeMS
	if hadPrev && prev.createdMS > 0 {
		createdMS = prev.createdMS
	}
	updatedMS := mtimeMS

	var hdr *syntax.MetaHeader
	var hasHdr bool
	var docID string
	if ms != nil {
		hdr, hasHdr = ms.Scan(df.format, raw)
	} else if codec := syntax.CodecFor(df.format); codec != nil {
		hdr, hasHdr = codec.ScanMeta(raw)
	}
	if hasHdr {
		docID = hdr.ID
	}

	// Fast path: metadata-only stub file (no body bytes after byte-0 header)
	// for both .in (/meta) and .md (YAML/TOML frontmatter).
	if hasHdr && isMetaOnlyStub(df.format, raw, hdr.EndByte) {
		summary := Summary{Title: hdr.Title}
		if t := parseMetaTime(hdr.Created); !t.IsZero() {
			createdMS = t.UnixMilli()
		}
		if t := parseMetaTime(hdr.Updated); !t.IsZero() {
			updatedMS = t.UnixMilli()
		}
		row := cachedFileRow{
			key:       key,
			relPath:   df.relPath,
			format:    df.format,
			mtimeNS:   df.mtimeNS,
			size:      df.size,
			hash:      sum[:],
			createdMS: createdMS,
			updatedMS: updatedMS,
			viewedMS:  prev.viewedMS,
			isStub:    true,
			docID:     docID,
			fid:       df.fid,
			summary:   summary,
		}
		return row, nil, nil
	}

	snap, err := parsePlainBytes(raw, df.format, 0)
	if err != nil {
		return cachedFileRow{}, nil, err
	}
	summary := Summarize(snap.Root())
	if hasHdr {
		if summary.Title == "" && hdr.Title != "" {
			summary.Title = hdr.Title
		}
		if t := parseMetaTime(hdr.Created); !t.IsZero() {
			createdMS = t.UnixMilli()
		}
		if t := parseMetaTime(hdr.Updated); !t.IsZero() {
			updatedMS = t.UnixMilli()
		}
	}
	tasks := collectTasks(snap.Root())
	mediaRefs := collectMediaRefs(snap.Root())
	row := cachedFileRow{
		key:       key,
		relPath:   df.relPath,
		format:    df.format,
		mtimeNS:   df.mtimeNS,
		size:      df.size,
		hash:      sum[:],
		createdMS: createdMS,
		updatedMS: updatedMS,
		viewedMS:  prev.viewedMS,
		isStub:    false,
		docID:     docID,
		fid:       df.fid,
		summary:   summary,
		mediaRefs: mediaRefs,
	}
	if hadPrev && bytes.Equal(prev.hash, sum[:]) {
		row.seed = prev.seed
	}
	return row, tasks, nil
}

func isMetaOnlyStub(format syntax.FormatID, raw []byte, endByte int) bool {
	src := raw
	if format == FormatIn {
		src = trimUTF8BOM(src)
		if bytes.IndexByte(src, '\r') >= 0 {
			src = bytes.ReplaceAll(src, []byte("\r\n"), []byte("\n"))
		}
	}
	if endByte < 0 {
		endByte = 0
	}
	return len(bytes.TrimSpace(src[min(endByte, len(src)):])) == 0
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

func refreshCacheFileStatTx(ctx context.Context, tx *sql.Tx, key PageKey, mtimeNS, size int64, fid fileID) error {
	_, err := tx.ExecContext(ctx, `UPDATE files SET mtime_ns = ?, size = ?, dev_id = ?, file_id = ? WHERE page_key = ?`,
		mtimeNS, size, int64(fid.dev), int64(fid.ino), key)
	return err
}

func moveCacheFileTx(ctx context.Context, tx *sql.Tx, r cachedFileRow) error {
	_, err := tx.ExecContext(ctx, `
		UPDATE files
		SET rel_path = ?, mtime_ns = ?, size = ?, doc_id = ?, dev_id = ?, file_id = ?
		WHERE page_key = ?`,
		r.relPath, r.mtimeNS, r.size, r.docID, int64(r.fid.dev), int64(r.fid.ino), r.key)
	return err
}

func deleteCachePageTx(ctx context.Context, tx *sql.Tx, key PageKey) error {
	for _, q := range []string{
		`DELETE FROM files WHERE page_key = ?`,
		`DELETE FROM summaries WHERE page_key = ?`,
		`DELETE FROM tasks WHERE page_key = ?`,
		`DELETE FROM wal_drafts WHERE page_key = ?`,
	} {
		if _, err := tx.ExecContext(ctx, q, key); err != nil {
			return err
		}
	}
	return nil
}

func upsertCachePageTx(ctx context.Context, tx *sql.Tx, r cachedFileRow, tasks []CachedTask) error {
	metaOnly := 0
	if r.metaOnly {
		metaOnly = 1
	}
	isStub := 0
	if r.isStub {
		isStub = 1
	}
	hash := r.hash
	if hash == nil {
		hash = []byte{}
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO files (page_key, rel_path, format, mtime_ns, size, sha256, created, updated, viewed, meta_only, is_stub, seed, doc_id, dev_id, file_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (page_key) DO UPDATE SET
			rel_path = excluded.rel_path,
			format = excluded.format,
			mtime_ns = excluded.mtime_ns,
			size = excluded.size,
			sha256 = excluded.sha256,
			updated = excluded.updated,
			viewed = COALESCE(excluded.viewed, files.viewed),
			meta_only = excluded.meta_only,
			is_stub = excluded.is_stub,
			seed = excluded.seed,
			doc_id = excluded.doc_id,
			dev_id = excluded.dev_id,
			file_id = excluded.file_id`,
		r.key, r.relPath, int(r.format), r.mtimeNS, r.size, hash,
		r.createdMS, r.updatedMS, r.viewedMS, metaOnly, isStub, int64(r.seed),
		r.docID, int64(r.fid.dev), int64(r.fid.ino),
	); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO summaries (page_key, title, excerpt, words, tags, open_tasks, done_tasks, picture, media_refs)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (page_key) DO UPDATE SET
			title = excluded.title,
			excerpt = excluded.excerpt,
			words = excluded.words,
			tags = excluded.tags,
			open_tasks = excluded.open_tasks,
			done_tasks = excluded.done_tasks,
			picture = excluded.picture,
			media_refs = excluded.media_refs`,
		r.key, r.summary.Title, r.summary.Excerpt, r.summary.Words,
		encodeTags(r.summary.Tags), r.summary.Tasks.Open, r.summary.Tasks.Done,
		r.summary.Picture, encodeStringList(r.mediaRefs),
	); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM tasks WHERE page_key = ?`, r.key); err != nil {
		return err
	}
	for _, t := range tasks {
		done := 0
		if t.Done {
			done = 1
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO tasks (page_key, anchor, text, done) VALUES (?, ?, ?, ?)`,
			r.key, t.Anchor, t.Text, done); err != nil {
			return err
		}
	}
	return nil
}

// Load reads the whole notebook from plain files on disk + .incipit/workspace.toml,
// accelerated by .nosync/cache.sqlite.
func (s *Store) Load() (Notebook, error) {
	ctx := context.Background()
	synced, err := s.syncIndex(ctx)
	if err != nil {
		return Notebook{}, err
	}
	notebook := Notebook{NextKey: 1, Pages: synced.pages}
	for _, p := range synced.pages {
		notebook.NextKey = max(notebook.NextKey, p.Key+1)
	}
	notebook.Library = buildLibraryRecords(synced)

	var encoded string
	switch err := s.db.QueryRowContext(ctx,
		`SELECT value FROM layout WHERE key = ?`, layoutKey).Scan(&encoded); err {
	case nil:
		notebook.HasLayout = json.Unmarshal([]byte(encoded), &notebook.Layout) == nil
	case sql.ErrNoRows:
	default:
		return Notebook{}, err
	}
	if notebook.Written, err = loadWritten(ctx, s.db); err != nil {
		return Notebook{}, err
	}
	return notebook, nil
}

// LoadPage reads a page's plain .in/.md document from disk and validates every
// node. A page never written, or holding only a summary stub, returns nil.
func (s *Store) LoadPage(key PageKey, schema *doc.Schema, _ *doc.Interner) (*doc.Snapshot, error) {
	ctx := context.Background()
	var relPath string
	var fmtID, isStub int
	err := s.db.QueryRowContext(ctx,
		`SELECT rel_path, format, is_stub FROM files WHERE page_key = ?`, key,
	).Scan(&relPath, &fmtID, &isStub)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if isStub != 0 {
		return nil, nil
	}
	fullPath := filepath.Join(s.root, filepath.FromSlash(relPath))
	raw, err := os.ReadFile(fullPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	format := syntax.FormatID(fmtID)
	if format == 0 {
		if det, ok := DetectFormat(relPath); ok {
			format = det
		} else {
			format = FormatIn
		}
	}
	codec := syntax.CodecFor(format)
	if codec == nil {
		return nil, fmt.Errorf("%w: page %d has format %d", ErrFormat, key, format)
	}
	snap, err := codec.ParseWith(raw, schema)
	if err != nil {
		return nil, fmt.Errorf("storage: page %d: %w", key, err)
	}
	return snap, nil
}

// PagePath returns the notebook-relative slash path and format of page key.
func (s *Store) PagePath(key PageKey) (string, syntax.FormatID, bool) {
	var rel string
	var fmtID int
	err := s.db.QueryRowContext(context.Background(),
		`SELECT rel_path, format FROM files WHERE page_key = ?`, key).Scan(&rel, &fmtID)
	if err != nil {
		return "", 0, false
	}
	return rel, syntax.FormatID(fmtID), true
}

// PageKeyForPath returns the PageKey mapped to relPath, if indexed.
func (s *Store) PageKeyForPath(relPath string) (PageKey, bool) {
	var key PageKey
	err := s.db.QueryRowContext(context.Background(),
		`SELECT page_key FROM files WHERE rel_path = ?`, filepath.ToSlash(relPath)).Scan(&key)
	if err != nil {
		return 0, false
	}
	return key, true
}

// TasksForPage returns the cached structural-anchor tasks of page key.
func (s *Store) TasksForPage(key PageKey) ([]CachedTask, error) {
	rows, err := s.db.QueryContext(context.Background(),
		`SELECT anchor, text, done FROM tasks WHERE page_key = ? ORDER BY anchor`, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CachedTask
	for rows.Next() {
		var t CachedTask
		var done int
		if err := rows.Scan(&t.Anchor, &t.Text, &done); err != nil {
			return nil, err
		}
		t.Done = done != 0
		out = append(out, t)
	}
	return out, rows.Err()
}

// buildLibraryRecords reconstructs library.Records from real disk folders +
// .incipit/workspace.toml + discovered sheet files.
func buildLibraryRecords(synced syncResult) library.Records {
	meta := synced.meta
	folderMetaByPath := map[string]FolderMeta{}
	usedGroupIDs := map[library.GroupID]bool{library.Inbox: true}
	var maxGroupID library.GroupID = library.Inbox
	for _, fm := range meta.Folders {
		p := filepath.ToSlash(fm.Path)
		folderMetaByPath[p] = fm
		if fm.ID > 0 {
			usedGroupIDs[library.GroupID(fm.ID)] = true
			maxGroupID = max(maxGroupID, library.GroupID(fm.ID))
		}
	}
	for _, sf := range meta.SmartFolders {
		if sf.ID > 0 {
			usedGroupIDs[library.GroupID(sf.ID)] = true
			maxGroupID = max(maxGroupID, library.GroupID(sf.ID))
		}
	}
	trashByPath := map[string]TrashMeta{}
	for _, tr := range meta.Trash {
		p := filepath.ToSlash(tr.TrashPath)
		trashByPath[p] = tr
		if tr.IsFolder && tr.ID > 0 {
			usedGroupIDs[library.GroupID(tr.ID)] = true
			maxGroupID = max(maxGroupID, library.GroupID(tr.ID))
		}
	}
	allocGroupID := func() library.GroupID {
		maxGroupID++
		for usedGroupIDs[maxGroupID] {
			maxGroupID++
		}
		usedGroupIDs[maxGroupID] = true
		return maxGroupID
	}

	var records library.Records
	hasRootSheet := false
	for _, p := range synced.pages {
		if !strings.HasPrefix(p.Path, trashDir+"/") && pathDirSlash(p.Path) == "" {
			hasRootSheet = true
			break
		}
	}
	if fm, ok := folderMetaByPath[""]; ok || hasRootSheet {
		inboxRec := library.GroupRecord{
			Group: library.Group{ID: library.Inbox, Name: library.InboxName},
		}
		if ok {
			inboxRec.Icon = fm.Icon
			inboxRec.Color = fm.Color
			inboxRec.Position = fm.Position
			inboxRec.Pinned = fm.Pinned
			inboxRec.Listed = fm.Listed
		}
		records.Groups = append(records.Groups, inboxRec)
	}

	// Sort live folders shallowest-first so parents get IDs before children.
	folders := slices.Clone(synced.scan.folders)
	slices.SortFunc(folders, func(a, b string) int {
		da, db := strings.Count(a, "/"), strings.Count(b, "/")
		if da != db {
			return cmp.Compare(da, db)
		}
		return cmp.Compare(a, b)
	})
	groupIDByPath := map[string]library.GroupID{"": library.Inbox}
	for _, rel := range folders {
		fm, hasFM := folderMetaByPath[rel]
		id := library.GroupID(fm.ID)
		if !hasFM || id <= library.Inbox {
			id = allocGroupID()
		}
		parentRel := pathDirSlash(rel)
		var parentID library.GroupID
		if parentRel != "" {
			parentID = groupIDByPath[parentRel]
		}
		groupIDByPath[rel] = id
		records.Groups = append(records.Groups, library.GroupRecord{
			Group: library.Group{
				ID:     id,
				Parent: parentID,
				Name:   path.Base(rel),
				Icon:   fm.Icon,
				Color:  fm.Color,
				Pinned: fm.Pinned,
				Listed: fm.Listed,
			},
			Position: fm.Position,
		})
	}

	// Trashed folders under .trash/.
	trashFolders := slices.Clone(synced.scan.trashFolders)
	slices.SortFunc(trashFolders, func(a, b string) int {
		da, db := strings.Count(a, "/"), strings.Count(b, "/")
		if da != db {
			return cmp.Compare(da, db)
		}
		return cmp.Compare(a, b)
	})
	for _, rel := range trashFolders {
		tr, hasTR := trashByPath[rel]
		id := library.GroupID(tr.ID)
		if !hasTR || id <= library.Inbox {
			id = allocGroupID()
		}
		parentRel := pathDirSlash(rel)
		var parentID library.GroupID
		if parentRel != trashDir && parentRel != "" {
			parentID = groupIDByPath[parentRel]
		}
		groupIDByPath[rel] = id
		trashedAt := time.UnixMilli(tr.TrashedMS)
		if tr.TrashedMS == 0 {
			trashedAt = time.Now()
		}
		records.Groups = append(records.Groups, library.GroupRecord{
			Group: library.Group{
				ID:      id,
				Parent:  parentID,
				Name:    path.Base(rel),
				Icon:    tr.Icon,
				Color:   tr.Color,
				Trashed: trashedAt,
				Pinned:  tr.Pinned,
				Listed:  tr.Listed,
			},
			Position: tr.Position,
		})
	}

	// Smart folders from workspace.toml.
	for _, sf := range meta.SmartFolders {
		id := library.GroupID(sf.ID)
		if id <= library.Inbox {
			id = allocGroupID()
		}
		records.Groups = append(records.Groups, library.GroupRecord{
			Group: library.Group{
				ID:     id,
				Parent: library.GroupID(sf.Parent),
				Name:   sf.Name,
				Query:  sf.Query,
				Icon:   sf.Icon,
				Color:  sf.Color,
				Pinned: sf.Pinned,
				Listed: sf.Listed,
			},
			Position: sf.Position,
		})
	}

	// Sheet records from discovered plain files + workspace.toml sheet/trash metadata.
	sheetMetaByPath := map[string]SheetMeta{}
	for _, sm := range meta.Sheets {
		sheetMetaByPath[filepath.ToSlash(sm.Path)] = sm
	}
	for _, p := range synced.pages {
		rel := p.Path
		inTrash := strings.HasPrefix(rel, trashDir+"/")
		var sh library.SheetRecord
		sh.ID = library.SheetID(p.Key)
		sh.Created = p.Created
		sh.Updated = p.Updated
		if inTrash {
			tr := trashByPath[rel]
			dir := pathDirSlash(rel)
			if gid, ok := groupIDByPath[dir]; ok {
				sh.Group = gid
			} else if origDir := pathDirSlash(tr.OriginalPath); origDir != "" {
				if gid, ok := groupIDByPath[origDir]; ok {
					sh.Group = gid
				} else {
					sh.Group = library.Inbox
				}
			} else {
				sh.Group = library.Inbox
			}
			if tr.TrashedMS > 0 {
				sh.Trashed = time.UnixMilli(tr.TrashedMS)
			} else {
				sh.Trashed = p.Updated
			}
			sh.Position = tr.Position
			sh.Pinned = tr.Pinned
		} else {
			dir := pathDirSlash(rel)
			if gid, ok := groupIDByPath[dir]; ok {
				sh.Group = gid
			} else {
				sh.Group = library.Inbox
			}
			if sm, ok := sheetMetaByPath[rel]; ok {
				sh.Position = sm.Position
				sh.Pinned = sm.Pinned
			}
		}
		records.Sheets = append(records.Sheets, sh)
	}
	return records
}

func timeOf(milliseconds sql.NullInt64) time.Time {
	if !milliseconds.Valid {
		return time.Time{}
	}
	return time.UnixMilli(milliseconds.Int64)
}

func millisecondsOf(at time.Time) sql.NullInt64 {
	if at.IsZero() {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: at.UnixMilli(), Valid: true}
}

// pageWrite is one page's record as it is now, and, when its content
// changed, the snapshot, format, and optional pre-emitted/verified artifacts
// to persist as a plain file.
type pageWrite struct {
	key      PageKey
	summary  Summary
	snap     *doc.Snapshot
	format   syntax.FormatID
	raw      []byte
	hasRaw   bool
	reparsed *doc.Snapshot
}

// change is one batch of writes from the Saver.
type change struct {
	pages    []pageWrite
	deleted  []PageKey
	library  *library.Records
	layout   *Layout
	settings []byte
	written  map[string]int
	viewed   map[PageKey]time.Time
}

// write persists plain-file truth (.in/.md files, folders, .trash/,
// .incipit/workspace.toml, .incipit/settings.json) and updates the rebuildable
// .nosync/cache.sqlite index. It returns post-save compacted snapshots keyed by PageKey.
func (s *Store) write(ctx context.Context, ch change, now time.Time) (map[PageKey]*doc.Snapshot, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	meta, err := LoadWorkspaceMeta(s.root)
	if err != nil {
		meta = &WorkspaceMeta{Version: workspaceMetaVer}
	}
	cachedByRel, err := s.loadCachedFiles(ctx)
	if err != nil {
		return nil, err
	}
	cachedByKey := make(map[PageKey]cachedFileRow, len(cachedByRel))
	usedPaths := make(map[string]bool, len(cachedByRel))
	for _, r := range cachedByRel {
		cachedByKey[r.key] = r
		usedPaths[strings.ToLower(r.relPath)] = true
	}

	metaDirty := false
	// 1. Apply hard deletions first.
	deletedSet := map[PageKey]bool{}
	for _, key := range ch.deleted {
		deletedSet[key] = true
		if row, ok := cachedByKey[key]; ok {
			full := filepath.Join(s.root, filepath.FromSlash(row.relPath))
			if err := os.Remove(full); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			delete(usedPaths, strings.ToLower(row.relPath))
			delete(cachedByRel, row.relPath)
			delete(cachedByKey, key)
			metaDirty = true
		}
	}

	// 2. Reconcile real folder structure & sheet moves when library changed.
	sheetTargetDir := map[PageKey]string{}
	sheetTrashed := map[PageKey]bool{}
	if ch.library != nil {
		groupDir, err := s.reconcileLibraryFolders(*ch.library, meta, cachedByKey, usedPaths)
		if err != nil {
			return nil, err
		}
		for _, sh := range ch.library.Sheets {
			key := PageKey(sh.ID)
			if deletedSet[key] {
				continue
			}
			dir := targetDirForSheet(sh, groupDir)
			sheetTargetDir[key] = dir
			sheetTrashed[key] = !sh.Trashed.IsZero()
			if row, ok := cachedByKey[key]; ok {
				if curDir := pathDirSlash(row.relPath); curDir != dir {
					newRel := allocUniquePath(dir, path.Base(row.relPath), usedPaths)
					oldFull := filepath.Join(s.root, filepath.FromSlash(row.relPath))
					newFull := filepath.Join(s.root, filepath.FromSlash(newRel))
					if err := os.MkdirAll(filepath.Dir(newFull), 0o755); err != nil {
						return nil, err
					}
					if _, serr := os.Stat(oldFull); serr == nil {
						if err := os.Rename(oldFull, newFull); err != nil {
							return nil, err
						}
					}
					delete(usedPaths, strings.ToLower(row.relPath))
					delete(cachedByRel, row.relPath)
					row.relPath = newRel
					usedPaths[strings.ToLower(newRel)] = true
					cachedByRel[newRel] = row
					cachedByKey[key] = row
				}
			}
		}
		metaDirty = true
	}

	// 3. Persist changed pages as plain .in/.md files and collect cache updates.
	type cacheUpsert struct {
		row   cachedFileRow
		tasks []CachedTask
	}
	var upserts []cacheUpsert
	compacted := map[PageKey]*doc.Snapshot{}
	nowMS := now.UnixMilli()

	for _, page := range ch.pages {
		row, hadRow := cachedByKey[page.key]
		format := page.format
		if format == 0 {
			if hadRow && row.format != 0 {
				format = row.format
			} else {
				format = FormatIn
			}
		}
		relPath := row.relPath
		if relPath == "" {
			dir := sheetTargetDir[page.key]
			relPath = allocSheetRelPath(dir, page.summary.Title, page.key, format, usedPaths)
			usedPaths[strings.ToLower(relPath)] = true
			metaDirty = true
		}
		fullPath := filepath.Join(s.root, filepath.FromSlash(relPath))
		createdMS := nowMS
		if hadRow && row.createdMS > 0 {
			createdMS = row.createdMS
		}

		if page.snap != nil {
			// Record in-flight draft in wal_drafts for crash safety before atomic
			// save, reusing pre-emitted bytes from Saver.writePending when present.
			rawDraft := page.raw
			hasRaw := page.hasRaw && page.format == format
			reparsed := page.reparsed
			if !hasRaw {
				if sf, ok := page.snap.UntouchedSource(); ok && sf.Format == uint8(format) {
					rawDraft = sf.Bytes
				} else {
					var err error
					rawDraft, err = emitPlainBytes(page.snap, format)
					if err != nil {
						return nil, err
					}
				}
				hasRaw = true
				reparsed = nil
			}
			walBytes := rawDraft
			if walBytes == nil {
				walBytes = []byte{}
			}
			if _, err := s.db.ExecContext(ctx, `
				INSERT INTO wal_drafts (page_key, rel_path, format, bytes, updated)
				VALUES (?, ?, ?, ?, ?)
				ON CONFLICT (page_key) DO UPDATE SET
					rel_path = excluded.rel_path, format = excluded.format,
					bytes = excluded.bytes, updated = excluded.updated`,
				page.key, relPath, int(format), walBytes, nowMS); err != nil {
				return nil, err
			}

			saved, err := savePreparedFile(fullPath, format, page.snap, rawDraft, hasRaw, reparsed, s.echo)
			if err != nil {
				return nil, err
			}
			_, _ = s.db.ExecContext(ctx, `DELETE FROM wal_drafts WHERE page_key = ?`, page.key)

			compacted[page.key] = saved.Compacted
			tasks := collectTasks(page.snap.Root())
			mediaRefs := collectMediaRefs(page.snap.Root())
			summary := page.summary
			newRow := cachedFileRow{
				key:       page.key,
				relPath:   relPath,
				format:    format,
				mtimeNS:   saved.MtimeNS,
				size:      saved.Size,
				hash:      saved.Hash[:],
				createdMS: createdMS,
				updatedMS: nowMS,
				viewedMS:  row.viewedMS,
				isStub:    false,
				seed:      page.snap.Seed(),
				docID:     scanDocID(nil, format, saved.Bytes),
				fid:       saved.fid,
				summary:   summary,
				mediaRefs: mediaRefs,
			}
			cachedByKey[page.key] = newRow
			cachedByRel[relPath] = newRow
			upserts = append(upserts, cacheUpsert{row: newRow, tasks: tasks})
		} else {
			// Summary-only save (saver.Page without snapshot): write a minimal
			// .in metadata stub if this page has no body file yet.
			isStub := !hadRow || row.isStub
			var mtimeNS, size int64
			var hashBytes []byte
			var fid fileID
			var docID string
			if isStub {
				stubBytes := formatStubIn(page.summary.Title, createdMS, nowMS)
				sum := sha256.Sum256(stubBytes)
				hashBytes = sum[:]
				if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
					return nil, err
				}
				if s.echo != nil {
					s.echo.Record(fullPath, sum)
				}
				if err := writePreparedFile(fullPath, func(w io.Writer) error {
					if len(stubBytes) == 0 {
						return nil
					}
					_, werr := w.Write(stubBytes)
					return werr
				}, nil); err != nil {
					if s.echo != nil {
						s.echo.Remove(fullPath, sum)
					}
					return nil, err
				}
				if s.echo != nil {
					s.echo.Record(fullPath, sum)
				}
				size = int64(len(stubBytes))
				if info, serr := os.Stat(fullPath); serr == nil {
					size = info.Size()
					mtimeNS = info.ModTime().UnixNano()
					fid = fileIDFromInfo(fullPath, info)
				}
				if !fid.valid() {
					fid = fileIDForPath(fullPath)
				}
			} else {
				mtimeNS, size, hashBytes, fid, docID = row.mtimeNS, row.size, row.hash, row.fid, row.docID
			}
			newRow := cachedFileRow{
				key:       page.key,
				relPath:   relPath,
				format:    format,
				mtimeNS:   mtimeNS,
				size:      size,
				hash:      hashBytes,
				createdMS: createdMS,
				updatedMS: nowMS,
				viewedMS:  row.viewedMS,
				isStub:    isStub,
				seed:      row.seed,
				docID:     docID,
				fid:       fid,
				summary:   page.summary,
				mediaRefs: row.mediaRefs,
			}
			cachedByKey[page.key] = newRow
			cachedByRel[relPath] = newRow
			upserts = append(upserts, cacheUpsert{row: newRow})
		}
	}

	// 4. Write portable .incipit/workspace.toml if library or sheet paths changed.
	if ch.library != nil {
		nextMeta := buildWorkspaceMeta(*ch.library, cachedByKey)
		if err := SaveWorkspaceMeta(s.root, nextMeta, s.echo); err != nil {
			return nil, err
		}
	} else if metaDirty {
		updateWorkspaceMetaSheets(meta, cachedByKey, deletedSet)
		if err := SaveWorkspaceMeta(s.root, meta, s.echo); err != nil {
			return nil, err
		}
	}

	// 5. Write portable .incipit/settings.json if settings changed.
	if ch.settings != nil {
		if err := s.saveSettings(ch.settings); err != nil {
			return nil, err
		}
	}

	// 6. Commit all cache updates (files, summaries, tasks, viewed, layout, days)
	// in a single transaction on .nosync/cache.sqlite.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	for _, key := range ch.deleted {
		if err := deleteCachePageTx(ctx, tx, key); err != nil {
			return nil, err
		}
	}
	// Persist any path changes caused by folder renames or moves.
	if ch.library != nil {
		for key, r := range cachedByKey {
			if _, err := tx.ExecContext(ctx, `UPDATE files SET rel_path = ? WHERE page_key = ?`, r.relPath, key); err != nil {
				return nil, err
			}
		}
	}
	for _, u := range upserts {
		if err := upsertCachePageTx(ctx, tx, u.row, u.tasks); err != nil {
			return nil, err
		}
	}
	for key, at := range ch.viewed {
		if _, err := tx.ExecContext(ctx, `UPDATE files SET viewed = ? WHERE page_key = ?`, at.UnixMilli(), key); err != nil {
			return nil, err
		}
	}
	if ch.layout != nil {
		encoded, err := json.Marshal(ch.layout)
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO layout (key, value) VALUES (?, ?)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value`,
			layoutKey, string(encoded)); err != nil {
			return nil, err
		}
	}
	if err := writeWritten(ctx, tx, ch.written); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return compacted, nil
}

// UpgradeMarkdownToIn performs a one-way upgrade of a .md sheet to canonical
// .in v1 format: converts via syntax.MDToInSnapshot, atomically writes the
// sibling <stem>.in file (echo-registered), removes the superseded .md file,
// and updates .incipit/workspace.toml + .nosync/cache.sqlite.
func (s *Store) UpgradeMarkdownToIn(key PageKey, snap *doc.Snapshot) (*doc.Snapshot, string, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	ctx := context.Background()
	cachedByRel, err := s.loadCachedFiles(ctx)
	if err != nil {
		return nil, "", err
	}
	cachedByKey := make(map[PageKey]cachedFileRow, len(cachedByRel))
	usedPaths := make(map[string]bool, len(cachedByRel))
	for _, r := range cachedByRel {
		cachedByKey[r.key] = r
		usedPaths[strings.ToLower(r.relPath)] = true
	}
	row, ok := cachedByKey[key]
	if !ok {
		return nil, "", fmt.Errorf("storage: page %d not found", key)
	}
	if row.format == FormatIn {
		return nil, row.relPath, ErrAlreadyIncipit
	}

	oldRel := row.relPath
	oldFull := filepath.Join(s.root, filepath.FromSlash(oldRel))
	mdSnap := snap
	if mdSnap == nil {
		raw, rerr := os.ReadFile(oldFull)
		if rerr != nil {
			return nil, "", rerr
		}
		mdSnap, rerr = syntax.CodecFor(FormatMarkdown).Parse(raw)
		if rerr != nil {
			return nil, "", rerr
		}
	}
	inSnap, err := syntax.MDToInSnapshot(mdSnap)
	if err != nil {
		return nil, "", err
	}

	// Derive <stem>.in in the same folder without colliding with any other file.
	dir := pathDirSlash(oldRel)
	base := path.Base(oldRel)
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if stem == "" {
		stem = fmt.Sprintf("sheet-%d", key)
	}
	delete(usedPaths, strings.ToLower(oldRel))
	newRel := allocUniquePath(dir, stem+FileExt(FormatIn), usedPaths)
	newFull := filepath.Join(s.root, filepath.FromSlash(newRel))

	saved, err := SaveFile(newFull, FormatIn, inSnap, s.echo)
	if err != nil {
		return nil, "", err
	}
	if s.echo != nil {
		s.echo.Record(oldFull, [32]byte{})
	}
	if err := os.Remove(oldFull); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, "", err
	}

	nowMS := time.Now().UnixMilli()
	createdMS := row.createdMS
	if createdMS == 0 {
		createdMS = nowMS
	}
	summary := Summarize(saved.Compacted.Root())
	tasks := collectTasks(saved.Compacted.Root())
	mediaRefs := collectMediaRefs(saved.Compacted.Root())
	newRow := cachedFileRow{
		key:       key,
		relPath:   newRel,
		format:    FormatIn,
		mtimeNS:   saved.MtimeNS,
		size:      saved.Size,
		hash:      saved.Hash[:],
		createdMS: createdMS,
		updatedMS: nowMS,
		viewedMS:  row.viewedMS,
		isStub:    false,
		seed:      saved.Compacted.Seed(),
		docID:     scanDocID(nil, FormatIn, saved.Bytes),
		fid:       saved.fid,
		summary:   summary,
		mediaRefs: mediaRefs,
	}
	cachedByKey[key] = newRow

	meta, merr := LoadWorkspaceMeta(s.root)
	if merr != nil {
		meta = &WorkspaceMeta{Version: workspaceMetaVer}
	}
	updateWorkspaceMetaSheets(meta, cachedByKey, nil)
	if err := SaveWorkspaceMeta(s.root, meta, s.echo); err != nil {
		return nil, "", err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = tx.Rollback() }()
	if err := upsertCachePageTx(ctx, tx, newRow, tasks); err != nil {
		return nil, "", err
	}
	if err := tx.Commit(); err != nil {
		return nil, "", err
	}
	return saved.Compacted, newRel, nil
}

func formatStubIn(title string, createdMS, updatedMS int64) []byte {
	if title == "" {
		return nil
	}
	var b bytes.Buffer
	b.WriteString("/meta\n")
	b.WriteString("/title = ")
	b.WriteString(strings.ReplaceAll(strings.ReplaceAll(title, "\r", " "), "\n", " "))
	b.WriteByte('\n')
	if createdMS > 0 {
		b.WriteString("/created = ")
		b.WriteString(time.UnixMilli(createdMS).UTC().Format(time.RFC3339Nano))
		b.WriteByte('\n')
	}
	if updatedMS > 0 {
		b.WriteString("/updated = ")
		b.WriteString(time.UnixMilli(updatedMS).UTC().Format(time.RFC3339Nano))
		b.WriteByte('\n')
	}
	b.WriteString("/\n")
	return b.Bytes()
}

func (s *Store) reconcileLibraryFolders(records library.Records, prevMeta *WorkspaceMeta, cachedByKey map[PageKey]cachedFileRow, usedPaths map[string]bool) (map[library.GroupID]string, error) {
	byID := map[library.GroupID]library.GroupRecord{}
	for _, g := range records.Groups {
		byID[g.ID] = g
	}
	prevDirByID := map[library.GroupID]string{}
	for _, fm := range prevMeta.Folders {
		if fm.ID > 0 {
			prevDirByID[library.GroupID(fm.ID)] = filepath.ToSlash(fm.Path)
		}
	}
	for _, tr := range prevMeta.Trash {
		if tr.IsFolder && tr.ID > 0 {
			prevDirByID[library.GroupID(tr.ID)] = filepath.ToSlash(tr.TrashPath)
		}
	}

	groupDir := map[library.GroupID]string{library.Inbox: ""}
	var resolve func(id library.GroupID, depth int) string
	resolve = func(id library.GroupID, depth int) string {
		if d, ok := groupDir[id]; ok {
			return d
		}
		if depth > 32 {
			return ""
		}
		g, ok := byID[id]
		if !ok || g.Smart() || g.ID == library.Inbox {
			return ""
		}
		seg := sanitizeFileSegment(g.Name, fmt.Sprintf("folder-%d", g.ID))
		var parent string
		if g.Parent != 0 && g.Parent != library.Inbox {
			parent = resolve(g.Parent, depth+1)
		}
		var dir string
		if !g.Trashed.IsZero() {
			if strings.HasPrefix(parent, trashDir+"/") || parent == trashDir {
				dir = path.Join(parent, seg)
			} else if parent != "" {
				dir = path.Join(trashDir, parent, seg)
			} else {
				dir = path.Join(trashDir, seg)
			}
		} else if parent != "" {
			dir = path.Join(parent, seg)
		} else {
			dir = seg
		}
		groupDir[id] = dir
		return dir
	}

	// Resolve all real folders and order shallowest first.
	var realGroups []library.GroupRecord
	for _, g := range records.Groups {
		if g.Smart() || g.ID == library.Inbox {
			continue
		}
		resolve(g.ID, 0)
		realGroups = append(realGroups, g)
	}
	slices.SortFunc(realGroups, func(a, b library.GroupRecord) int {
		da, db := strings.Count(groupDir[a.ID], "/"), strings.Count(groupDir[b.ID], "/")
		if da != db {
			return cmp.Compare(da, db)
		}
		return cmp.Compare(a.ID, b.ID)
	})

	for _, g := range realGroups {
		newDir := groupDir[g.ID]
		oldDir := prevDirByID[g.ID]
		newFull := filepath.Join(s.root, filepath.FromSlash(newDir))
		if oldDir != "" && oldDir != newDir {
			oldFull := filepath.Join(s.root, filepath.FromSlash(oldDir))
			if info, err := os.Stat(oldFull); err == nil && info.IsDir() {
				if err := os.MkdirAll(filepath.Dir(newFull), 0o755); err != nil {
					return nil, err
				}
				if err := os.Rename(oldFull, newFull); err == nil {
					prefix := oldDir + "/"
					for key, r := range cachedByKey {
						if strings.HasPrefix(r.relPath, prefix) {
							delete(usedPaths, strings.ToLower(r.relPath))
							r.relPath = newDir + "/" + strings.TrimPrefix(r.relPath, prefix)
							usedPaths[strings.ToLower(r.relPath)] = true
							cachedByKey[key] = r
						}
					}
				}
			}
		}
		if err := os.MkdirAll(newFull, 0o755); err != nil {
			return nil, err
		}
	}

	// Remove empty directories left behind by hard-deleted folders.
	activeDirs := map[string]bool{}
	for _, d := range groupDir {
		if d != "" {
			activeDirs[d] = true
		}
	}
	for id, oldDir := range prevDirByID {
		if oldDir == "" || activeDirs[oldDir] {
			continue
		}
		if _, exists := byID[id]; !exists {
			_ = os.Remove(filepath.Join(s.root, filepath.FromSlash(oldDir)))
		}
	}
	return groupDir, nil
}

func targetDirForSheet(sh library.SheetRecord, groupDir map[library.GroupID]string) string {
	gDir := groupDir[sh.Group]
	if sh.Trashed.IsZero() {
		return gDir
	}
	if strings.HasPrefix(gDir, trashDir+"/") || gDir == trashDir {
		return gDir
	}
	return trashDir
}

func buildWorkspaceMeta(records library.Records, cachedByKey map[PageKey]cachedFileRow) *WorkspaceMeta {
	meta := &WorkspaceMeta{Version: workspaceMetaVer}
	byID := map[library.GroupID]library.GroupRecord{}
	for _, g := range records.Groups {
		byID[g.ID] = g
	}
	groupDir := map[library.GroupID]string{library.Inbox: ""}
	var resolve func(id library.GroupID, depth int) string
	resolve = func(id library.GroupID, depth int) string {
		if d, ok := groupDir[id]; ok {
			return d
		}
		if depth > 32 {
			return ""
		}
		g, ok := byID[id]
		if !ok || g.Smart() || g.ID == library.Inbox {
			return ""
		}
		seg := sanitizeFileSegment(g.Name, fmt.Sprintf("folder-%d", g.ID))
		var parent string
		if g.Parent != 0 && g.Parent != library.Inbox {
			parent = resolve(g.Parent, depth+1)
		}
		var dir string
		if !g.Trashed.IsZero() {
			if strings.HasPrefix(parent, trashDir+"/") || parent == trashDir {
				dir = path.Join(parent, seg)
			} else if parent != "" {
				dir = path.Join(trashDir, parent, seg)
			} else {
				dir = path.Join(trashDir, seg)
			}
		} else if parent != "" {
			dir = path.Join(parent, seg)
		} else {
			dir = seg
		}
		groupDir[id] = dir
		return dir
	}

	for _, g := range records.Groups {
		if g.Smart() {
			meta.SmartFolders = append(meta.SmartFolders, SmartFolderMeta{
				ID:       int64(g.ID),
				Parent:   int64(g.Parent),
				Name:     g.Name,
				Query:    g.Query,
				Icon:     g.Icon,
				Color:    g.Color,
				Position: g.Position,
				Pinned:   g.Pinned,
				Listed:   g.Listed,
			})
			continue
		}
		dir := resolve(g.ID, 0)
		if !g.Trashed.IsZero() {
			meta.Trash = append(meta.Trash, TrashMeta{
				TrashPath: dir,
				ID:        int64(g.ID),
				IsFolder:  true,
				TrashedMS: g.Trashed.UnixMilli(),
				Icon:      g.Icon,
				Color:     g.Color,
				Position:  g.Position,
				Pinned:    g.Pinned,
				Listed:    g.Listed,
			})
			continue
		}
		meta.Folders = append(meta.Folders, FolderMeta{
			Path:     dir,
			ID:       int64(g.ID),
			Icon:     g.Icon,
			Color:    g.Color,
			Position: g.Position,
			Pinned:   g.Pinned,
			Listed:   g.Listed,
		})
	}

	recorded := map[PageKey]bool{}
	for _, sh := range records.Sheets {
		key := PageKey(sh.ID)
		row, ok := cachedByKey[key]
		if !ok || row.relPath == "" {
			continue
		}
		recorded[key] = true
		if !sh.Trashed.IsZero() {
			origDir := groupDir[sh.Group]
			origPath := path.Base(row.relPath)
			if origDir != "" && !strings.HasPrefix(origDir, trashDir) {
				origPath = path.Join(origDir, origPath)
			}
			meta.Trash = append(meta.Trash, TrashMeta{
				TrashPath:    row.relPath,
				OriginalPath: origPath,
				ID:           int64(sh.ID),
				IsFolder:     false,
				TrashedMS:    sh.Trashed.UnixMilli(),
				Position:     sh.Position,
				Pinned:       sh.Pinned,
			})
			continue
		}
		meta.Sheets = append(meta.Sheets, SheetMeta{
			Path:     row.relPath,
			ID:       int64(sh.ID),
			Position: sh.Position,
			Pinned:   sh.Pinned,
		})
	}
	// Preserve any written pages not yet listed in records.Sheets.
	for key, row := range cachedByKey {
		if recorded[key] || row.relPath == "" {
			continue
		}
		meta.Sheets = append(meta.Sheets, SheetMeta{
			Path: row.relPath,
			ID:   int64(key),
		})
	}
	return meta
}

func updateWorkspaceMetaSheets(meta *WorkspaceMeta, cachedByKey map[PageKey]cachedFileRow, deleted map[PageKey]bool) {
	kept := meta.Sheets[:0]
	seen := map[PageKey]bool{}
	for _, sm := range meta.Sheets {
		k := PageKey(sm.ID)
		if deleted[k] {
			continue
		}
		if row, ok := cachedByKey[k]; ok {
			sm.Path = row.relPath
			seen[k] = true
			kept = append(kept, sm)
		}
	}
	for key, row := range cachedByKey {
		if seen[key] || deleted[key] || row.relPath == "" || strings.HasPrefix(row.relPath, trashDir+"/") {
			continue
		}
		kept = append(kept, SheetMeta{Path: row.relPath, ID: int64(key)})
	}
	meta.Sheets = kept

	keptTrash := meta.Trash[:0]
	for _, tr := range meta.Trash {
		if !tr.IsFolder && deleted[PageKey(tr.ID)] {
			continue
		}
		keptTrash = append(keptTrash, tr)
	}
	meta.Trash = keptTrash
}

func pathDirSlash(rel string) string {
	dir := path.Dir(filepath.ToSlash(rel))
	if dir == "." || dir == "/" {
		return ""
	}
	return dir
}

func sanitizeFileSegment(raw, fallback string) string {
	var b strings.Builder
	count := 0
	for _, r := range strings.TrimSpace(raw) {
		if count >= 60 {
			break
		}
		switch {
		case r == '/' || r == '\\' || r == ':' || r == '*' || r == '?' || r == '"' || r == '<' || r == '>' || r == '|':
			b.WriteByte('-')
		case unicode.IsControl(r):
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
		count++
	}
	s := strings.Trim(strings.TrimSpace(b.String()), ".")
	if s == "" || s == "." || s == ".." || isReservedTopEntry(s) || strings.HasPrefix(s, ".") {
		return fallback
	}
	return s
}

func allocSheetRelPath(dir, title string, key PageKey, format syntax.FormatID, used map[string]bool) string {
	stem := sanitizeFileSegment(title, fmt.Sprintf("sheet-%d", key))
	ext := FileExt(format)
	return allocUniquePath(dir, stem+ext, used)
}

func allocUniquePath(dir, base string, used map[string]bool) string {
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	for n := 0; ; n++ {
		name := base
		if n > 0 {
			name = fmt.Sprintf("%s %d%s", stem, n+1, ext)
		}
		candidate := name
		if dir != "" {
			candidate = path.Join(dir, name)
		}
		if !used[strings.ToLower(candidate)] {
			return candidate
		}
	}
}
