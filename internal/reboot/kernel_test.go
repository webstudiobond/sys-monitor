package reboot

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func makePendingFixture(t *testing.T, osRelease, bootID string, images []string, symlinks map[string]string, marker bool, pkgs string) (procDir, bootDir, runDir string) {
	t.Helper()

	root := t.TempDir()
	procDir = filepath.Join(root, "proc")
	bootDir = filepath.Join(root, "boot")
	runDir = filepath.Join(root, "run")

	if err := os.MkdirAll(filepath.Join(procDir, "sys", "kernel", "random"), 0o700); err != nil {
		t.Fatalf("mkdir proc: %v", err)
	}
	if err := os.WriteFile(filepath.Join(procDir, "sys", "kernel", "osrelease"), []byte(osRelease+"\n"), 0o600); err != nil {
		t.Fatalf("write osrelease: %v", err)
	}
	if bootID != "" {
		if err := os.WriteFile(filepath.Join(procDir, "sys", "kernel", "random", "boot_id"), []byte(bootID+"\n"), 0o600); err != nil {
			t.Fatalf("write boot_id: %v", err)
		}
	}
	if err := os.MkdirAll(bootDir, 0o700); err != nil {
		t.Fatalf("mkdir boot: %v", err)
	}
	for _, img := range images {
		if err := os.WriteFile(filepath.Join(bootDir, img), nil, 0o600); err != nil {
			t.Fatalf("write image %s: %v", img, err)
		}
	}
	for name, target := range symlinks {
		if err := os.Symlink(target, filepath.Join(bootDir, name)); err != nil {
			t.Fatalf("symlink %s: %v", name, err)
		}
	}
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatalf("mkdir run: %v", err)
	}
	if marker {
		if err := os.WriteFile(filepath.Join(runDir, rebootMarkerFile), nil, 0o600); err != nil {
			t.Fatalf("write marker: %v", err)
		}
	}
	if pkgs != "" {
		if err := os.WriteFile(filepath.Join(runDir, rebootPackagesFile), []byte(pkgs), 0o600); err != nil {
			t.Fatalf("write packages: %v", err)
		}
	}
	return procDir, bootDir, runDir
}

func TestReadPendingStatusScenarios(t *testing.T) {
	t.Parallel()

	manyPkgs := make([]string, 0, maxListedPackages+3)
	for i := range maxListedPackages + 2 {
		manyPkgs = append(manyPkgs, fmt.Sprintf("pkg-%02d", i))
	}
	manyPkgs = append(manyPkgs, "pkg-00", " \x1b[31mextra ")

	tests := []struct {
		symlinks      map[string]string
		name          string
		osRelease     string
		bootID        string
		pkgs          string
		wantInstalled string
		wantPkgs      []string
		images        []string
		wantExtra     int
		marker        bool
		wantRequired  bool
	}{
		{
			name:          "ubuntu kernel update with zero-byte marker",
			osRelease:     "7.1.0-12-generic",
			bootID:        "11111111-2222-4333-8444-555555555555",
			images:        []string{"vmlinuz-7.1.0-12-generic", "vmlinuz-7.1.0-19-generic", "config-7.1.0-19-generic"},
			symlinks:      map[string]string{"vmlinuz": "vmlinuz-7.1.0-18-generic", "vmlinuz-7.1.0-99-generic": "vmlinuz-7.1.0-18-generic"},
			marker:        true,
			pkgs:          "linux-image-7.1.0-19-generic\n",
			wantInstalled: "7.1.0-19-generic",
			wantPkgs:      []string{"linux-image-7.1.0-19-generic"},
			wantRequired:  true,
		},
		{
			name:          "debian kernel update without marker",
			osRelease:     "6.11.4+deb13-amd64",
			bootID:        "22222222-2222-4333-8444-555555555555",
			images:        []string{"vmlinuz-6.11.4+deb13-amd64", "vmlinuz-6.11.5+deb13-amd64"},
			wantInstalled: "6.11.5+deb13-amd64",
			wantRequired:  true,
		},
		{
			name:         "marker only deduplicates clips and caps packages",
			osRelease:    "7.1.0-20-generic",
			images:       []string{"vmlinuz-7.1.0-20-generic"},
			marker:       true,
			pkgs:         strings.Join(manyPkgs, "\n") + "\n\n   \npkg-00",
			wantPkgs:     append([]string{`\x1b[31mextra`}, manyPkgs[:maxListedPackages-1]...),
			wantExtra:    3,
			wantRequired: true,
		},
		{
			name:      "different flavor is ignored",
			osRelease: "7.1.0-22-generic",
			images:    []string{"vmlinuz-7.1.0-22-generic", "vmlinuz-7.1.0-99-lowlatency"},
		},
		{
			name:      "clean host",
			osRelease: "6.11.8+deb13-amd64",
			images:    []string{"vmlinuz-6.11.8+deb13-amd64", "vmlinuz-"},
		},
		{
			name:      "flavorless kernel ignores backup suffixes",
			osRelease: "6.14.0",
			images:    []string{"vmlinuz-6.14.0", "vmlinuz-6.14.0.old", "vmlinuz-6.14.0.bak", "vmlinuz-6.14.0.dpkg-new"},
		},
		{
			name:          "rc kernel upgrades to newer rc and final",
			osRelease:     "6.15.0-rc1-arm64",
			images:        []string{"vmlinuz-6.15.0-rc1-arm64", "vmlinuz-6.15.0-rc2-arm64", "vmlinuz-6.15.0-arm64"},
			wantInstalled: "6.15.0-arm64",
			wantRequired:  true,
		},
		{
			name:      "numeric flavors do not mix",
			osRelease: "6.1.0-28-686",
			images:    []string{"vmlinuz-6.1.0-28-686", "vmlinuz-6.1.0-28-686-pae", "vmlinuz-6.1.0-28-64k", "vmlinuz-6.1.0-30-64k"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			procDir, bootDir, runDir := makePendingFixture(t, tc.osRelease, tc.bootID, tc.images, tc.symlinks, tc.marker, tc.pkgs)
			got, err := readPendingStatus(procDir, bootDir, runDir)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.required() != tc.wantRequired || got.installedKernel != tc.wantInstalled || got.marker != tc.marker ||
				got.bootID != tc.bootID || got.extraPackages != tc.wantExtra || !slices.Equal(got.packages, tc.wantPkgs) {
				t.Fatalf("unexpected status: %+v", got)
			}
		})
	}
}

func TestReadPendingStatusRejectsSymlinkMarkerAndErrors(t *testing.T) {
	t.Parallel()

	procDir, bootDir, runDir := makePendingFixture(t, "7.1.0-30-generic", "", []string{"vmlinuz-7.1.0-30-generic"}, nil, false, "")
	if err := os.Symlink("/etc/passwd", filepath.Join(runDir, rebootMarkerFile)); err != nil {
		t.Fatalf("symlink marker: %v", err)
	}
	got, err := readPendingStatus(procDir, bootDir, runDir)
	if err != nil || got.required() {
		t.Fatalf("expected symlink marker to be ignored, got %+v, %v", got, err)
	}

	if _, missingProcErr := readPendingStatus(filepath.Join(t.TempDir(), "missing"), bootDir, runDir); missingProcErr == nil {
		t.Fatal("expected missing proc directory to fail")
	}
	if _, missingBootErr := readPendingStatus(procDir, filepath.Join(t.TempDir(), "missing"), runDir); missingBootErr == nil {
		t.Fatal("expected missing boot directory to fail")
	}
	absentRun, absentErr := readPendingStatus(procDir, bootDir, filepath.Join(t.TempDir(), "missing"))
	if absentErr != nil || absentRun.marker {
		t.Fatalf("expected missing runtime directory to yield no marker, got %+v, %v", absentRun, absentErr)
	}
}

func TestDefaultPendingStatusReadsHost(t *testing.T) {
	_, err := defaultPendingStatus()
	if got, want := errors.Is(err, fs.ErrNotExist), runtime.GOOS != "linux"; got != want {
		t.Fatalf("expected missing host paths to surface as %v, got %v", want, err)
	}
}

func TestReadPendingStatusEdgeAndErrorPaths(t *testing.T) {
	t.Parallel()

	procDir, bootDir, runDir := makePendingFixture(t, "7.1.0-40-generic", "", nil, nil, true, "")
	got, err := readPendingStatus(procDir, bootDir, runDir)
	if err != nil || got.installedKernel != "" || !got.marker || len(got.packages) != 0 {
		t.Fatalf("expected empty boot dir and missing pkgs file to succeed, got %+v, %v", got, err)
	}

	emptyProc, _, _ := makePendingFixture(t, "", "", nil, nil, false, "")
	if _, _, emptyErr := readProcKernel(emptyProc); emptyErr == nil || !strings.Contains(emptyErr.Error(), "is empty") {
		t.Fatalf("expected empty osrelease error, got %v", emptyErr)
	}

	notDir := filepath.Join(t.TempDir(), "not-a-dir")
	if writeErr := os.WriteFile(notDir, []byte("x"), 0o600); writeErr != nil {
		t.Fatalf("write file: %v", writeErr)
	}
	if _, runErr := readPendingStatus(procDir, bootDir, notDir); runErr == nil || !strings.Contains(runErr.Error(), "open runtime directory") {
		t.Fatalf("expected runtime directory error, got %v", runErr)
	}
}

func TestReadMarkerPackagesErrors(t *testing.T) {
	t.Parallel()

	_, _, runDir := makePendingFixture(t, "7.1.0-41-generic", "", nil, nil, true, "")
	pkgsPath := filepath.Join(runDir, rebootPackagesFile)
	if symErr := os.Symlink("/etc/hosts", pkgsPath); symErr != nil {
		t.Fatalf("symlink pkgs: %v", symErr)
	}
	if marker, pkgs, extra, pkgErr := readRebootMarker(runDir); pkgErr != nil || !marker || pkgs != nil || extra != 0 {
		t.Fatalf("expected marker true with symlink pkgs ignored, got marker=%v pkgs=%v extra=%d err=%v", marker, pkgs, extra, pkgErr)
	}
	if rmErr := os.Remove(pkgsPath); rmErr != nil {
		t.Fatalf("remove symlink: %v", rmErr)
	}
	if writeErr := os.WriteFile(pkgsPath, []byte(strings.Repeat("a", maxPackagesBytes+1)), 0o600); writeErr != nil {
		t.Fatalf("write oversized pkgs: %v", writeErr)
	}
	if _, _, _, overErr := readRebootMarker(runDir); overErr == nil || !strings.Contains(overErr.Error(), "exceeds") {
		t.Fatalf("expected oversized pkgs error, got %v", overErr)
	}
	if chmodErr := os.Chmod(pkgsPath, 0o000); chmodErr != nil {
		t.Fatalf("chmod pkgs: %v", chmodErr)
	}
	t.Cleanup(func() {
		if restoreErr := os.Chmod(pkgsPath, 0o600); restoreErr != nil {
			t.Errorf("restore pkgs mode: %v", restoreErr)
		}
	})
	if os.Geteuid() != 0 {
		if _, _, _, permErr := readRebootMarker(runDir); permErr == nil || !strings.Contains(permErr.Error(), "open reboot-required.pkgs") {
			t.Fatalf("expected unreadable pkgs error, got %v", permErr)
		}
	}
}

func TestClosedRootErrors(t *testing.T) {
	t.Parallel()

	closedRoot, openErr := os.OpenRoot(t.TempDir())
	if openErr != nil {
		t.Fatalf("open root: %v", openErr)
	}
	if closeErr := closedRoot.Close(); closeErr != nil {
		t.Fatalf("close root: %v", closeErr)
	}
	if _, dirErr := defaultOpenBootDirectory(closedRoot); dirErr == nil || !strings.Contains(dirErr.Error(), "open boot directory entries") {
		t.Fatalf("expected defaultOpenBootDirectory error on closed root, got %v", dirErr)
	}
	if _, _, _, statErr := inspectMarker(closedRoot); statErr == nil || !strings.Contains(statErr.Error(), "stat reboot-required") {
		t.Fatalf("expected inspectMarker stat error, got %v", statErr)
	}
	if _, _, statErr := readMarkerPackages(closedRoot); statErr == nil || !strings.Contains(statErr.Error(), "stat reboot-required.pkgs") {
		t.Fatalf("expected readMarkerPackages stat error, got %v", statErr)
	}
}

func TestReadPendingStatusCloseRootFailures(t *testing.T) {
	procDir, bootDir, runDir := makePendingFixture(t, "7.1.0-45-generic", "", []string{"vmlinuz-7.1.0-45-generic"}, nil, false, "")

	previous := closeRoot
	t.Cleanup(func() { closeRoot = previous })
	closeRoot = func(root *os.Root) error {
		return errors.Join(root.Close(), errors.New("simulated close failure"))
	}

	if _, _, err := readProcKernel(procDir); err == nil || !strings.Contains(err.Error(), "close proc filesystem") {
		t.Fatalf("expected proc close error, got %v", err)
	}
	if _, err := findNewerKernel(bootDir, "7.1.0-45-generic"); err == nil || !strings.Contains(err.Error(), "close boot directory:") {
		t.Fatalf("expected boot close error, got %v", err)
	}
	if _, _, _, err := readRebootMarker(runDir); err == nil || !strings.Contains(err.Error(), "close runtime directory") {
		t.Fatalf("expected runtime close error, got %v", err)
	}
}

type fakeDirEntry struct {
	name string
}

func (e fakeDirEntry) Name() string               { return e.name }
func (e fakeDirEntry) IsDir() bool                { return false }
func (e fakeDirEntry) Type() fs.FileMode          { return 0 }
func (e fakeDirEntry) Info() (fs.FileInfo, error) { return nil, errors.New("unused") }

type fakeReadDirFile struct {
	readErr  error
	closeErr error
	probeErr error
	batches  [][]fs.DirEntry
	cursor   int
}

func (f *fakeReadDirFile) Stat() (fs.FileInfo, error) {
	return nil, errors.New("unused")
}

func (f *fakeReadDirFile) Read([]byte) (int, error) {
	return 0, errors.New("unused")
}

func (f *fakeReadDirFile) Close() error {
	return f.closeErr
}

func (f *fakeReadDirFile) ReadDir(limit int) ([]fs.DirEntry, error) {
	if f.readErr != nil {
		return nil, f.readErr
	}
	if limit == 1 && f.probeErr != nil {
		return nil, f.probeErr
	}
	if f.cursor >= len(f.batches) {
		return nil, io.EOF
	}
	batch := f.batches[f.cursor]
	f.cursor++
	return batch, nil
}

func TestFindNewerKernelDirectoryErrors(t *testing.T) {
	_, bootDir, _ := makePendingFixture(t, "7.1.0-46-generic", "", nil, nil, false, "")

	previous := openBootDirectory
	t.Cleanup(func() { openBootDirectory = previous })

	openBootDirectory = func(*os.Root) (fs.ReadDirFile, error) {
		return nil, errors.New("boot open boom")
	}
	if _, err := findNewerKernel(bootDir, "7.1.0-46-generic"); err == nil || !strings.Contains(err.Error(), "boot open boom") {
		t.Fatalf("expected open boot directory error, got %v", err)
	}

	openBootDirectory = func(*os.Root) (fs.ReadDirFile, error) {
		return &fakeReadDirFile{readErr: errors.New("boot read boom")}, nil
	}
	if _, err := findNewerKernel(bootDir, "7.1.0-46-generic"); err == nil || !strings.Contains(err.Error(), "boot read boom") {
		t.Fatalf("expected read boot directory error, got %v", err)
	}

	openBootDirectory = func(*os.Root) (fs.ReadDirFile, error) {
		return &fakeReadDirFile{closeErr: errors.New("boot close boom")}, nil
	}
	if _, err := findNewerKernel(bootDir, "7.1.0-46-generic"); err == nil || !strings.Contains(err.Error(), "boot close boom") {
		t.Fatalf("expected close boot directory entries error, got %v", err)
	}

	batches := make([][]fs.DirEntry, 0, maxBootEntries/bootReadBatch+1)
	for range maxBootEntries / bootReadBatch {
		batch := make([]fs.DirEntry, 0, bootReadBatch)
		for range bootReadBatch {
			batch = append(batch, fakeDirEntry{name: "config-ignored"})
		}
		batches = append(batches, batch)
	}
	batches = append(batches, []fs.DirEntry{fakeDirEntry{name: "vmlinuz-7.1.0-99-generic"}})
	openBootDirectory = func(*os.Root) (fs.ReadDirFile, error) {
		return &fakeReadDirFile{batches: batches}, nil
	}
	if _, err := findNewerKernel(bootDir, "7.1.0-46-generic"); err != nil {
		t.Fatalf("expected truncated listing to return without error, got %v", err)
	}

	openBootDirectory = func(*os.Root) (fs.ReadDirFile, error) {
		return &fakeReadDirFile{batches: batches[:len(batches)-1]}, nil
	}
	if _, err := findNewerKernel(bootDir, "7.1.0-46-generic"); err != nil {
		t.Fatalf("expected exact entry limit listing to return without error, got %v", err)
	}

	openBootDirectory = func(*os.Root) (fs.ReadDirFile, error) {
		return &fakeReadDirFile{batches: batches[:len(batches)-1], probeErr: errors.New("probe boom")}, nil
	}
	if _, err := findNewerKernel(bootDir, "7.1.0-46-generic"); err == nil || !strings.Contains(err.Error(), "probe boom") {
		t.Fatalf("expected probe error after entry limit, got %v", err)
	}
}

func TestReadMarkerPackagesRejectsReplacedFile(t *testing.T) {
	_, _, runDir := makePendingFixture(t, "7.1.0-50-generic", "", nil, nil, true, "libc6\n")
	otherPath := filepath.Join(t.TempDir(), "other")
	if err := os.WriteFile(otherPath, []byte("other"), 0o600); err != nil {
		t.Fatalf("write other file: %v", err)
	}
	otherInfo, err := os.Stat(otherPath)
	if err != nil {
		t.Fatalf("stat other file: %v", err)
	}
	dirInfo, err := os.Stat(filepath.Dir(otherPath))
	if err != nil {
		t.Fatalf("stat dir: %v", err)
	}

	prevStat, prevClose := fileStat, fileClose
	t.Cleanup(func() {
		fileStat = prevStat
		fileClose = prevClose
	})

	tests := []struct {
		stat    func(*os.File) (fs.FileInfo, error)
		closer  func(*os.File) error
		name    string
		wantErr string
	}{
		{
			name: "stat error",
			stat: func(*os.File) (fs.FileInfo, error) {
				return nil, errors.New("fstat failed")
			},
			wantErr: "stat reboot-required.pkgs: fstat failed",
		},
		{
			name: "different inode",
			stat: func(*os.File) (fs.FileInfo, error) {
				return otherInfo, nil
			},
			wantErr: "changed during read",
		},
		{
			name: "non regular opened file",
			stat: func(*os.File) (fs.FileInfo, error) {
				return dirInfo, nil
			},
			wantErr: "changed during read",
		},
		{
			name: "close error joined on verify failure",
			stat: func(*os.File) (fs.FileInfo, error) {
				return otherInfo, nil
			},
			closer: func(f *os.File) error {
				return errors.Join(f.Close(), errors.New("close boom"))
			},
			wantErr: "close boom",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fileStat = tc.stat
			if tc.closer != nil {
				fileClose = tc.closer
			} else {
				fileClose = (*os.File).Close
			}
			_, _, _, gotErr := readRebootMarker(runDir)
			if gotErr == nil || !strings.Contains(gotErr.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, gotErr)
			}
		})
	}
}
