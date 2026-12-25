package load

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestProcFSReadsFilesWithinRoot(t *testing.T) {
	t.Parallel()

	proc := openFixtureProc(t, procFixture(t))

	data, err := proc.readFile("loadavg")
	if err != nil || string(data) != loadavgFixture {
		t.Fatalf("expected the loadavg content, got %q, %v", data, err)
	}
	if _, ok := proc.readOptional("absent"); ok {
		t.Fatal("expected a missing file to be reported as optional")
	}
	if _, escapeErr := proc.readFile("../outside"); escapeErr == nil {
		t.Fatal("expected a path outside the root to be rejected")
	}

	pids, truncated, err := proc.pids()
	if err != nil || truncated {
		t.Fatalf("list processes: truncated=%v err=%v", truncated, err)
	}
	if want := []int{1, 421, 512, 640, 777}; !slices.Equal(pids, want) {
		t.Fatalf("expected only process directories %v, got %v", want, pids)
	}

	if err := proc.close(); err != nil {
		t.Fatalf("close proc filesystem: %v", err)
	}
	if _, err := proc.readFile("loadavg"); err == nil {
		t.Fatal("expected a closed proc filesystem to refuse reads")
	}
	if _, _, err := proc.pids(); err == nil || !strings.Contains(err.Error(), "open the directory: ") {
		t.Fatalf("expected a closed proc filesystem to refuse listing with its cause, got %v", err)
	}
}

func TestOpenProcRejectsMissingDirectory(t *testing.T) {
	t.Parallel()

	if _, err := openProc(filepath.Join(t.TempDir(), "absent")); err == nil || !strings.Contains(err.Error(), "open proc filesystem") {
		t.Fatalf("expected the missing directory to surface, got %v", err)
	}
}

func TestProcFSReadFileEnforcesLimits(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		path  string
		limit int
	}{
		{name: "standard file", path: "pressure/io", limit: maxProcFileBytes},
		{name: "cpu stat", path: "stat", limit: maxLargeProcFileBytes},
		{name: "diskstats", path: "diskstats", limit: maxLargeProcFileBytes},
		{name: "net dev", path: "net/dev", limit: maxLargeProcFileBytes},
	}

	for _, tc := range tests {
		for _, over := range []bool{false, true} {
			size := tc.limit
			label := tc.name + " at limit"
			if over {
				size++
				label = tc.name + " over limit"
			}
			t.Run(label, func(t *testing.T) {
				t.Parallel()

				dir := t.TempDir()
				writeProc(t, dir, tc.path, strings.Repeat("a", size))
				proc := openFixtureProc(t, dir)

				data, err := proc.readFile(tc.path)
				if over {
					if err == nil || !strings.Contains(err.Error(), "exceeds maximum size") {
						t.Fatalf("expected oversized error, got len=%d err=%v", len(data), err)
					}
					return
				}
				if err != nil || len(data) != size {
					t.Fatalf("expected %d bytes without error, got len=%d err=%v", size, len(data), err)
				}
			})
		}
	}
}

func TestProcFSReadFileReportsReadAndCloseErrors(t *testing.T) {
	dir := procFixture(t)
	proc := openFixtureProc(t, dir)

	if _, err := proc.readFile("acpi"); err == nil || !strings.Contains(err.Error(), "read acpi: ") {
		t.Fatalf("expected directory read failure, got %v", err)
	}

	previous := closeProcFile
	t.Cleanup(func() { closeProcFile = previous })
	closeProcFile = func(file *os.File) error {
		return errors.Join(file.Close(), errors.New("simulated proc file close failure"))
	}

	if _, err := proc.readFile("loadavg"); err == nil || !strings.Contains(err.Error(), "read loadavg: close:") || !strings.Contains(err.Error(), "simulated proc file close failure") {
		t.Fatalf("expected wrapped close error, got %v", err)
	}
}

func TestProcFSListsOnlyNumericDirectories(t *testing.T) {
	entries := []fs.DirEntry{
		fakeEntry{name: "777", dir: true},
		fakeEntry{name: "421", dir: true},
		fakeEntry{name: "123"},
		fakeEntry{name: "99999999999999999999", dir: true},
		fakeEntry{name: "١٢٣", dir: true},
		fakeEntry{name: "acpi", dir: true},
		fakeEntry{name: "0", dir: true},
		fakeEntry{name: "007", dir: true},
		fakeEntry{name: "", dir: true},
		fakeEntry{name: "1", dir: true},
	}
	useRootDirectoryStub(t, rootDirectoryStub{dir: &fakeDirectory{entries: entries}})
	proc := openFixtureProc(t, t.TempDir())

	pids, truncated, err := proc.pids()
	if err != nil || truncated || !slices.Equal(pids, []int{1, 421, 777}) {
		t.Fatalf("expected only numeric directories in ascending order, got %v, truncated=%v, %v", pids, truncated, err)
	}
}

func TestProcFSReadsTheWholeRootInBatches(t *testing.T) {
	total := procDirBatchSize + 50
	entries := make([]fs.DirEntry, 0, total)
	want := make([]int, 0, total)
	for index := range total {
		pid := index + 1
		entries = append(entries, fakeEntry{name: strconv.Itoa(pid), dir: true})
		want = append(want, pid)
	}
	useRootDirectoryStub(t, rootDirectoryStub{dir: &fakeDirectory{entries: entries}})
	proc := openFixtureProc(t, t.TempDir())

	pids, truncated, err := proc.pids()
	if err != nil || truncated || !slices.Equal(pids, want) {
		t.Fatalf("expected all %d entries across batches, got len=%d truncated=%v err=%v", total, len(pids), truncated, err)
	}
}

func TestProcFSTruncatesAtSamplingLimit(t *testing.T) {
	total := maxSampledPIDs + 5
	entries := make([]fs.DirEntry, 0, total)
	for index := range total {
		entries = append(entries, fakeEntry{name: strconv.Itoa(index + 1), dir: true})
	}
	useRootDirectoryStub(t, rootDirectoryStub{dir: &fakeDirectory{entries: entries}})
	proc := openFixtureProc(t, t.TempDir())

	pids, truncated, err := proc.pids()
	if err != nil || !truncated || len(pids) != maxSampledPIDs {
		t.Fatalf("expected %d truncated pids, got len=%d truncated=%v err=%v", maxSampledPIDs, len(pids), truncated, err)
	}
}

func TestProcFSReportsUnlistableRoot(t *testing.T) {
	cause := errors.New("the root is not a directory")
	tests := []struct {
		name    string
		stub    rootDirectoryStub
		wantErr string
	}{
		{name: "unopenable root", stub: rootDirectoryStub{openErr: cause}, wantErr: "list proc root: the root is not a directory"},
		{name: "unreadable root", stub: rootDirectoryStub{dir: &fakeDirectory{readErr: cause}}, wantErr: "list proc root: read entries: the root is not a directory"},
		{name: "unclosable root", stub: rootDirectoryStub{dir: &fakeDirectory{closeErr: cause}}, wantErr: "list proc root: close directory: the root is not a directory"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			useRootDirectoryStub(t, tc.stub)
			proc := openFixtureProc(t, procFixture(t))

			pids, truncated, err := proc.pids()
			if pids != nil || truncated || err == nil || err.Error() != tc.wantErr || !errors.Is(err, cause) {
				t.Fatalf("expected the failure to surface as %q, got %v, truncated=%v, %v", tc.wantErr, pids, truncated, err)
			}
		})
	}
}

func TestParseCounter(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		field string
		want  uint64
		valid bool
	}{
		{name: "integer", field: "12345", want: 12345, valid: true},
		{name: "zero", field: "0", valid: true},
		{name: "negative", field: "-1"},
		{name: "float", field: "1.5"},
		{name: "nothing", field: ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, ok := parseCounter(tc.field)
			if ok != tc.valid || got != tc.want {
				t.Fatalf("expected %d, %v, got %d, %v", tc.want, tc.valid, got, ok)
			}
		})
	}
}

func TestParseKilobytes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		raw   string
		want  uint64
		valid bool
	}{
		{name: "tab separated", raw: "\t   15000 kB", want: 15000, valid: true},
		{name: "plain", raw: "1024 kB", want: 1024, valid: true},
		{name: "other unit", raw: "1024 MB"},
		{name: "missing unit", raw: "1024"},
		{name: "word instead of digits", raw: "many kB"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, ok := parseKilobytes(tc.raw)
			if ok != tc.valid || got != tc.want {
				t.Fatalf("expected %d, %v, got %d, %v", tc.want, tc.valid, got, ok)
			}
		})
	}
}

func TestProcFSCloseWrapsRootCloseError(t *testing.T) {
	proc := openFixtureProc(t, procFixture(t))

	previous := closeRoot
	t.Cleanup(func() { closeRoot = previous })
	closeRoot = func(root *os.Root) error {
		return errors.Join(root.Close(), errors.New("simulated procfs root close failure"))
	}

	err := proc.close()
	if err == nil || !strings.Contains(err.Error(), "close proc filesystem") || !strings.Contains(err.Error(), "simulated procfs root close failure") {
		t.Fatalf("expected wrapped root close failure, got %v", err)
	}
}
