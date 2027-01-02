package storage

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// mediaGrace is how long a picture is kept after it was added, used or not.
const mediaGrace = 7 * 24 * time.Hour

// errUnreadable reports a page whose content a sweep cannot read.
var errUnreadable = errors.New("storage: a page's content cannot be read for its pictures")

// mediaUses counts, by hash, every figure referencing a managed picture across
// all plain .in/.md files (including .trash/) using the synced summaries cache.
func (s *Store) mediaUses(ctx context.Context) (map[string]int, error) {
	if _, err := s.syncIndex(ctx); err != nil {
		return nil, err
	}
	var foreign int
	if err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM files WHERE format NOT IN (?, ?)`,
		int(FormatIn), int(FormatMarkdown)).Scan(&foreign); err != nil {
		return nil, err
	}
	if foreign > 0 {
		return nil, fmt.Errorf("%w: %d pages in another format", errUnreadable, foreign)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT media_refs FROM summaries`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	uses := map[string]int{}
	for rows.Next() {
		var encoded string
		if err := rows.Scan(&encoded); err != nil {
			return nil, err
		}
		if encoded == "" || encoded == "[]" {
			continue
		}
		var refs []string
		if err := json.Unmarshal([]byte(encoded), &refs); err != nil {
			return nil, err
		}
		for _, hash := range refs {
			if hash != "" {
				uses[hash]++
			}
		}
	}
	return uses, rows.Err()
}

// sweepMedia lets go of pictures nothing names any more, then removes stray
// files in Media/ with no media_meta row.
func (s *Store) sweepMedia(ctx context.Context, now time.Time) error {
	if err := s.dropUnusedMedia(ctx, now); err != nil {
		return err
	}
	return s.sweepMediaFiles()
}

func (s *Store) dropUnusedMedia(ctx context.Context, now time.Time) error {
	hasExpired := false
	for _, media := range s.media {
		if now.Sub(media.Added) >= mediaGrace {
			hasExpired = true
			break
		}
	}
	if !hasExpired {
		return nil
	}
	uses, err := s.mediaUses(ctx)
	if err != nil {
		return err
	}
	unused := map[string]bool{}
	for hash, media := range s.media {
		if uses[hash] == 0 && now.Sub(media.Added) >= mediaGrace {
			unused[hash] = true
		}
	}
	if len(unused) == 0 {
		return nil
	}
	backups, err := s.backups()
	if err != nil {
		return err
	}
	for _, backup := range backups {
		if err := keepUsedInArchive(backup.path, unused); err != nil {
			return err
		}
		if len(unused) == 0 {
			return nil
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for hash := range unused {
		if _, err := tx.ExecContext(ctx, `DELETE FROM media_meta WHERE hash = ?`, hash); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for hash := range unused {
		delete(s.media, hash)
	}
	return nil
}

// keepUsedInArchive removes from unused any media hash referenced by a plain
// document inside a .tar.gz notebook backup.
func keepUsedInArchive(path string, unused map[string]bool) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("storage: backup %s: %w", filepath.Base(path), err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("storage: backup %s: %w", filepath.Base(path), err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("storage: backup %s: %w", filepath.Base(path), err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		format, ok := DetectFormat(hdr.Name)
		if !ok {
			continue
		}
		raw, err := io.ReadAll(tr)
		if err != nil {
			return fmt.Errorf("storage: backup %s: %w", filepath.Base(path), err)
		}
		snap, err := parsePlainBytes(raw, format, 0)
		if err != nil {
			return fmt.Errorf("storage: backup %s: %w", filepath.Base(path), err)
		}
		_, refs := collectTasksAndMedia(snap.Root())
		for _, hash := range refs {
			delete(unused, hash)
		}
		if len(unused) == 0 {
			return nil
		}
	}
}

func (s *Store) sweepMediaFiles() error {
	folders, err := os.ReadDir(filepath.Join(s.root, mediaDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, folder := range folders {
		if !folder.IsDir() {
			continue
		}
		path := filepath.Join(s.root, mediaDir, folder.Name())
		files, err := os.ReadDir(path)
		if err != nil {
			return err
		}
		for _, file := range files {
			hash := strings.TrimSuffix(file.Name(), filepath.Ext(file.Name()))
			if known, ok := s.media[hash]; ok && filepath.Base(s.MediaFile(known)) == file.Name() {
				continue
			}
			if err := os.Remove(filepath.Join(path, file.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}
