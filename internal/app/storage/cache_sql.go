package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"time"

	"github.com/caelyreth/incipit/internal/editor/syntax"
)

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
	isStub    bool
	seed      uint64
	docID     string
	fid       fileID
	summary   Summary
	mediaRefs []string
}

func (s *Store) loadCachedFiles(ctx context.Context) (map[string]cachedFileRow, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT f.page_key, f.rel_path, f.format, f.mtime_ns, f.size, f.sha256,
		       f.created, f.updated, f.viewed, f.is_stub, f.seed,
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
		var fmtID, isStub int
		var seed, devID, inoID int64
		var tagsJSON, mediaJSON string
		if err := rows.Scan(
			&r.key, &r.relPath, &fmtID, &r.mtimeNS, &r.size, &r.hash,
			&r.createdMS, &r.updatedMS, &r.viewedMS, &isStub, &seed,
			&r.docID, &devID, &inoID,
			&r.summary.Title, &r.summary.Excerpt, &r.summary.Words,
			&tagsJSON, &r.summary.Tasks.Open, &r.summary.Tasks.Done,
			&r.summary.Picture, &mediaJSON,
		); err != nil {
			return nil, err
		}
		r.format = syntax.FormatID(fmtID)
		r.isStub = isStub != 0
		r.seed = uint64(seed)
		r.fid = fileID{dev: uint64(devID), ino: uint64(inoID)}
		_ = json.Unmarshal([]byte(tagsJSON), &r.summary.Tags)
		_ = json.Unmarshal([]byte(mediaJSON), &r.mediaRefs)
		out[r.relPath] = r
	}
	return out, rows.Err()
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
	isStub := 0
	if r.isStub {
		isStub = 1
	}
	hash := r.hash
	if hash == nil {
		hash = []byte{}
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO files (page_key, rel_path, format, mtime_ns, size, sha256, created, updated, viewed, is_stub, seed, doc_id, dev_id, file_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (page_key) DO UPDATE SET
			rel_path = excluded.rel_path,
			format = excluded.format,
			mtime_ns = excluded.mtime_ns,
			size = excluded.size,
			sha256 = excluded.sha256,
			updated = excluded.updated,
			viewed = COALESCE(excluded.viewed, files.viewed),
			is_stub = excluded.is_stub,
			seed = excluded.seed,
			doc_id = excluded.doc_id,
			dev_id = excluded.dev_id,
			file_id = excluded.file_id`,
		r.key, r.relPath, int(r.format), r.mtimeNS, r.size, hash,
		r.createdMS, r.updatedMS, r.viewedMS, isStub, int64(r.seed),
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
