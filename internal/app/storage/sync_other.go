//go:build !darwin

package storage

import (
	"os"
	"path/filepath"
)

const noSyncName = ".nosync"

func keepLocal(root string) {
	dir := filepath.Join(root, noSyncName)
	if info, err := os.Stat(dir); err == nil && !info.IsDir() {
		_ = os.Remove(dir)
	}
	_ = os.MkdirAll(dir, 0o755)
}
