package atomicfile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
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

func TestWriteCreatesPartOwnerOnly(t *testing.T) {
	dir := t.TempDir()
	open := &recordingOpen{}
	chmod := &recordingChmod{}
	swapSeam(t, &rootOpenFile, open.open)
	swapSeam(t, &fileChmod, chmod.chmod)

	if err := Write(dir, "state.json", []byte("body"), 0o666); err != nil {
		t.Fatalf("write: %v", err)
	}
	if len(open.calls) != 1 || open.calls[0].mode != partMode {
		t.Fatalf("expected the part file to be created with mode %04o, got %+v", partMode, open.calls)
	}
	if !slices.Equal(chmod.modes, []fs.FileMode{0o666}) {
		t.Fatalf("expected the broader mode to be applied only after the write, got %v", chmod.modes)
	}
	assertFileContent(t, dir, "state.json", "body", 0o666)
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

func TestWriteRejectsSpecialPermissionBits(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		perm fs.FileMode
	}{
		{name: "setuid", perm: 0o600 | fs.ModeSetuid},
		{name: "setgid", perm: 0o600 | fs.ModeSetgid},
		{name: "sticky", perm: 0o600 | fs.ModeSticky},
		{name: "type bit", perm: 0o600 | fs.ModeDir},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()

			err := Write(dir, "state.json", []byte("body"), tc.perm)
			if err == nil || !strings.Contains(err.Error(), "invalid file mode") {
				t.Fatalf("expected the mode %v to be rejected, got %v", tc.perm, err)
			}
			assertMissing(t, filepath.Join(dir, "state.json"))
			assertNoPartFiles(t, dir)
		})
	}
}

func TestWriteRejectsEmptyDirectory(t *testing.T) {
	work := t.TempDir()
	t.Chdir(work)

	if err := Write("", "state.json", []byte("body"), 0o600); err == nil || !strings.Contains(err.Error(), "must not be empty") {
		t.Fatalf("expected the empty directory to be rejected, got %v", err)
	}
	if _, err := OpenRoot(""); err == nil || !strings.Contains(err.Error(), "must not be empty") {
		t.Fatalf("expected OpenRoot to reject the empty directory, got %v", err)
	}
	assertMissing(t, filepath.Join(work, "state.json"))
}

func TestWriteFailsWhenDirectoryMissing(t *testing.T) {
	t.Parallel()

	missing := filepath.Join(t.TempDir(), "missing")

	err := Write(missing, "state.json", []byte("body"), 0o600)
	if err == nil || !containsAll(err.Error(), "open directory", missing) {
		t.Fatalf("expected open directory error naming %q, got %v", missing, err)
	}
}

func TestOpenRootKeepsMissingDirectoryError(t *testing.T) {
	t.Parallel()

	missing := filepath.Join(t.TempDir(), "missing")

	for _, dir := range []string{missing, missing + "/"} {
		_, err := OpenRoot(dir)
		if err == nil || !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("expected the missing directory %q to surface as absent, got %v", dir, err)
		}
	}
}

func TestWriteFailsWhenDirectoryIsRegularFile(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(file, []byte("body"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}

	err := Write(file, "state.json", []byte("body"), 0o600)
	if err == nil || !containsAll(err.Error(), "must be a real directory and not a symlink", file) {
		t.Fatalf("expected the regular file %q to be refused as a directory, got %v", file, err)
	}
}

func TestWriteRefusesSymlinkedDirectoryWithTrailingSlash(t *testing.T) {
	t.Parallel()

	link, target := symlinkedDirectory(t)

	_, err := OpenRoot(link + "/")
	assertRefusedSymlink(t, err)
	err = Write(link+"/", "state.json", []byte("body"), 0o600)
	assertRefusedSymlink(t, err)
	assertMissing(t, filepath.Join(target, "state.json"))
}

func TestOpenRootRefusesSymlinkedDirectory(t *testing.T) {
	t.Parallel()

	link, target := symlinkedDirectory(t)

	tests := []struct {
		name string
		dir  string
	}{
		{name: "plain", dir: link},
		{name: "dot component", dir: link + "/."},
		{name: "double slash", dir: link + "//"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := OpenRoot(tc.dir)
			assertRefusedSymlink(t, err)
			err = Write(tc.dir, "state.json", []byte("body"), 0o600)
			assertRefusedSymlink(t, err)
			assertMissing(t, filepath.Join(target, "state.json"))
		})
	}
}

func TestOpenRootAllowsSymlinkedAncestor(t *testing.T) {
	t.Parallel()

	link, target := symlinkedDirectory(t)
	nested := filepath.Join(target, "nested")
	if err := os.Mkdir(nested, 0o700); err != nil {
		t.Fatalf("create nested directory: %v", err)
	}

	for _, dir := range []string{filepath.Join(link, "nested"), filepath.Join(link, "nested") + "/"} {
		if err := Write(dir, "state.json", []byte("body"), 0o600); err != nil {
			t.Fatalf("expected the directory below a symlinked ancestor %q to be accepted, got %v", dir, err)
		}
		assertFileContent(t, nested, "state.json", "body", 0o600)
	}
}

func TestOpenRootDetectsDirectorySwap(t *testing.T) {
	opener := &otherRootOpener{other: t.TempDir()}
	swapSeam(t, &openRoot, opener.open)

	_, err := OpenRoot(t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "changed during open") {
		t.Fatalf("expected the directory swap between the two opens to surface, got %v", err)
	}
	if _, statErr := opener.opened.Stat("."); statErr == nil {
		t.Fatal("expected the root of the other directory to be closed")
	}
}

func TestOpenRootSurfacesFailures(t *testing.T) {
	tests := []struct {
		stub    func(t *testing.T)
		wantErr error
		name    string
		want    []string
	}{
		{
			name:    "verification open refuses a symlink",
			stub:    func(t *testing.T) { swapSeam(t, &osOpenFile, openFileWithFailure(syscall.ELOOP)) },
			wantErr: syscall.ELOOP,
			want:    []string{"must be a real directory and not a symlink"},
		},
		{
			name:    "verification open fails",
			stub:    func(t *testing.T) { swapSeam(t, &osOpenFile, openFileWithFailure(errSimulatedOpen)) },
			wantErr: errSimulatedOpen,
			want:    []string{"open directory"},
		},
		{
			name:    "verification stat fails",
			stub:    func(t *testing.T) { swapSeam(t, &fileStat, failDirStat) },
			wantErr: errSimulatedStat,
			want:    []string{"stat directory"},
		},
		{
			name:    "verification close fails",
			stub:    func(t *testing.T) { swapSeam(t, &fileClose, (&closeStub{failsOn: 1}).close) },
			wantErr: errSimulatedClose,
			want:    []string{"close directory"},
		},
		{
			name: "verification stat and close fail",
			stub: func(t *testing.T) {
				swapSeam(t, &fileStat, failDirStat)
				swapSeam(t, &fileClose, (&closeStub{failsOn: 1}).close)
			},
			wantErr: errSimulatedStat,
			want:    []string{errSimulatedStat.Error(), errSimulatedClose.Error()},
		},
		{
			name:    "root open fails",
			stub:    func(t *testing.T) { swapSeam(t, &openRoot, failRootOpen) },
			wantErr: errSimulatedOpen,
			want:    []string{"open directory"},
		},
		{
			name:    "root stat fails",
			stub:    func(t *testing.T) { swapSeam(t, &rootStat, failRootStat) },
			wantErr: errSimulatedStat,
			want:    []string{"stat directory"},
		},
		{
			name: "root stat and close fail",
			stub: func(t *testing.T) {
				swapSeam(t, &rootStat, failRootStat)
				swapSeam(t, &rootClose, closeRootWithFailure)
			},
			wantErr: errSimulatedClose,
			want:    []string{errSimulatedStat.Error(), "close directory"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.stub(t)

			_, err := OpenRoot(t.TempDir())
			if err == nil || !containsAll(err.Error(), tc.want...) || !errors.Is(err, tc.wantErr) {
				t.Fatalf("expected %v carrying %v, got %v", tc.wantErr, tc.want, err)
			}
		})
	}
}

func TestOpenRootLeavesNoDescriptors(t *testing.T) {
	link, _ := symlinkedDirectory(t)
	dir := t.TempDir()
	missing := filepath.Join(t.TempDir(), "missing")

	before := openDescriptorCount(t)
	for range 20 {
		for _, path := range []string{dir, link, missing} {
			root, err := OpenRoot(path)
			if err == nil {
				if closeErr := root.Close(); closeErr != nil {
					t.Fatalf("close root %q: %v", path, closeErr)
				}
			}
		}
		if err := Write(dir, "state.json", []byte("body"), 0o600); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	if after := openDescriptorCount(t); after != before {
		t.Fatalf("expected no descriptor leak, had %d open descriptors before and %d after", before, after)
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
	stub := &closeStub{failsOn: 2}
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
	stub := &closeStub{failsOn: 3}
	swapSeam(t, &fileClose, stub.close)

	err := Write(dir, "state.json", []byte("body"), 0o600)
	if err == nil || !containsAll(err.Error(), "sync directory:", errSimulatedClose.Error()) {
		t.Fatalf("expected the directory close failure to surface, got %v", err)
	}
	if stub.calls != 3 {
		t.Fatalf("expected the verified directory, the part file, and the synced directory to be closed, got %d closes", stub.calls)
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

func assertRefusedSymlink(t *testing.T, err error) {
	t.Helper()

	if err == nil || !strings.Contains(err.Error(), "must be a real directory and not a symlink") {
		t.Fatalf("expected the symlinked directory to be refused, got %v", err)
	}
}
