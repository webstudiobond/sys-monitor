package config

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestReadTrustedFileFromDirChecksModeAndType(t *testing.T) {
	t.Parallel()

	cases := []struct {
		prepare func(t *testing.T, path string)
		name    string
		errText string
		mode    fs.FileMode
	}{
		{name: "owner read only", mode: 0o400},
		{name: "owner read write", mode: 0o600, errText: "0600"},
		{name: "group can read", mode: 0o440, errText: "0440"},
		{name: "everyone can read", mode: 0o444, errText: "0444"},
		{name: "symlinked file", prepare: prepareSymlinkedConfigFile, errText: "must not be a symlink"},
		{name: "relative symlinked file", prepare: prepareRelativeSymlinkedConfigFile, errText: "must not be a symlink"},
		{name: "directory", prepare: prepareConfigDir, errText: "must be a regular file"},
		{name: "named pipe", prepare: prepareConfigFIFO, errText: "must be a regular file"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := newConfigDir(t)
			path := filepath.Join(dir, "config.json")
			if tc.prepare != nil {
				tc.prepare(t, path)
			} else {
				writeTestFile(t, path, "trusted body")
				chmodConfigEntry(t, path, tc.mode)
			}

			data, err := readTrustedFileFromDir(dir, "config.json")
			if tc.errText != "" {
				assertTrustedPathError(t, err, path, tc.errText)
				return
			}
			if err != nil {
				t.Fatalf("unexpected error reading %q: %v", path, err)
			}
			if string(data) != "trusted body" {
				t.Fatalf("expected the file content to be returned, got %q", data)
			}
		})
	}
}

func TestReadTrustedFileFromDirEnforcesSizeLimit(t *testing.T) {
	t.Parallel()

	exactDir := newConfigDir(t)
	exactPath := filepath.Join(exactDir, "config.json")
	exactBody := strings.Repeat("a", int(maxConfigSize))
	writeTestFile(t, exactPath, exactBody)
	chmodConfigEntry(t, exactPath, 0o400)

	data, err := readTrustedFileFromDir(exactDir, "config.json")
	if err != nil || !bytes.Equal(data, []byte(exactBody)) {
		t.Fatalf("expected config of exact limit to succeed, got %d bytes, %v", len(data), err)
	}

	overDir := newConfigDir(t)
	overPath := filepath.Join(overDir, "config.json")
	writeTestFile(t, overPath, strings.Repeat("b", int(maxConfigSize)+1))
	chmodConfigEntry(t, overPath, 0o400)

	_, err = readTrustedFileFromDir(overDir, "config.json")
	assertTrustedPathError(t, err, overPath, "exceeds maximum size")
}

func TestOpenTrustedDirChecksModeAndType(t *testing.T) {
	t.Parallel()

	cases := []struct {
		prepare func(t *testing.T, path string)
		name    string
		errText string
		mode    fs.FileMode
	}{
		{name: "owner only", mode: 0o700},
		{name: "owner read execute", mode: 0o500, errText: "0500"},
		{name: "group can list", mode: 0o750, errText: "0750"},
		{name: "everyone can list", mode: 0o755, errText: "0755"},
		{name: "others can traverse", mode: 0o701, errText: "0701"},
		{name: "symlinked directory", prepare: prepareSymlinkedConfigDir, errText: "not a symlink"},
		{name: "regular file", prepare: prepareRegularConfigEntry, errText: "real directory"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "conf.d")
			if tc.prepare != nil {
				tc.prepare(t, path)
			} else {
				prepareConfigDir(t, path)
				chmodConfigEntry(t, path, tc.mode)
			}

			dirFile, root, err := openTrustedDir(path)
			if dirFile != nil {
				t.Cleanup(func() {
					if closeErr := dirFile.Close(); closeErr != nil {
						t.Errorf("close dir %q: %v", path, closeErr)
					}
				})
			}
			if root != nil {
				t.Cleanup(func() {
					if closeErr := root.Close(); closeErr != nil {
						t.Errorf("close root %q: %v", path, closeErr)
					}
				})
			}
			if tc.errText != "" {
				assertTrustedPathError(t, err, path, tc.errText)
				return
			}
			if err != nil {
				t.Fatalf("unexpected error verifying %q: %v", path, err)
			}
		})
	}
}

func TestOpenTrustedDirDetectsDirectorySwap(t *testing.T) {
	dirA := newConfigDir(t)
	dirB := newConfigDir(t)
	writeTestFile(t, filepath.Join(dirB, "config.json"), "{}")
	chmodConfigEntry(t, filepath.Join(dirB, "config.json"), 0o400)

	originalOpenRoot := openRoot
	openRoot = func(string) (*os.Root, error) {
		return originalOpenRoot(dirB)
	}
	t.Cleanup(func() { openRoot = originalOpenRoot })

	_, err := readTrustedFileFromDir(dirA, "config.json")
	assertTrustedPathError(t, err, dirA, "changed during load")
}

func TestReadTrustedFileFromDirDetectsFileSwap(t *testing.T) {
	dir := newConfigDir(t)
	cfgPath := filepath.Join(dir, "config.json")
	otherPath := filepath.Join(dir, "other.json")
	writeTestFile(t, cfgPath, "{}")
	writeTestFile(t, otherPath, "{}")
	chmodConfigEntry(t, cfgPath, 0o400)
	chmodConfigEntry(t, otherPath, 0o400)

	originalRootOpenFile := rootOpenFile
	rootOpenFile = func(root *os.Root, _ string, flag int, perm fs.FileMode) (*os.File, error) {
		return originalRootOpenFile(root, "other.json", flag, perm)
	}
	t.Cleanup(func() { rootOpenFile = originalRootOpenFile })

	_, err := readTrustedFileFromDir(dir, "config.json")
	assertTrustedPathError(t, err, cfgPath, "changed during load")
}

func TestTrustedPathsReportMissingEntries(t *testing.T) {
	t.Parallel()

	missing := filepath.Join(t.TempDir(), "missing")
	_, _, dirErr := openTrustedDir(missing)
	assertTrustedPathError(t, dirErr, missing, "open config directory")

	dir := newConfigDir(t)
	missingFile := filepath.Join(dir, "missing.json")
	_, fileErr := readTrustedFileFromDir(dir, "missing.json")
	assertTrustedPathError(t, fileErr, missingFile, "stat config file")
}

func TestTrustedPathsRequireExactOwner(t *testing.T) {
	cases := []struct {
		owner   func() fileOwner
		statSys func(fs.FileInfo) (*syscall.Stat_t, bool)
		name    string
		errText string
	}{
		{name: "foreign uid", owner: foreignUIDOwner},
		{name: "foreign gid", owner: foreignGIDOwner},
		{name: "negative owner", owner: negativeOwner},
		{name: "missing ownership metadata", statSys: missingStatSys, errText: "missing ownership metadata"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rootDir := t.TempDir()
			chmodConfigEntry(t, rootDir, 0o700)
			confDir := filepath.Join(rootDir, "conf.d")
			cfgPath := filepath.Join(rootDir, "config.json")
			prepareConfigDir(t, confDir)
			writeTestFile(t, cfgPath, "{}")
			chmodConfigEntry(t, cfgPath, 0o400)

			wantText := tc.errText
			origOwner, origStatSys := requiredOwner, statSysFn
			t.Cleanup(func() { requiredOwner, statSysFn = origOwner, origStatSys })
			if tc.owner != nil {
				requiredOwner = tc.owner
				wantText = fmt.Sprintf("expected uid %d gid %d", tc.owner().uid, tc.owner().gid)
			}
			if tc.statSys != nil {
				statSysFn = tc.statSys
			}

			_, _, dirErr := openTrustedDir(confDir)
			assertTrustedPathError(t, dirErr, confDir, wantText)

			_, fileErr := readTrustedFileFromDir(rootDir, "config.json")
			assertTrustedPathError(t, fileErr, rootDir, wantText)
		})
	}
}

func TestReadTrustedFilePropagatesStatFailure(t *testing.T) {
	original := fileStat
	fileStat = failingFileStat
	t.Cleanup(func() { fileStat = original })

	dir := newConfigDir(t)
	writeTestFile(t, filepath.Join(dir, "config.json"), "{}")

	_, err := readTrustedFileFromDir(dir, "config.json")
	assertTrustedPathError(t, err, dir, "stat config directory")
}

func TestDefaultFileStat(t *testing.T) {
	t.Parallel()

	content := "stat probe body"
	path := filepath.Join(t.TempDir(), "config.json")
	writeTestFile(t, path, content)

	openFile, err := os.Open(filepath.Clean(path))
	if err != nil {
		t.Fatalf("open %q: %v", path, err)
	}

	info, statErr := defaultFileStat(openFile)
	if statErr != nil || info == nil || !info.Mode().IsRegular() || info.Size() != int64(len(content)) {
		t.Fatalf("expected regular file info, got %+v, %v", info, statErr)
	}

	if closeErr := openFile.Close(); closeErr != nil {
		t.Fatalf("close %q: %v", path, closeErr)
	}

	_, closedErr := defaultFileStat(openFile)
	if !errors.Is(closedErr, os.ErrClosed) {
		t.Fatalf("expected closed file error, got %v", closedErr)
	}
}

func TestReadTrustedFileFromDirPropagatesFileFailures(t *testing.T) {
	dir := newConfigDir(t)
	path := filepath.Join(dir, "config.json")
	writeTestFile(t, path, "{}")

	cases := []struct {
		open     func(*os.Root, string, int, fs.FileMode) (*os.File, error)
		stat     func(*os.File) (fs.FileInfo, error)
		name     string
		wantText []string
	}{
		{name: "open failure", open: failingRootOpenFile, wantText: []string{"open config file", "simulated open failure"}},
		{name: "read failure", open: writeOnlyRootOpenFile, stat: ownerOnlyFileStat, wantText: []string{"read config file"}},
		{name: "close failure joins the primary error", open: closedRootOpenFile, wantText: []string{"stat config file", "close config file"}},
		{name: "symlink swapped in before open", open: symlinkedRootOpenFile, wantText: []string{"simulated symlink swap"}},
		{name: "opened file is not regular", open: defaultRootOpenFile, stat: irregularFileStat, wantText: []string{"regular file"}},
	}

	origOpen, origStat := rootOpenFile, fileStat
	t.Cleanup(func() { rootOpenFile, fileStat = origOpen, origStat })

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rootOpenFile, fileStat = tc.open, origStat
			if tc.stat != nil {
				fileStat = tc.stat
			}

			data, err := readTrustedFileFromDir(dir, "config.json")
			if data != nil || err == nil {
				t.Fatalf("expected no data and an error, got %q, %v", data, err)
			}
			for _, want := range tc.wantText {
				assertTrustedPathError(t, err, path, want)
			}
		})
	}
}

func TestDefaultRootOpenFileWrapsOpenFailure(t *testing.T) {
	t.Parallel()

	root := openTestRoot(t, t.TempDir())

	_, err := defaultRootOpenFile(root, "missing.json", os.O_RDONLY, 0)
	assertTrustedPathError(t, err, "missing.json", "open inside root")
}

func TestOpenTrustedDirPropagatesRootFailures(t *testing.T) {
	untrusted := filepath.Join(t.TempDir(), "untrusted.d")
	prepareConfigDir(t, untrusted)
	chmodConfigEntry(t, untrusted, 0o755)

	cases := []struct {
		openRoot func(string) (*os.Root, error)
		name     string
		errText  string
	}{
		{name: "root cannot be opened", openRoot: failingOpenRoot, errText: "open config directory root"},
		{name: "root cannot be inspected", openRoot: closedOpenRoot, errText: "stat config directory root"},
		{name: "swapped root is untrusted", openRoot: rootOfTarget(untrusted), errText: "has mode 0755, expected 0700"},
	}

	original := openRoot
	t.Cleanup(func() { openRoot = original })
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			openRoot = tc.openRoot
			dir := newConfigDir(t)

			_, _, err := openTrustedDir(dir)
			assertTrustedPathError(t, err, dir, tc.errText)
		})
	}
}

func TestCloseOnErrorJoinsCloseFailure(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	cause := errors.New("simulated directory failure")

	err := closeOnError(closedDirFile(t, dir), dir, cause)
	if !errors.Is(err, cause) || !errors.Is(err, os.ErrClosed) {
		t.Fatalf("expected the failure and the close error to be joined, got %v", err)
	}
}

func TestOpenVerifiedRootFileRequiresOwnershipMetadata(t *testing.T) {
	original := statSysFn
	statSysFn = missingStatSys
	t.Cleanup(func() { statSysFn = original })

	dir := writeTrustedConfig(t, "{}")
	root := openTestRoot(t, dir)

	_, _, fileErr := openVerifiedRootFile(root, "config.json", filepath.Join(dir, "config.json"))
	assertTrustedPathError(t, fileErr, dir, "missing ownership metadata")
}

func TestReadTrustedFileSurfacesDirectoryCloseFailure(t *testing.T) {
	dir := writeTrustedConfig(t, "{}")

	closer := &handleCloser{open: osOpenFile}
	originalOpen, originalOpenFile := osOpenFile, rootOpenFile
	t.Cleanup(func() { osOpenFile, rootOpenFile = originalOpen, originalOpenFile })
	osOpenFile, rootOpenFile = closer.openFile, closer.openRootFile

	data, err := readTrustedFileFromDir(dir, "config.json")
	if string(data) != "{}" || err == nil || !strings.Contains(err.Error(), "close config directory") {
		t.Fatalf("expected the config and the directory close failure, got %q, %v", data, err)
	}
}

func TestVerifyTrustedOwnerRejectsSpecialBits(t *testing.T) {
	dir := writeTrustedConfig(t, "{}")
	path := filepath.Join(dir, "config.json")
	origStat := fileStat
	t.Cleanup(func() { fileStat = origStat })

	cases := []struct {
		name string
		bits fs.FileMode
	}{
		{name: "setuid", bits: fs.ModeSetuid},
		{name: "setgid", bits: fs.ModeSetgid},
		{name: "sticky", bits: fs.ModeSticky},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fileStat = specialBitsFileStat(tc.bits)
			_, fileErr := readTrustedFileFromDir(dir, "config.json")
			assertTrustedPathError(t, fileErr, dir, "must not have special permission bits")

			_, _, dirErr := openTrustedDir(dir)
			assertTrustedPathError(t, dirErr, dir, "must not have special permission bits")
		})
	}
	fileStat = origStat

	chmodConfigEntry(t, path, 0o400|fs.ModeSticky)
	_, err := readTrustedFileFromDir(dir, "config.json")
	assertTrustedPathError(t, err, path, "must not have special permission bits")
}

func TestReadTrustedFileSurfacesRootCloseFailure(t *testing.T) {
	dir := writeTrustedConfig(t, "{}")

	originalClose := rootClose
	t.Cleanup(func() { rootClose = originalClose })
	rootClose = func(root *os.Root) error {
		return errors.Join(root.Close(), errors.New("simulated root close failure"))
	}

	data, err := readTrustedFileFromDir(dir, "config.json")
	if string(data) != "{}" || err == nil ||
		!strings.Contains(err.Error(), "close config directory root") ||
		!strings.Contains(err.Error(), "simulated root close failure") {
		t.Fatalf("expected the config and root close failure, got %q, %v", data, err)
	}
}
