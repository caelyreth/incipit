package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

var (
	// ErrLocked reports a notebook another Incipit process holds.
	ErrLocked = errors.New("storage: the notebook is open in another Incipit window")
	// ErrForeign reports a file that does not belong to Incipit.
	ErrForeign = errors.New("storage: the notebook file belongs to another application")
	// ErrNewer reports a notebook written by a newer Incipit.
	ErrNewer = errors.New("storage: the notebook was written by a newer Incipit")
	// ErrClosed reports use of a closed store.
	ErrClosed = errors.New("storage: the notebook is closed")
	// ErrAlreadyIncipit reports an md -> in upgrade requested on a page that is already .in.
	ErrAlreadyIncipit = errors.New("storage: page is already in .in format")
)

const (
	cacheDBName     = "cache.sqlite"
	searchIndexName = "index.scorch"
	lockName        = ".lock"
	restoredMarker  = ".restored"
	trashDir        = ".trash"
	backupDir       = "Backups"
	recoveryDir     = "Recovery"
)

// Store is one open plain-file notebook with a 100% rebuildable local cache at
// <root>/.nosync/cache.sqlite, held by this process alone until Close.
type Store struct {
	root string
	db   *sql.DB
	lock *os.File
	echo *EchoTable
	// media is what the notebook keeps of its pictures, by hash.
	media map[string]Media
	// cacheRebuilt reports whether .nosync/cache.sqlite was freshly created
	// or recreated on Open.
	cacheRebuilt bool
	// Recovery is what opening found wrong and did about it.
	Recovery Recovery

	// launched is the backup this launch took, which a whole close pins
	// (pinBackup); "" for none.
	launched string

	mu      sync.Mutex
	writeMu sync.Mutex
	closed  bool
}

// Recovery reports what Open repaired. The zero value means the notebook
// opened as it was left.
type Recovery struct {
	// Damaged is the folder the damaged file(s) were moved into, kept for
	// inspection; it is never deleted by the app.
	Damaged string
	// Restored is the backup that replaced them, or nothing when no backup
	// checked out and the notebook rebuilt from plain files.
	Restored string
}

// Repaired reports whether opening had to repair damaged notebook metadata.
func (r Recovery) Repaired() bool { return r.Damaged != "" }

func lockPath(root string) string {
	return filepath.Join(root, noSyncName, lockName)
}

func cacheDBPath(root string) string {
	return filepath.Join(root, noSyncName, cacheDBName)
}

// SearchIndexPath returns the rebuildable Bleve index path inside .nosync/.
func (s *Store) SearchIndexPath() string {
	return filepath.Join(s.root, noSyncName, searchIndexName)
}

func restoredMarkerPath(root string) string {
	return filepath.Join(root, noSyncName, restoredMarker)
}

func acquireLock(root string) (*os.File, error) {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	keepLocal(root)
	if err := os.MkdirAll(filepath.Join(root, noSyncName), 0o755); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(lockPath(root), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	if err := tryLock(lock); err != nil {
		_ = lock.Close()
		return nil, err
	}
	_ = lock.Truncate(0)
	_, _ = lock.WriteAt([]byte(fmt.Sprintf("%d\n", os.Getpid())), 0)
	return lock, nil
}

func releaseLock(lock *os.File) error {
	if lock == nil {
		return nil
	}
	err := unlock(lock)
	if closeErr := lock.Close(); err == nil {
		err = closeErr
	}
	return err
}

// Open takes the notebook in root for this process, creating the folder and
// rebuildable .nosync/cache.sqlite as needed.
func Open(root string) (*Store, error) {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	lock, err := acquireLock(root)
	if err != nil {
		return nil, err
	}

	store := &Store{root: root, lock: lock, echo: NewEchoTable()}
	if err := store.open(); err != nil {
		_ = releaseLock(lock)
		return nil, err
	}
	return store, nil
}

// Root is the folder the notebook is in.
func (s *Store) Root() string { return s.root }

// CachePath is the path to the rebuildable .nosync/cache.sqlite file.
func (s *Store) CachePath() string { return cacheDBPath(s.root) }

// Echo returns the store's self-write echo table for watcher suppression.
func (s *Store) Echo() *EchoTable { return s.echo }

func (s *Store) open() error {
	ctx := context.Background()

	existed := hasPlainTruth(s.root)

	// Verify workspace.toml before indexing; recover damaged/truncated
	// workspace.toml from the newest verified backup if corrupted.
	metaPath := WorkspaceMetaPath(s.root)
	if info, statErr := os.Stat(metaPath); errors.Is(statErr, os.ErrNotExist) {
		if err := SaveWorkspaceMeta(s.root, &WorkspaceMeta{Version: workspaceMetaVer}, s.echo); err != nil {
			return err
		}
	} else if statErr == nil && info.Size() == 0 {
		if recErr := s.recoverWorkspace(ctx); recErr != nil {
			return recErr
		}
	} else if _, err := LoadWorkspaceMeta(s.root); err != nil {
		if errors.Is(err, ErrNewer) {
			return err
		}
		if recErr := s.recoverWorkspace(ctx); recErr != nil {
			return recErr
		}
	}

	db, rebuilt, err := s.openCache(ctx)
	if err != nil {
		return err
	}
	s.db = db
	s.cacheRebuilt = rebuilt
	closeOnErr := func(opErr error) error {
		_ = s.db.Close()
		s.db = nil
		return opErr
	}

	if err := s.replayWALDrafts(ctx); err != nil {
		return closeOnErr(err)
	}
	if err := s.loadMedia(ctx); err != nil {
		return closeOnErr(err)
	}
	if s.cacheRebuilt {
		if err := s.rebuildMediaFromDisk(ctx); err != nil {
			return closeOnErr(err)
		}
	}

	// A launch is a moment worth keeping when the notebook already existed.
	if existed && !s.Recovery.Repaired() {
		if err := s.backupIfStale(ctx, time.Now()); err != nil {
			return closeOnErr(err)
		}
	}

	markerPath := restoredMarkerPath(s.root)
	_, restErr := os.Stat(markerPath)
	restored := restErr == nil
	if restored {
		_ = os.Remove(markerPath)
	}
	if !s.Recovery.Repaired() && !restored {
		_ = s.sweepMedia(ctx, time.Now())
	}
	return nil
}

// openCache opens <root>/.nosync/cache.sqlite. Because the cache is 100%
// rebuildable from plain files, any missing, 0-byte, corrupt, or mismatched
// cache file is discarded and recreated cleanly.
func (s *Store) openCache(ctx context.Context) (*sql.DB, bool, error) {
	path := cacheDBPath(s.root)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, false, err
	}
	reset := func() {
		for _, suffix := range []string{"", "-wal", "-shm"} {
			_ = os.Remove(path + suffix)
		}
	}

	info, statErr := os.Stat(path)
	if statErr == nil && info.Size() == 0 {
		reset()
	}

	db, err := openDatabase(path)
	if err == nil {
		err = check(ctx, db)
	}
	var created bool
	if err == nil {
		created, err = initCacheSchema(ctx, db)
	}
	if err != nil && (damaged(err) || errors.Is(err, errCacheRebuild)) {
		if db != nil {
			_ = db.Close()
		}
		reset()
		db, err = openDatabase(path)
		if err == nil {
			created, err = initCacheSchema(ctx, db)
		}
		return db, true, err
	}
	if err != nil {
		if db != nil {
			_ = db.Close()
		}
		return nil, false, err
	}
	return db, created, nil
}

// openDatabase opens the local cache SQLite file with WAL mode and durability.
func openDatabase(path string) (*sql.DB, error) {
	pragmas := []string{
		"busy_timeout(5000)",
		"journal_mode(WAL)",
		"synchronous(FULL)",
		"foreign_keys(1)",
	}
	var query strings.Builder
	query.WriteString("_txlock=immediate")
	for _, pragma := range pragmas {
		query.WriteString("&_pragma=")
		query.WriteString(pragma)
	}
	db, err := sql.Open("sqlite", sqliteFileDSN(path, query.String()))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	if err := db.Ping(); err != nil {
		return db, err
	}
	return db, nil
}

var errDamaged = errors.New("storage: cache database is damaged")

func check(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, `PRAGMA quick_check`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var faults []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return err
		}
		if line != "ok" {
			faults = append(faults, line)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(faults) > 0 {
		return fmt.Errorf("%w: %s", errDamaged, strings.Join(faults, "; "))
	}
	return nil
}

func damaged(err error) bool {
	if errors.Is(err, errDamaged) {
		return true
	}
	var failure *sqlite.Error
	if errors.As(err, &failure) {
		switch failure.Code() & 0xff {
		case sqlite3.SQLITE_CORRUPT, sqlite3.SQLITE_NOTADB:
			return true
		}
	}
	return false
}

// recoverWorkspace moves a corrupted .incipit/workspace.toml aside into
// Recovery/ and restores from the newest verified backup when available.
func (s *Store) recoverWorkspace(ctx context.Context) error {
	backups, err := s.backups()
	if err != nil {
		return err
	}
	for _, b := range backups {
		if err := verifyBackupArchive(b.path); err != nil {
			continue
		}
		folder, err := restoreArchiveInto(s.root, b.path)
		if err != nil {
			return err
		}
		s.Recovery.Damaged = folder
		s.Recovery.Restored = b.path
		return nil
	}
	folder, err := uniqueSubdir(filepath.Join(s.root, recoveryDir), time.Now().Format("20060102-150405"))
	if err != nil {
		return err
	}
	src := WorkspaceMetaPath(s.root)
	if err := os.Rename(src, filepath.Join(folder, workspaceMetaFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	s.Recovery.Damaged = folder
	_ = syncDir(filepath.Dir(src))
	return nil
}

// replayWALDrafts flushes any in-flight draft saved before a crash to its
// target plain file and clears the wal_drafts row.
func (s *Store) replayWALDrafts(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `SELECT page_key, rel_path, bytes FROM wal_drafts`)
	if err != nil {
		return err
	}
	type draft struct {
		key  PageKey
		rel  string
		data []byte
	}
	var drafts []draft
	for rows.Next() {
		var d draft
		if err := rows.Scan(&d.key, &d.rel, &d.data); err != nil {
			rows.Close()
			return err
		}
		drafts = append(drafts, d)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(drafts) == 0 {
		return nil
	}
	for _, d := range drafts {
		if d.rel == "" {
			continue
		}
		target := filepath.Join(s.root, filepath.FromSlash(d.rel))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		data := d.data
		if err := writePreparedFile(target, func(w io.Writer) error {
			if len(data) == 0 {
				return nil
			}
			_, err := w.Write(data)
			return err
		}, nil); err != nil {
			return err
		}
		if _, err := s.db.ExecContext(ctx, `DELETE FROM wal_drafts WHERE page_key = ?`, d.key); err != nil {
			return err
		}
	}
	return nil
}

// Close finishes the notebook's upkeep and lets another process take it.
// The caller stops its Saver first.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	ctx := context.Background()
	err := s.maintain(ctx)
	if pinErr := s.pinBackup(); err == nil {
		err = pinErr
	}
	if closeErr := s.db.Close(); err == nil {
		err = closeErr
	}
	if unlockErr := unlock(s.lock); err == nil {
		err = unlockErr
	}
	if closeErr := s.lock.Close(); err == nil {
		err = closeErr
	}
	return err
}

func (s *Store) maintain(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `PRAGMA optimize`); err != nil {
		return err
	}
	var free, total int64
	if err := s.db.QueryRowContext(ctx, `PRAGMA freelist_count`).Scan(&free); err != nil {
		return err
	}
	if err := s.db.QueryRowContext(ctx, `PRAGMA page_count`).Scan(&total); err != nil {
		return err
	}
	if total > 0 && free*4 > total {
		if _, err := s.db.ExecContext(ctx, `PRAGMA incremental_vacuum`); err != nil {
			return err
		}
	}
	_, err := s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	return err
}
