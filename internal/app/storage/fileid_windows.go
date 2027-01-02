//go:build windows

package storage

import (
	"io/fs"

	"golang.org/x/sys/windows"
)

// fileID is a machine-local filesystem identity (device + inode on Unix,
// volume serial + NTFS/ReFS file index on Windows). Stored strictly inside
// .nosync/cache.sqlite as Tier 3 fallback for offline rename detection.
type fileID struct {
	dev uint64
	ino uint64
}

func (id fileID) valid() bool { return id.ino != 0 }

// fileIDFromInfo returns zero on Windows so warm directory scans do not open
// unchanged files; callers resolve fileIDForPath lazily for added/saved files.
func fileIDFromInfo(_ string, _ fs.FileInfo) fileID {
	return fileID{}
}

func fileIDForPath(path string) fileID {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return fileID{}
	}
	h, err := windows.CreateFile(
		p,
		windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		return fileID{}
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return fileID{}
	}
	return fileID{
		dev: uint64(info.VolumeSerialNumber),
		ino: uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow),
	}
}
