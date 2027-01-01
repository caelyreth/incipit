package storage

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

func TestAWholeCloseKeepsItsLaunchsBackup(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	openStore(t, root).Close()
	store := openStore(t, root)
	if store.launched == "" {
		t.Fatal("the launch took no backup")
	}
	launched := store.launched
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if got := (&Store{root: root}).pinned(); got != launched {
		t.Fatalf("pinned %q, want %q", got, launched)
	}

	folder := filepath.Join(root, backupDir)
	newest := time.Now().Add(time.Hour)
	for index := range 3 * (recentBackups + dailyBackups) {
		taken := newest.Add(-time.Duration(index) * 6 * time.Hour)
		name := filepath.Join(folder, backupPrefix+taken.Format(backupLayout)+backupSuffix)
		if err := os.WriteFile(name, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	old := backupPrefix + newest.Add(-400*24*time.Hour).Format(backupLayout) + backupSuffix
	if err := os.WriteFile(filepath.Join(folder, old), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, pinnedName), []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := (&Store{root: root}).prune(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(folder, old)); err != nil {
		t.Fatal("pruning let the pinned backup go:", err)
	}
}

func TestZeroByteWorkspaceMetaRecoversFromBackup(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store := openStore(t, root)
	saver := store.Autosave()
	saver.Page(1, Summary{Title: "important note"})
	if err := saver.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if !Holds(root) {
		t.Fatal("Holds = false for valid notebook")
	}

	// Simulate crash/sync truncation leaving a 0-byte workspace.toml.
	if err := os.WriteFile(WorkspaceMetaPath(root), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if !Holds(root) {
		t.Fatal("Holds = false when verified backup exists")
	}
	reopened := openStore(t, root)
	defer reopened.Close()
	if !reopened.Recovery.Repaired() || reopened.Recovery.Restored == "" {
		t.Fatalf("expected backup recovery for 0-byte workspace.toml, got %+v", reopened.Recovery)
	}
	loaded, err := reopened.Load()
	if err != nil || len(loaded.Pages) != 1 || loaded.Pages[0].Title != "important note" {
		t.Fatalf("restored pages = %+v, err = %v", loaded.Pages, err)
	}
}

func TestListBackupsSkipsNewerVersionAndRestoreBackupWorks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store := openStore(t, root)
	saver := store.Autosave()
	saver.Page(1, Summary{Title: "v1 state"})
	if err := saver.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	list, err := ListBackups(root)
	if err != nil || len(list) == 0 {
		t.Fatalf("ListBackups = %+v, %v", list, err)
	}
	// Delete the live sheet and verify RestoreBackup brings back v1 state.
	live := openStore(t, root)
	liveSaver := live.Autosave()
	liveSaver.Delete(1)
	if err := liveSaver.Close(); err != nil {
		t.Fatal(err)
	}
	if err := live.Close(); err != nil {
		t.Fatal(err)
	}

	if err := RestoreBackup(root, list[0].Path); err != nil {
		t.Fatalf("RestoreBackup: %v", err)
	}
	restored := openStore(t, root)
	defer restored.Close()
	loaded, err := restored.Load()
	if err != nil || len(loaded.Pages) != 1 || loaded.Pages[0].Title != "v1 state" {
		t.Fatalf("after RestoreBackup pages = %+v, err = %v", loaded.Pages, err)
	}
}

func TestEmptyZeroByteDirWithoutBackupsNotTreatedAsNotebook(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(WorkspaceMetaPath(root)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(WorkspaceMetaPath(root), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if Holds(root) {
		t.Fatal("Holds = true for empty 0-byte workspace.toml with no docs or backups")
	}
}

func TestListBackupsSkipsNewerWorkspaceMetaVersion(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	openStore(t, root).Close()
	store := openStore(t, root)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	// Craft an archive containing workspace.toml with version = 999.
	newerPath := filepath.Join(root, backupDir, backupPrefix+time.Now().Add(-time.Hour).Format(backupLayout)+backupSuffix)
	f, err := os.Create(newerPath)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	payload := []byte("version = 999\n")
	if err := tw.WriteHeader(&tar.Header{Name: ".incipit/workspace.toml", Mode: 0o644, Size: int64(len(payload))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatal(err)
	}
	_ = tw.Close()
	_ = gz.Close()
	_ = f.Close()

	filtered, err := ListBackups(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range filtered {
		if b.Path == newerPath {
			t.Fatalf("ListBackups returned backup with newer workspace.toml version %q", newerPath)
		}
	}
}

func TestRestoreBackupLocksMovesWithRollbackAndPreservesMedia(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := openStore(t, root)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openStore(t, root)
	list, err := ListBackups(root)
	if err != nil || len(list) == 0 {
		t.Fatalf("ListBackups = %+v, %v", list, err)
	}
	stalePartial := filepath.Join(root, backupDir, "notebook-20250101-000000.tar.gz.partial")
	if err := os.WriteFile(stalePartial, []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.backupNamed(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stalePartial); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale .partial was not cleaned: err=%v", err)
	}

	m, err := s.AddMedia(picture(t, 2, 2, 7), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := RestoreBackup(root, list[0].Path); !errors.Is(err, ErrLocked) {
		t.Fatalf("RestoreBackup while open = %v, want ErrLocked", err)
	}
	mediaFile := s.MediaFile(m)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	folder, moved, err := moveNotebookAside(root)
	if err != nil || len(moved) == 0 {
		t.Fatalf("moveNotebookAside = %q, %v, %v", folder, moved, err)
	}
	rollbackNotebookAside(root, folder, moved)
	if _, err := os.Stat(WorkspaceMetaPath(root)); err != nil {
		t.Fatalf("rollbackNotebookAside did not restore workspace.toml: %v", err)
	}
	if _, err := os.Stat(folder); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rollbackNotebookAside left empty recovery folder: %v", err)
	}

	if err := RestoreBackup(root, list[0].Path); err != nil {
		t.Fatalf("RestoreBackup failed: %v", err)
	}
	reopened := openStore(t, root)
	defer reopened.Close()
	if _, err := os.Stat(mediaFile); err != nil {
		t.Fatalf("post-backup media file was wiped immediately after RestoreBackup: %v", err)
	}
}

func TestConcurrentListBackups(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := openStore(t, root)
	saver := s.Autosave()
	saver.Page(1, Summary{Title: "seeded"})
	if err := saver.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	list0, err := ListBackups(root)
	if err != nil || len(list0) == 0 {
		t.Fatalf("initial ListBackups = %+v, %v", list0, err)
	}
	copied := filepath.Join(root, backupDir, "notebook-20261126-120000"+backupSuffix)
	if err := copyDurably(list0[0].Path, copied); err != nil {
		t.Fatal(err)
	}

	const workers = 4
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				list, err := ListBackups(root)
				if err != nil {
					errs <- err
					return
				}
				if len(list) < 2 {
					errs <- errors.New("concurrent ListBackups dropped a backup")
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestSQLiteFileDSNEscapingAndArchiveVerify(t *testing.T) {
	t.Parallel()
	cases := []struct {
		goos, path, query, want string
	}{
		{"darwin", "/tmp/a?b#c%d/backup.db", "_pragma=query_only(1)", "file:/tmp/a%3Fb%23c%25d/backup.db?_pragma=query_only(1)"},
		{"windows", `C:\Users\me\a?b#c\backup.db`, "_pragma=query_only(1)", "file:C:/Users/me/a%3Fb%23c/backup.db?_pragma=query_only(1)"},
		{"windows", `\\server\share\a?b#c\backup.db`, "_pragma=query_only(1)", "file:////server/share/a%3Fb%23c/backup.db?_pragma=query_only(1)"},
	}
	for _, tc := range cases {
		if got := sqliteFileDSNFor(tc.path, tc.query, tc.goos); got != tc.want {
			t.Errorf("sqliteFileDSNFor(%q, %q, %q) = %q, want %q", tc.path, tc.query, tc.goos, got, tc.want)
		}
	}

	root := t.TempDir()
	s := openStore(t, root)
	saver := s.Autosave()
	saver.Page(1, Summary{Title: "Special"})
	if err := saver.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	list, err := ListBackups(root)
	if err != nil || len(list) == 0 {
		t.Fatalf("ListBackups = %+v, %v", list, err)
	}
	dirName, fileName := "dir?with#special%chars", "backup?1#2%3.tar.gz"
	if runtime.GOOS == "windows" {
		dirName, fileName = "dir#with%special&chars", "backup#1%2&3.tar.gz"
	}
	specialDir := filepath.Join(t.TempDir(), dirName)
	if err := os.MkdirAll(specialDir, 0o755); err != nil {
		t.Fatal(err)
	}
	specialBak := filepath.Join(specialDir, fileName)
	if err := copyDurably(list[0].Path, specialBak); err != nil {
		t.Fatal(err)
	}
	if err := verifyBackupArchive(specialBak); err != nil {
		t.Fatalf("verifyBackupArchive on special path failed: %v", err)
	}
	unused := map[string]bool{"deadbeef": true}
	if err := keepUsedInArchive(specialBak, unused); err != nil {
		t.Fatalf("keepUsedInArchive on special path failed: %v", err)
	}
}

func TestRetryTransientReplace(t *testing.T) {
	t.Parallel()
	transient := errors.New("sharing violation")
	fatal := errors.New("invalid path")

	var sleeps []time.Duration
	attempts := 0
	err := retryTransient(func() error {
		attempts++
		if attempts < 3 {
			return transient
		}
		return nil
	}, func(e error) bool { return errors.Is(e, transient) }, func(d time.Duration) {
		sleeps = append(sleeps, d)
	})
	if err != nil || attempts != 3 || len(sleeps) != 2 || sleeps[0] != 10*time.Millisecond || sleeps[1] != 20*time.Millisecond {
		t.Fatalf("transient recovery: err=%v attempts=%d sleeps=%v", err, attempts, sleeps)
	}

	sleeps = nil
	attempts = 0
	err = retryTransient(func() error {
		attempts++
		return fatal
	}, func(e error) bool { return errors.Is(e, transient) }, func(d time.Duration) {
		sleeps = append(sleeps, d)
	})
	if !errors.Is(err, fatal) || attempts != 1 || len(sleeps) != 0 {
		t.Fatalf("fatal stop: err=%v attempts=%d sleeps=%v", err, attempts, sleeps)
	}

	sleeps = nil
	attempts = 0
	err = retryTransient(func() error {
		attempts++
		return transient
	}, func(e error) bool { return errors.Is(e, transient) }, func(d time.Duration) {
		sleeps = append(sleeps, d)
	})
	if !errors.Is(err, transient) || attempts != maxReplaceAttempts || len(sleeps) != maxReplaceAttempts-1 {
		t.Fatalf("exhausted: err=%v attempts=%d sleeps=%v", err, attempts, sleeps)
	}
}
