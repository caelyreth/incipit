package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/caelyreth/incipit/internal/app/library"
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/syntax"
)

const layoutKey = "workspace"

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
			delete(cachedByKey, key)
			metaDirty = true
		}
	}

	// 2. Reconcile real folder structure & sheet moves when library changed.
	sheetTargetDir := map[PageKey]string{}
	movedPaths := map[PageKey]string{}
	var groupDir map[library.GroupID]string
	if ch.library != nil {
		groupDir, err = s.reconcileLibraryFolders(*ch.library, meta, cachedByKey, usedPaths, movedPaths)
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
					row.relPath = newRel
					usedPaths[strings.ToLower(newRel)] = true
					cachedByKey[key] = row
					movedPaths[key] = newRel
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
			tasks, mediaRefs := collectTasksAndMedia(page.snap.Root())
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
				summary:   page.summary,
				mediaRefs: mediaRefs,
			}
			cachedByKey[page.key] = newRow
			upserts = append(upserts, cacheUpsert{row: newRow, tasks: tasks})
		} else {
			// Summary-only save (saver.Page without snapshot): write a minimal
			// metadata stub if this page has no body file yet.
			isStub := !hadRow || row.isStub
			var mtimeNS, size int64
			var hashBytes []byte
			var fid fileID
			var docID string
			if isStub {
				var createdAt, updatedAt time.Time
				if createdMS > 0 {
					createdAt = time.UnixMilli(createdMS)
				}
				if nowMS > 0 {
					updatedAt = time.UnixMilli(nowMS)
				}
				stubBytes := syntax.FormatMetaStub(format, page.summary.Title, createdAt, updatedAt)
				sum := sha256.Sum256(stubBytes)
				hashBytes = sum[:]
				size, mtimeNS, fid, err = writeEchoFile(fullPath, stubBytes, sum, s.echo)
				if err != nil {
					return nil, err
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
			upserts = append(upserts, cacheUpsert{row: newRow})
		}
	}

	// 4. Write portable .incipit/workspace.toml if library or sheet paths changed.
	if ch.library != nil {
		nextMeta := buildWorkspaceMeta(*ch.library, groupDir, cachedByKey)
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
	// Persist only paths that actually moved due to folder renames or moves.
	for key, relPath := range movedPaths {
		if _, err := tx.ExecContext(ctx, `UPDATE files SET rel_path = ? WHERE page_key = ?`, relPath, key); err != nil {
			return nil, err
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
	summary, tasks, mediaRefs := extractPageFacts(saved.Compacted.Root())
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
