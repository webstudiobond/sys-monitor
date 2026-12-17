package load

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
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

	pids, err := proc.pids()
	if err != nil {
		t.Fatalf("list processes: %v", err)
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
	if _, err := proc.pids(); err == nil || !strings.Contains(err.Error(), "open the directory: ") {
		t.Fatalf("expected a closed proc filesystem to refuse listing with its cause, got %v", err)
	}
}

func TestOpenProcRejectsMissingDirectory(t *testing.T) {
	t.Parallel()

	if _, err := openProc(filepath.Join(t.TempDir(), "absent")); err == nil || !strings.Contains(err.Error(), "open proc filesystem") {
		t.Fatalf("expected the missing directory to surface, got %v", err)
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
		fakeEntry{name: "", dir: true},
		fakeEntry{name: "1", dir: true},
	}
	useRootDirectoryStub(t, rootDirectoryStub{dir: &fakeDirectory{entries: entries}})
	proc := openFixtureProc(t, t.TempDir())

	pids, err := proc.pids()
	if err != nil || !slices.Equal(pids, []int{1, 421, 777}) {
		t.Fatalf("expected only numeric directories in ascending order, got %v, %v", pids, err)
	}
}

func TestProcFSReadsTheWholeRoot(t *testing.T) {
	entries := []fs.DirEntry{
		fakeEntry{name: "1", dir: true},
		fakeEntry{name: "2", dir: true},
		fakeEntry{name: "3", dir: true},
	}
	useRootDirectoryStub(t, rootDirectoryStub{dir: &fakeDirectory{entries: entries}})
	proc := openFixtureProc(t, t.TempDir())

	pids, err := proc.pids()
	if err != nil || !slices.Equal(pids, []int{1, 2, 3}) {
		t.Fatalf("expected every entry of the root, got %v, %v", pids, err)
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

			pids, err := proc.pids()
			if pids != nil || err == nil || err.Error() != tc.wantErr || !errors.Is(err, cause) {
				t.Fatalf("expected the failure to surface as %q, got %v, %v", tc.wantErr, pids, err)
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
