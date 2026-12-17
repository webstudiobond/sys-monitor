package atomicfile

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestWriteCreatesAndReplacesFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	if err := Write(dir, "state.json", []byte("first"), 0o600); err != nil {
		t.Fatalf("first write: %v", err)
	}
	assertFileContent(t, dir, "state.json", "first", 0o600)

	if err := Write(dir, "state.json", []byte("second"), 0o600); err != nil {
		t.Fatalf("second write: %v", err)
	}
	assertFileContent(t, dir, "state.json", "second", 0o600)
	assertNoPartFiles(t, dir)
}

func TestWriteAppliesRequestedPermissions(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	if err := Write(dir, "report.txt", []byte("body"), 0o400); err != nil {
		t.Fatalf("write: %v", err)
	}
	assertFileContent(t, dir, "report.txt", "body", 0o400)
}

func TestWriteRejectsInvalidNames(t *testing.T) {
	t.Parallel()

	cases := []struct {
		label   string
		invalid string
	}{
		{label: "empty", invalid: ""},
		{label: "current directory", invalid: "."},
		{label: "parent directory", invalid: ".."},
		{label: "nested path", invalid: "nested/name"},
		{label: "backslash", invalid: `back\slash`},
		{label: "null byte", invalid: "nul\x00byte"},
	}

	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()

			err := Write(dir, tc.invalid, []byte("body"), 0o600)
			if err == nil || !strings.Contains(err.Error(), "invalid target filename") {
				t.Fatalf("expected invalid filename error for %q, got %v", tc.invalid, err)
			}
			assertNoPartFiles(t, dir)
		})
	}
}

func TestWriteFailsWhenDirectoryMissing(t *testing.T) {
	t.Parallel()

	missing := filepath.Join(t.TempDir(), "missing")

	err := Write(missing, "state.json", []byte("body"), 0o600)
	if err == nil || !containsAll(err.Error(), "open directory", missing) {
		t.Fatalf("expected open directory error naming %q, got %v", missing, err)
	}
}

func TestWriteFailsWhenDirectoryIsRegularFile(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(file, []byte("body"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}

	err := Write(file, "state.json", []byte("body"), 0o600)
	if err == nil || !containsAll(err.Error(), "open directory", file) {
		t.Fatalf("expected open directory error naming %q, got %v", file, err)
	}
}

func TestWriteFailsWhenPartCannotBeCreated(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		wantErr  string
		attempts int
	}{
		{name: "creation error", err: errSimulatedCreate, wantErr: `create temporary file "`, attempts: 1},
		{name: "exhausted names", err: fmt.Errorf("already exists: %w", fs.ErrExist), wantErr: "unique name attempts exhausted", attempts: maxCreateTries},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			stub := &openFileStub{err: tc.err}
			swapSeam(t, &rootOpenFile, stub.open)

			err := Write(dir, "state.json", []byte("body"), 0o600)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected %q, got %v", tc.wantErr, err)
			}
			if len(stub.calls) != tc.attempts {
				t.Fatalf("expected %d creation attempts, got %d", tc.attempts, len(stub.calls))
			}

			seen := make(map[string]struct{}, len(stub.calls))
			for _, call := range stub.calls {
				if call.flags != os.O_CREATE|os.O_WRONLY|os.O_EXCL || call.mode != 0o600 {
					t.Fatalf("expected an exclusive part file with mode 0600, got flags=%#o mode=%04o", call.flags, call.mode)
				}
				if !strings.HasPrefix(call.name, partPrefix) || !strings.HasSuffix(call.name, partSuffix) {
					t.Fatalf("expected a generated part name, got %q", call.name)
				}
				seen[call.name] = struct{}{}
			}
			if len(seen) != len(stub.calls) {
				t.Fatalf("expected a fresh candidate on every attempt, got %d unique names in %d calls", len(seen), len(stub.calls))
			}
			assertMissing(t, filepath.Join(dir, "state.json"))
			assertNoPartFiles(t, dir)
		})
	}
}

func TestWriteCleansUpPartWhenCloseFails(t *testing.T) {
	dir := t.TempDir()
	stub := &closeStub{failsOn: 1}
	swapSeam(t, &fileClose, stub.close)

	err := Write(dir, "state.json", []byte("body"), 0o600)
	assertFailedPart(t, dir, err, errSimulatedClose.Error())
}

func TestWriteCleansUpPartWhenChmodFails(t *testing.T) {
	dir := t.TempDir()
	swapSeam(t, &fileChmod, failChmod)

	err := Write(dir, "state.json", []byte("body"), 0o600)
	assertFailedPart(t, dir, err, "chmod: "+errSimulatedChmod.Error())
}

func TestWriteCleansUpPartWhenSyncFails(t *testing.T) {
	dir := t.TempDir()
	stub := &syncStub{err: errSimulatedSync}
	swapSeam(t, &fileSync, stub.sync)

	err := Write(dir, "state.json", []byte("body"), 0o600)
	assertFailedPart(t, dir, err, "sync: "+errSimulatedSync.Error())
}

func TestWriteCleansUpPartWhenTargetIsDirectory(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "target"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	err := Write(dir, "target", []byte("body"), 0o600)
	if err == nil || !strings.Contains(err.Error(), "rename") {
		t.Fatalf("expected rename error, got %v", err)
	}
	assertNoPartFiles(t, dir)
}

func TestWriteJoinsPartRemovalFailure(t *testing.T) {
	dir := t.TempDir()
	stub := &syncStub{err: errSimulatedSync}
	swapSeam(t, &fileSync, stub.sync)
	swapSeam(t, &rootRemove, removeWithFailure(errSimulatedRemove))

	err := Write(dir, "state.json", []byte("body"), 0o600)
	if err == nil || !containsAll(err.Error(), "sync: "+errSimulatedSync.Error(), "remove temporary file", errSimulatedRemove.Error()) {
		t.Fatalf("expected the write and removal failures to surface, got %v", err)
	}
	assertMissing(t, filepath.Join(dir, "state.json"))
}

func TestWriteKeepsOriginalFailureWhenPartAlreadyGone(t *testing.T) {
	dir := t.TempDir()
	stub := &syncStub{err: errSimulatedSync}
	swapSeam(t, &fileSync, stub.sync)
	swapSeam(t, &rootRemove, removeWithFailure(fs.ErrNotExist))

	err := Write(dir, "state.json", []byte("body"), 0o600)
	if want := `write "state.json": sync: ` + errSimulatedSync.Error(); err == nil || err.Error() != want {
		t.Fatalf("expected only the write failure %q, got %v", want, err)
	}
	assertMissing(t, filepath.Join(dir, "state.json"))
}

func TestWriteReportsDirectoryOpenFailure(t *testing.T) {
	dir := t.TempDir()
	swapSeam(t, &rootOpen, failDirOpen)

	err := Write(dir, "state.json", []byte("body"), 0o600)
	if err == nil || !containsAll(err.Error(), "open directory for sync:", errSimulatedOpen.Error()) {
		t.Fatalf("expected the directory open failure to surface, got %v", err)
	}
	assertFileContent(t, dir, "state.json", "body", 0o600)
	assertNoPartFiles(t, dir)
}

func TestWriteReportsDirectorySyncFailure(t *testing.T) {
	dir := t.TempDir()
	stub := &syncStub{err: errSimulatedSync, succeeds: 1}
	swapSeam(t, &fileSync, stub.sync)

	err := Write(dir, "state.json", []byte("body"), 0o600)
	if err == nil || !containsAll(err.Error(), "sync directory:", errSimulatedSync.Error()) {
		t.Fatalf("expected the directory sync failure to surface, got %v", err)
	}
	assertFileContent(t, dir, "state.json", "body", 0o600)
	assertNoPartFiles(t, dir)
}

func TestWriteToleratesUnsupportedDirectorySync(t *testing.T) {
	for _, unsupported := range []error{syscall.EINVAL, syscall.ENOTSUP, syscall.EOPNOTSUPP, syscall.ENOSYS} {
		t.Run(unsupported.Error(), func(t *testing.T) {
			dir := t.TempDir()
			stub := &syncStub{succeeds: 1, err: fmt.Errorf("fsync: %w", unsupported)}
			swapSeam(t, &fileSync, stub.sync)

			if err := Write(dir, "state.json", []byte("body"), 0o600); err != nil {
				t.Fatalf("expected an unsupported directory sync to be tolerated, got %v", err)
			}
			if stub.calls != 2 {
				t.Fatalf("expected the part file and the directory to be synced, got %d syncs", stub.calls)
			}
			assertFileContent(t, dir, "state.json", "body", 0o600)
			assertNoPartFiles(t, dir)
		})
	}
}

func TestWriteReportsDirectoryCloseFailure(t *testing.T) {
	dir := t.TempDir()
	stub := &closeStub{failsOn: 2}
	swapSeam(t, &fileClose, stub.close)

	err := Write(dir, "state.json", []byte("body"), 0o600)
	if err == nil || !containsAll(err.Error(), "sync directory:", errSimulatedClose.Error()) {
		t.Fatalf("expected the directory close failure to surface, got %v", err)
	}
	if stub.calls != 2 {
		t.Fatalf("expected the part file and the directory to be closed, got %d closes", stub.calls)
	}
	assertFileContent(t, dir, "state.json", "body", 0o600)
	assertNoPartFiles(t, dir)
}

func TestWriteReportsRootCloseFailure(t *testing.T) {
	dir := t.TempDir()
	swapSeam(t, &rootClose, closeRootWithFailure)

	err := Write(dir, "state.json", []byte("body"), 0o600)
	if err == nil || !containsAll(err.Error(), `close directory "`, dir, errSimulatedClose.Error()) {
		t.Fatalf("expected the directory close failure to surface, got %v", err)
	}
	assertFileContent(t, dir, "state.json", "body", 0o600)
	assertNoPartFiles(t, dir)
}
