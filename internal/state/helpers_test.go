package state

import (
	"bytes"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

var (
	errSimulatedOpen  = errors.New("simulated open failure")
	errSimulatedStat  = errors.New("simulated stat failure")
	errSimulatedClose = errors.New("simulated close failure")
)

type specialStateFile struct {
	plant func(t *testing.T, path string) error
	name  string
}

func specialStateFiles() []specialStateFile {
	return []specialStateFile{
		{name: "fifo", plant: createFifo},
		{name: "symlink to a file inside the directory", plant: plantInsideSymlink},
		{name: "dangling symlink", plant: plantDanglingSymlink},
		{name: "symlink outside the directory", plant: plantOutsideSymlink},
		{name: "directory", plant: func(_ *testing.T, path string) error { return os.Mkdir(path, 0o700) }},
	}
}

func createFifo(_ *testing.T, path string) error {
	return syscall.Mkfifo(path, fileMode)
}

func plantInsideSymlink(t *testing.T, path string) error {
	t.Helper()

	target := filepath.Join(filepath.Dir(path), "other.json")
	if err := os.WriteFile(target, []byte(`{"cursor":"other"}`), fileMode); err != nil {
		return err
	}
	return os.Symlink(filepath.Base(target), path)
}

func plantDanglingSymlink(_ *testing.T, path string) error {
	return os.Symlink("missing.json", path)
}

func plantOutsideSymlink(t *testing.T, path string) error {
	t.Helper()

	target := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(target, []byte(`{"cursor":"outside"}`), fileMode); err != nil {
		return err
	}
	return os.Symlink(target, path)
}

func symlinkedStateDirectory(t *testing.T) (link, target string) {
	t.Helper()

	base := t.TempDir()
	target = filepath.Join(base, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatalf("create directory behind the symlink: %v", err)
	}
	link = filepath.Join(base, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("create directory symlink: %v", err)
	}
	return link, target
}

func shortStateDirectory(t *testing.T) string {
	t.Helper()

	dir, err := os.MkdirTemp("", "sys-monitor-state")
	if err != nil {
		t.Fatalf("create the state directory: %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove the state directory: %v", err)
		}
	})
	return dir
}

func listenOnStateSocket(t *testing.T, path string) {
	t.Helper()

	var config net.ListenConfig
	listener, err := config.Listen(t.Context(), "unix", filepath.Clean(path))
	if err != nil {
		t.Fatalf("listen on the state socket: %v", err)
	}
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Errorf("close the state socket: %v", err)
		}
	})
}

func useRecordedLog(t *testing.T) *bytes.Buffer {
	t.Helper()

	logs := &bytes.Buffer{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() {
		slog.SetDefault(previous)
	})
	return logs
}

func swapSeam[T any](t *testing.T, seam *T, replacement T) {
	t.Helper()

	original := *seam
	*seam = replacement
	t.Cleanup(func() { *seam = original })
}

func failLstat(*os.Root, string) (fs.FileInfo, error) {
	return nil, errSimulatedStat
}

func failFileStat(*os.File) (fs.FileInfo, error) {
	return nil, errSimulatedStat
}

func failRootClose(root *os.Root) error {
	return errors.Join(root.Close(), errSimulatedClose)
}

func openStateFailure(err error) func(*os.Root, string, int, fs.FileMode) (*os.File, error) {
	return func(*os.Root, string, int, fs.FileMode) (*os.File, error) {
		return nil, err
	}
}

type stateFileStub struct {
	info   fs.FileInfo
	opened *os.File
}

func (s stateFileStub) lstat(*os.Root, string) (fs.FileInfo, error) {
	return s.info, nil
}

func (s stateFileStub) open(*os.Root, string, int, fs.FileMode) (*os.File, error) {
	return s.opened, nil
}

type closeStub struct {
	failsOn int
	calls   int
}

func (s *closeStub) close(file *os.File) error {
	s.calls++
	if s.calls == s.failsOn {
		return errors.Join(file.Close(), errSimulatedClose)
	}
	return file.Close()
}

func openStateDescriptors(t *testing.T) int {
	t.Helper()

	entries, err := os.ReadDir("/dev/fd")
	if err != nil {
		t.Fatalf("list open descriptors: %v", err)
	}
	return len(entries)
}

func openOtherStateFile(t *testing.T) *os.File {
	t.Helper()

	path := filepath.Join(t.TempDir(), "other.json")
	if err := os.WriteFile(path, []byte(`{"cursor":"other"}`), fileMode); err != nil {
		t.Fatalf("write the other state file: %v", err)
	}
	file, err := os.Open(filepath.Clean(path))
	if err != nil {
		t.Fatalf("open the other state file: %v", err)
	}
	return file
}

func openOtherFifo(t *testing.T) *os.File {
	t.Helper()

	path := filepath.Join(t.TempDir(), "other.json")
	if err := createFifo(t, path); err != nil {
		t.Fatalf("create the fifo: %v", err)
	}
	file, err := os.OpenFile(filepath.Clean(path), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatalf("open the fifo: %v", err)
	}
	return file
}

func leftoverPartFiles(t *testing.T, dir string) []string {
	t.Helper()

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read directory %q: %v", dir, err)
	}
	var names []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".sys-monitor-") {
			names = append(names, entry.Name())
		}
	}
	return names
}

func assertRefusedStateFile(t *testing.T, err error) {
	t.Helper()

	if err == nil || !strings.Contains(err.Error(), "state file must be a regular file and not a symlink") ||
		errors.Is(err, errCorruptState) || errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected a hard error that refuses the state file, got %v", err)
	}
}

func assertRefusedSymlinkedDirectory(t *testing.T, err error) {
	t.Helper()

	if err == nil || !strings.Contains(err.Error(), "must be a real directory and not a symlink") {
		t.Fatalf("expected the symlinked state directory to be refused, got %v", err)
	}
}

func assertNoEntries(t *testing.T, dir string) {
	t.Helper()

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read directory %q: %v", dir, err)
	}
	for _, entry := range entries {
		t.Errorf("unexpected entry %q in %q", entry.Name(), dir)
	}
}

func containsAll(text string, parts ...string) bool {
	for _, part := range parts {
		if !strings.Contains(text, part) {
			return false
		}
	}
	return true
}
