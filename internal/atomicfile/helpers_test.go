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

func failChmod(*os.File, fs.FileMode) error {
	return errSimulatedChmod
}

func failDirOpen(*os.Root, string) (*os.File, error) {
	return nil, errSimulatedOpen
}

func closeRootWithFailure(root *os.Root) error {
	return errors.Join(root.Close(), errSimulatedClose)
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
