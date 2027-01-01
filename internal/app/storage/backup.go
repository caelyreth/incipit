package storage

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	backupInterval = 30 * time.Minute
	recentBackups  = 12
	dailyBackups   = 30
	pinnedName     = "pinned"

	backupPrefix = "notebook-"
	backupSuffix = ".tar.gz"
	backupLayout = "20060102-150405"
)

type backup struct {
	path  string
	taken time.Time
}

// BackupInfo describes a verified backup stored in Backups/.
type BackupInfo struct {
	Path  string
	Name  string
	Taken time.Time
	Size  int64
}

// ListBackups returns all verified plain-file notebook backups in root newest first.
func ListBackups(root string) ([]BackupInfo, error) {
	raw, err := (&Store{root: root}).backups()
	if err != nil {
		return nil, err
	}
	var out []BackupInfo
	for _, b := range raw {
		if err := verifyBackupArchive(b.path); err != nil {
			continue
		}
		info, err := os.Stat(b.path)
		if err != nil {
			continue
		}
		out = append(out, BackupInfo{
			Path:  b.path,
			Name:  filepath.Base(b.path),
			Taken: b.taken,
			Size:  info.Size(),
		})
	}
	return out, nil
}

// RestoreBackup locks root, moves existing plain notebook files and .incipit/
// aside into Recovery/, and atomically extracts backupPath. If extraction
// fails, moved files are rolled back from Recovery/.
func RestoreBackup(root, backupPath string) error {
	lock, err := acquireLock(root)
	if err != nil {
		return err
	}
	defer func() { _ = releaseLock(lock) }()

	if _, err := restoreArchiveInto(root, backupPath); err != nil {
		return err
	}
	// Mark so the immediate reopen skips purging media referenced only by
	// pre-restore files preserved in Recovery/.
	_ = os.WriteFile(restoredMarkerPath(root), nil, 0o644)
	_ = syncDir(root)
	return nil
}

func restoreArchiveInto(root, backupPath string) (string, error) {
	if err := verifyBackupArchive(backupPath); err != nil {
		return "", err
	}
	folder, moved, err := moveNotebookAside(root)
	if err != nil {
		return "", err
	}
	if err := syncDir(root); err != nil {
		rollbackNotebookAside(root, folder, moved)
		return "", err
	}
	if err := extractBackupArchive(root, backupPath); err != nil {
		rollbackNotebookAside(root, folder, moved)
		return "", err
	}
	// Remove rebuildable cache so next Open rebuilds cleanly from restored files.
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(cacheDBPath(root) + suffix)
	}
	return folder, nil
}

func isReservedTopEntry(name string) bool {
	switch name {
	case noSyncName, mediaDir, backupDir, recoveryDir, "Search Index", "search":
		return true
	}
	return false
}

func moveNotebookAside(root string) (folder string, moved []string, err error) {
	folder, err = uniqueSubdir(filepath.Join(root, recoveryDir), time.Now().Format("20060102-150405"))
	if err != nil {
		return "", nil, err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		_ = os.Remove(folder)
		return "", nil, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if isReservedTopEntry(name) {
			continue
		}
		if err := os.Rename(filepath.Join(root, name), filepath.Join(folder, name)); err != nil {
			rollbackNotebookAside(root, folder, moved)
			return "", nil, err
		}
		moved = append(moved, name)
	}
	if len(moved) == 0 {
		_ = os.Remove(folder)
		return "", nil, nil
	}
	return folder, moved, nil
}

func rollbackNotebookAside(root, folder string, moved []string) {
	if folder == "" {
		return
	}
	// Clean any partially extracted non-reserved entries before restoring.
	if entries, err := os.ReadDir(root); err == nil {
		for _, entry := range entries {
			if !isReservedTopEntry(entry.Name()) {
				_ = os.RemoveAll(filepath.Join(root, entry.Name()))
			}
		}
	}
	for i := len(moved) - 1; i >= 0; i-- {
		_ = os.Rename(filepath.Join(folder, moved[i]), filepath.Join(root, moved[i]))
	}
	_ = syncDir(root)
	_ = os.Remove(folder)
}

func uniqueSubdir(parent, base string) (string, error) {
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", err
	}
	for n := 0; ; n++ {
		name := base
		if n > 0 {
			name = fmt.Sprintf("%s-%d", base, n+1)
		}
		candidate := filepath.Join(parent, name)
		err := os.Mkdir(candidate, 0o755)
		if err == nil {
			return candidate, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
}

func (s *Store) backups() ([]backup, error) {
	entries, err := os.ReadDir(filepath.Join(s.root, backupDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var found []backup
	for _, entry := range entries {
		name := entry.Name()
		stamp, ok := strings.CutPrefix(name, backupPrefix)
		if !ok || entry.IsDir() {
			continue
		}
		stamp, ok = strings.CutSuffix(stamp, backupSuffix)
		if !ok {
			continue
		}
		taken, err := time.ParseInLocation(backupLayout, stamp, time.Local)
		if err != nil {
			continue
		}
		found = append(found, backup{path: filepath.Join(s.root, backupDir, name), taken: taken})
	}
	slices.SortFunc(found, func(left, right backup) int { return right.taken.Compare(left.taken) })
	return found, nil
}

func (s *Store) backupIfStale(ctx context.Context, now time.Time) error {
	backups, err := s.backups()
	if err != nil {
		return err
	}
	if len(backups) > 0 && now.Sub(backups[0].taken) < backupInterval {
		return nil
	}
	if name, err := s.backupNamed(ctx, now); err != nil {
		return err
	} else {
		s.launched = name
	}
	return nil
}

func (s *Store) pinBackup() error {
	if s.launched == "" {
		return nil
	}
	folder := filepath.Join(s.root, backupDir)
	partial := filepath.Join(folder, pinnedName+".partial")
	if err := os.WriteFile(partial, []byte(s.launched), 0o644); err != nil {
		return err
	}
	return completePreparedFile(filepath.Join(folder, pinnedName), partial, nil)
}

func (s *Store) pinned() string {
	data, err := os.ReadFile(filepath.Join(s.root, backupDir, pinnedName))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func (s *Store) backup(ctx context.Context, now time.Time) error {
	_, err := s.backupNamed(ctx, now)
	return err
}

func (s *Store) backupNamed(_ context.Context, now time.Time) (string, error) {
	folder := filepath.Join(s.root, backupDir)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return "", err
	}
	if entries, err := os.ReadDir(folder); err == nil {
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			name := entry.Name()
			if strings.HasPrefix(name, backupPrefix) && strings.HasSuffix(name, ".partial") {
				_ = os.Remove(filepath.Join(folder, name))
			}
		}
	}
	name, _ := uniqueBackupPath(folder, now)
	err := writePreparedFile(name, func(w io.Writer) error {
		return writeBackupArchive(s.root, w)
	}, verifyBackupArchive)
	if err != nil {
		return "", err
	}
	if err := s.prune(); err != nil {
		return "", err
	}
	return filepath.Base(name), nil
}

func uniqueBackupPath(folder string, now time.Time) (string, time.Time) {
	t := now
	for range 60 {
		candidate := filepath.Join(folder, backupPrefix+t.Format(backupLayout)+backupSuffix)
		if _, err := os.Stat(candidate); errors.Is(err, os.ErrNotExist) {
			return candidate, t
		}
		t = t.Add(time.Second)
	}
	return filepath.Join(folder, backupPrefix+t.Format(backupLayout)+backupSuffix), t
}

func (s *Store) prune() error {
	backups, err := s.backups()
	if err != nil {
		return err
	}
	pinned := s.pinned()
	days := map[string]bool{}
	for index, backup := range backups {
		day := backup.taken.Format("20060102")
		keep := index < recentBackups || (!days[day] && len(days) < dailyBackups) || filepath.Base(backup.path) == pinned
		days[day] = true
		if !keep {
			if err := os.Remove(backup.path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

// writeBackupArchive packs all plain-file notebook truth (.in, .md, folders,
// .trash/, .incipit/workspace.toml, .incipit/settings.json) into a tar.gz stream.
func writeBackupArchive(root string, w io.Writer) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == root {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		slash := filepath.ToSlash(rel)
		top := slash
		if i := strings.IndexByte(top, '/'); i >= 0 {
			top = top[:i]
		}
		if isReservedTopEntry(top) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") && d.Name() != workspaceMetaDir && d.Name() != trashDir {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			hdr := &tar.Header{
				Name:     slash + "/",
				Mode:     0o755,
				Typeflag: tar.TypeDir,
				ModTime:  info.ModTime(),
			}
			return tw.WriteHeader(hdr)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		// Include .in/.md documents and .incipit metadata files.
		_, isDoc := DetectFormat(path)
		isMeta := top == workspaceMetaDir
		if !isDoc && !isMeta {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		hdr := &tar.Header{
			Name:     slash,
			Mode:     int64(info.Mode().Perm()),
			Size:     int64(len(data)),
			Typeflag: tar.TypeReg,
			ModTime:  info.ModTime(),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if len(data) > 0 {
			if _, err := tw.Write(data); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		_ = tw.Close()
		_ = gz.Close()
		return err
	}
	if err := tw.Close(); err != nil {
		_ = gz.Close()
		return err
	}
	return gz.Close()
}

func verifyBackupArchive(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrForeign, err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%w: %v", ErrForeign, err)
		}
		clean := filepath.Clean(hdr.Name)
		if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
			return fmt.Errorf("%w: invalid archive path %q", ErrForeign, hdr.Name)
		}
		if hdr.Name == workspaceMetaDir+"/"+workspaceMetaFile {
			data, rerr := io.ReadAll(tr)
			if rerr != nil {
				return rerr
			}
			if _, uerr := UnmarshalWorkspaceMeta(data); uerr != nil {
				return uerr
			}
			continue
		}
		if _, err := io.Copy(io.Discard, tr); err != nil {
			return err
		}
	}
}

func extractBackupArchive(root, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		clean := filepath.Clean(hdr.Name)
		if clean == "." || strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
			continue
		}
		target := filepath.Join(root, filepath.FromSlash(clean))
		if hdr.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			return err
		}
		if err := writePreparedFile(target, func(w io.Writer) error {
			if len(data) == 0 {
				return nil
			}
			_, werr := w.Write(data)
			return werr
		}, nil); err != nil {
			return err
		}
		if !hdr.ModTime.IsZero() {
			_ = os.Chtimes(target, hdr.ModTime, hdr.ModTime)
		}
	}
}
