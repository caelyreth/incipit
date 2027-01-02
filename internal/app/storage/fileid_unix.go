//go:build unix

package storage

import (
	"io/fs"
	"os"
	"syscall"
)

// fileID is a machine-local filesystem identity (device + inode on Unix,
// volume serial + NTFS/ReFS file index on Windows). Stored strictly inside
// .nosync/cache.sqlite as Tier 3 fallback for offline rename detection.
type fileID struct {
	dev uint64
	ino uint64
}

func (id fileID) valid() bool { return id.ino != 0 }

func fileIDFromInfo(_ string, info fs.FileInfo) fileID {
	if info == nil {
		return fileID{}
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return fileID{}
	}
	return fileID{dev: uint64(st.Dev), ino: uint64(st.Ino)}
}

func fileIDForPath(path string) fileID {
	info, err := os.Stat(path)
	if err != nil {
		return fileID{}
	}
	return fileIDFromInfo(path, info)
}
