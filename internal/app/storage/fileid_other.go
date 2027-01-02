//go:build !unix && !windows

package storage

import "io/fs"

type fileID struct {
	dev uint64
	ino uint64
}

func (id fileID) valid() bool                      { return id.ino != 0 }
func fileIDFromInfo(_ string, _ fs.FileInfo) fileID { return fileID{} }
func fileIDForPath(_ string) fileID                 { return fileID{} }
