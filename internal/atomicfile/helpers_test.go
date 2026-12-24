package atomicfile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var (
	errSimulatedClose  = errors.New("simulated close failure")
	errSimulatedCreate = errors.New("simulated create failure")
	errSimulatedChmod  = errors.New("simulated chmod failure")
	errSimulatedSync   = errors.New("simulated sync failure")
	errSimulatedRemove = errors.New("simulated remove failure")
	errSimulatedOpen   = errors.New("simulated open failure")
	errSimulatedStat   = errors.New("simulated stat failure")
)

type openFileCall struct {
	name  string
	flags int
	mode  fs.FileMode
}

type openFileStub struct {
	err   error
	calls []openFileCall
}

func (s *openFileStub) open(_ *os.Root, name string, flags int, mode fs.FileMode) (*os.File, error) {
	s.calls = append(s.calls, openFileCall{name: name, flags: flags, mode: mode})
	return nil, s.err
}

type recordingOpen struct {
	calls []openFileCall
}

func (r *recordingOpen) open(root *os.Root, name string, flags int, mode fs.FileMode) (*os.File, error) {
	r.calls = append(r.calls, openFileCall{name: name, flags: flags, mode: mode})
	return root.OpenFile(name, flags, mode)
}

type recordingChmod struct {
	modes []fs.FileMode
}

func (r *recordingChmod) chmod(file *os.File, mode fs.FileMode) error {
	r.modes = append(r.modes, mode)
	return file.Chmod(mode)
}

type syncStub struct {
	err      error
	calls    int
	succeeds int
}

func (s *syncStub) sync(file *os.File) error {
	s.calls++
	if s.calls <= s.succeeds {
		return file.Sync()
	}
	return s.err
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

type otherRootOpener struct {
	opened *os.Root
	other  string
}

func (o *otherRootOpener) open(string) (*os.Root, error) {
	root, err := os.OpenRoot(o.other)
	o.opened = root
	return root, err
}

func failChmod(*os.File, fs.FileMode) error {
	return errSimulatedChmod
}

func failDirOpen(*os.Root, string) (*os.File, error) {
	return nil, errSimulatedOpen
}

func failDirStat(*os.File) (fs.FileInfo, error) {
	return nil, errSimulatedStat
}

func failRootOpen(string) (*os.Root, error) {
	return nil, errSimulatedOpen
}

func failRootStat(*os.Root, string) (fs.FileInfo, error) {
	return nil, errSimulatedStat
}

func closeRootWithFailure(root *os.Root) error {
	return errors.Join(root.Close(), errSimulatedClose)
}

func openFileWithFailure(err error) func(string, int, fs.FileMode) (*os.File, error) {
	return func(string, int, fs.FileMode) (*os.File, error) {
		return nil, err
	}
}

func removeWithFailure(err error) func(*os.Root, string) error {
	return func(*os.Root, string) error {
		return err
	}
}

func swapSeam[T any](t *testing.T, seam *T, replacement T) {
	t.Helper()

	original := *seam
	*seam = replacement
	t.Cleanup(func() { *seam = original })
}

func symlinkedDirectory(t *testing.T) (link, target string) {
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

func openDescriptorCount(t *testing.T) int {
	t.Helper()

	entries, err := os.ReadDir("/dev/fd")
	if err != nil {
		t.Fatalf("list open descriptors: %v", err)
	}
	return len(entries)
}

func assertFileContent(t *testing.T, dir, name, want string, mode fs.FileMode) {
	t.Helper()

	path := filepath.Join(dir, name)
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		t.Fatalf("read %q: %v", path, err)
	}
	if string(data) != want {
		t.Fatalf("expected %q to contain %q, got %q", path, want, data)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %q: %v", path, err)
	}
	if info.Mode().Perm() != mode {
		t.Fatalf("expected %q to have mode %04o, got %04o", path, mode, info.Mode().Perm())
	}
}

func assertMissing(t *testing.T, path string) {
	t.Helper()

	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected %q to stay absent, got %v", path, err)
	}
}

func assertFailedPart(t *testing.T, dir string, err error, want string) {
	t.Helper()

	if err == nil || !containsAll(err.Error(), `write "state.json"`, want) {
		t.Fatalf("expected the part write failure %q to surface, got %v", want, err)
	}
	assertMissing(t, filepath.Join(dir, "state.json"))
	assertNoPartFiles(t, dir)
}

func assertNoPartFiles(t *testing.T, dir string) {
	t.Helper()

	for _, name := range partFileNames(t, dir) {
		t.Errorf("unexpected leftover temporary file %q", name)
	}
}

func partFileNames(t *testing.T, dir string) []string {
	t.Helper()

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read directory %q: %v", dir, err)
	}

	var names []string
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, partPrefix) && strings.HasSuffix(name, partSuffix) {
			names = append(names, name)
		}
	}
	return names
}

func containsAll(text string, parts ...string) bool {
	for _, part := range parts {
		if !strings.Contains(text, part) {
			return false
		}
	}
	return true
}
