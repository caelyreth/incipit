package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// cacheApplicationID marks a SQLite file as an Incipit rebuildable cache
// ("INCC"). Any mismatch or corruption simply discards and rebuilds the cache
// from the plain-file notebook truth.
const (
	cacheApplicationID = 0x494e4343
	cacheSchemaVersion = 2
)

var errCacheRebuild = errors.New("storage: cache schema mismatch")

const cacheSchemaDDL = `
CREATE TABLE files (
	page_key  INTEGER PRIMARY KEY,
	rel_path  TEXT    NOT NULL UNIQUE,
	format    INTEGER NOT NULL,
	mtime_ns  INTEGER NOT NULL,
	size      INTEGER NOT NULL,
	sha256    BLOB    NOT NULL,
	created   INTEGER NOT NULL,
	updated   INTEGER NOT NULL,
	viewed    INTEGER,
	meta_only INTEGER NOT NULL DEFAULT 0,
	is_stub   INTEGER NOT NULL DEFAULT 0,
	seed      INTEGER NOT NULL DEFAULT 0,
	doc_id    TEXT    NOT NULL DEFAULT '',
	dev_id    INTEGER NOT NULL DEFAULT 0,
	file_id   INTEGER NOT NULL DEFAULT 0
) STRICT;

CREATE TABLE summaries (
	page_key   INTEGER PRIMARY KEY,
	title      TEXT    NOT NULL DEFAULT '',
	excerpt    TEXT    NOT NULL DEFAULT '',
	words      INTEGER NOT NULL DEFAULT 0,
	tags       TEXT    NOT NULL DEFAULT '[]',
	open_tasks INTEGER NOT NULL DEFAULT 0,
	done_tasks INTEGER NOT NULL DEFAULT 0,
	picture    TEXT    NOT NULL DEFAULT '',
	media_refs TEXT    NOT NULL DEFAULT '[]'
) STRICT;

CREATE TABLE tasks (
	page_key INTEGER NOT NULL,
	anchor   TEXT    NOT NULL,
	text     TEXT    NOT NULL,
	done     INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (page_key, anchor)
) STRICT, WITHOUT ROWID;

CREATE TABLE media_meta (
	hash   TEXT    PRIMARY KEY,
	type   TEXT    NOT NULL,
	width  INTEGER NOT NULL,
	height INTEGER NOT NULL,
	bytes  INTEGER NOT NULL,
	name   TEXT    NOT NULL DEFAULT '',
	added  INTEGER NOT NULL
) STRICT, WITHOUT ROWID;

CREATE TABLE layout (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
) STRICT;

CREATE TABLE days (
	day   TEXT    PRIMARY KEY,
	words INTEGER NOT NULL
) STRICT, WITHOUT ROWID;

CREATE TABLE wal_drafts (
	page_key INTEGER PRIMARY KEY,
	rel_path TEXT    NOT NULL,
	format   INTEGER NOT NULL,
	bytes    BLOB    NOT NULL,
	updated  INTEGER NOT NULL
) STRICT;
`

// initCacheSchema initializes a brand-new .nosync/cache.sqlite or verifies an
// existing one matches cacheSchemaVersion. Any version mismatch or foreign DB
// returns errCacheRebuild so Open discards and recreates the cache cleanly.
func initCacheSchema(ctx context.Context, db *sql.DB) (created bool, err error) {
	var identity, version int64
	if err := db.QueryRowContext(ctx, `PRAGMA application_id`).Scan(&identity); err != nil {
		return false, err
	}
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return false, err
	}
	if identity == cacheApplicationID && version == cacheSchemaVersion {
		return false, nil
	}
	var tables int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema`).Scan(&tables); err != nil {
		return false, err
	}
	if identity != 0 || tables != 0 {
		return false, errCacheRebuild
	}
	if _, err := db.ExecContext(ctx, `PRAGMA auto_vacuum = INCREMENTAL`); err != nil {
		return false, err
	}
	if _, err := db.ExecContext(ctx, fmt.Sprintf(`PRAGMA application_id = %d`, cacheApplicationID)); err != nil {
		return false, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, cacheSchemaDDL); err != nil {
		return false, fmt.Errorf("storage: init cache schema: %w", err)
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, cacheSchemaVersion)); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
