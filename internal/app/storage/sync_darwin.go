package storage

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// noSyncName is the local-only cache directory inside a notebook that iCloud
// Drive and File Provider leave unsynced while the user's plain .in/.md files
// remain freely syncable.
const noSyncName = ".nosync"

// fileProviderIgnore tells macOS File Provider to skip syncing .nosync.
const fileProviderIgnore = "com.apple.fileprovider.ignore#P"

// keepLocal ensures <root>/.nosync exists as a directory and marks it local to
// this machine on macOS. Best effort: failures never prevent opening.
func keepLocal(root string) {
	dir := filepath.Join(root, noSyncName)
	if info, err := os.Stat(dir); err == nil && !info.IsDir() {
		_ = os.Remove(dir)
	}
	_ = os.MkdirAll(dir, 0o755)
	_ = unix.Setxattr(dir, fileProviderIgnore, []byte{1}, 0)
}
