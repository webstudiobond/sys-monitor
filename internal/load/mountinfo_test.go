package load

import (
	"bytes"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

const mountInfoFixture = `24 0 253:0 / / rw,relatime shared:1 - ext4 /dev/mapper/vg0-root rw,errors=remount-ro
30 24 253:1 / /home rw,relatime shared:2 - ext4 /dev/mapper/vg0-home rw
35 24 0:25 / /mnt/with\040space rw,relatime shared:3 - nfs4 files.example:/export/shared rw,vers=4.2
40 24 0:26 / /srv rw,relatime shared:4 - btrfs /dev/vdb\0401 ro,space_cache=v2
malformed line
45 24 0:27 / /home rw,relatime shared:5 - tmpfs tmpfs rw
50 24 0:28 / /incomplete rw,relatime
`

func useMountInfoDir(t *testing.T, dir string, linux bool) {
	t.Helper()

	previousDir, previousLinux := mountInfoDir, isLinux
	isLinux = func() bool { return linux }
	mountInfoDir = dir
	t.Cleanup(func() {
		mountInfoDir = previousDir
		isLinux = previousLinux
	})
}

func mountInfoDirWith(t *testing.T, content string) string {
	t.Helper()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, mountInfoName), []byte(content), 0o600); err != nil {
		t.Fatalf("write mountinfo fixture: %v", err)
	}
	return dir
}

func TestParseMountInfoKeepsTheTopmostMountOfEveryPoint(t *testing.T) {
	t.Parallel()

	mounts := parseMountInfo([]byte(mountInfoFixture))
	if len(mounts) != 4 {
		t.Fatalf("expected the four mount points of the fixture, got %q", slices.Sorted(maps.Keys(mounts)))
	}

	tests := []struct {
		point string
		entry mountEntry
	}{
		{point: "/", entry: mountEntry{root: "/", fsType: "ext4", source: "/dev/mapper/vg0-root", superOptions: "rw,errors=remount-ro"}},
		{point: "/home", entry: mountEntry{root: "/", fsType: "tmpfs", source: "tmpfs", superOptions: "rw"}},
		{
			point: "/mnt/with space",
			entry: mountEntry{root: "/", fsType: "nfs4", source: "files.example:/export/shared", superOptions: "rw,vers=4.2"},
		},
		{point: "/srv", entry: mountEntry{root: "/", fsType: "btrfs", source: "/dev/vdb 1", superOptions: "ro,space_cache=v2"}},
	}
	for _, tc := range tests {
		t.Run(tc.point, func(t *testing.T) {
			t.Parallel()

			if got, ok := mounts[tc.point]; !ok || got != tc.entry {
				t.Fatalf("expected %+v, got %+v", tc.entry, got)
			}
		})
	}
}

func TestParseMountEntrySkipsLinesWithoutSuperblockOptions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		line string
		name string
	}{
		{name: "empty line", line: ""},
		{name: "mount point missing", line: "24 0 253:0 / rw"},
		{name: "separator missing", line: "24 0 253:0 / / rw,relatime ext4 /dev/vda rw"},
		{name: "separator before the mount point", line: "24 0 - 253:0 / / rw,relatime ext4 /dev/vda rw"},
		{name: "filesystem type missing", line: "24 0 253:0 / / rw,relatime - /dev/vda rw"},
		{name: "filesystem type empty before separator space", line: "24 0 253:0 / / rw,relatime -  /dev/vda rw"},
		{name: "source missing", line: "24 0 253:0 / / rw,relatime - ext4"},
		{name: "superblock options empty with trailing spaces", line: "24 0 253:0 / / rw,relatime - ext4 /dev/vda    "},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if point, entry, ok := parseMountEntry(tc.line); ok || point != "" || entry != (mountEntry{}) {
				t.Fatalf("expected the line to be skipped, got %q and %+v", point, entry)
			}
		})
	}
}

func TestMountEntryReadOnlyReadsTheSuperblockOptions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		superOptions string
		name         string
		want         bool
	}{
		{name: "writable", superOptions: "rw", want: false},
		{name: "writable with error policy", superOptions: "rw,errors=remount-ro", want: false},
		{name: "remounted read-only", superOptions: "ro,errors=remount-ro", want: true},
		{name: "empty options", superOptions: "", want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			entry := mountEntry{superOptions: tc.superOptions}
			if got := entry.readOnly(); got != tc.want {
				t.Fatalf("readOnly() for %q = %v, want %v", tc.superOptions, got, tc.want)
			}
		})
	}
}

func TestParseMountEntryHandlesEmptySourceAndOptionSpaces(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		line      string
		wantPoint string
		wantEntry mountEntry
	}{
		{
			name:      "empty source field",
			line:      "55 24 0:29 / /run/empty rw,relatime shared:6 - ramfs  rw,size=4096k\r\n",
			wantPoint: "/run/empty",
			wantEntry: mountEntry{root: "/", fsType: "ramfs", source: "", superOptions: "rw,size=4096k"},
		},
		{
			name:      "superblock options with embedded spaces",
			line:      "56 24 0:30 / /mnt/cifs rw,relatime shared:7 - cifs //files.example/share rw,context=system u:object r:svirt t:s0\n",
			wantPoint: "/mnt/cifs",
			wantEntry: mountEntry{root: "/", fsType: "cifs", source: "//files.example/share", superOptions: "rw,context=system u:object r:svirt t:s0"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			point, entry, ok := parseMountEntry(tc.line)
			if !ok || point != tc.wantPoint || entry != tc.wantEntry {
				t.Fatalf("parseMountEntry() = (%q, %+v, %v), want (%q, %+v, true)", point, entry, ok, tc.wantPoint, tc.wantEntry)
			}
		})
	}
}

func TestUnescapeMountField(t *testing.T) {
	t.Parallel()

	cases := []struct {
		raw  string
		want string
	}{
		{raw: "/var/cache", want: "/var/cache"},
		{raw: `/mnt/a\040b\011c\134d`, want: "/mnt/a b\tc\\d"},
		{raw: `/mnt/max\377end`, want: "/mnt/max\xffend"},
		{raw: `/mnt/over\400flow`, want: `/mnt/over\400flow`},
		{raw: `/mnt/a\440b`, want: `/mnt/a\440b`},
		{raw: `/mnt/high\777`, want: `/mnt/high\777`},
		{raw: `/mnt/bad\999`, want: `/mnt/bad\999`},
	}
	for _, tc := range cases {
		if got := unescapeMountField(tc.raw); got != tc.want {
			t.Fatalf("unescapeMountField(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

type stubReadCloser struct {
	reader   io.Reader
	closeErr error
}

func (s *stubReadCloser) Read(p []byte) (int, error) {
	return s.reader.Read(p)
}

func (s *stubReadCloser) Close() error {
	return s.closeErr
}

type failingReader struct {
	err error
}

func (r failingReader) Read([]byte) (int, error) {
	return 0, r.err
}

func TestReadBoundedMountInfo(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		rc      io.ReadCloser
		wantErr string
	}{
		{
			name: "valid mountinfo",
			rc:   &stubReadCloser{reader: strings.NewReader(mountInfoFixture)},
		},
		{
			name:    "read failure",
			rc:      &stubReadCloser{reader: failingReader{err: errors.New("broken pipe")}},
			wantErr: "read mountinfo: broken pipe",
		},
		{
			name:    "close failure",
			rc:      &stubReadCloser{reader: strings.NewReader("ok"), closeErr: errors.New("close failed")},
			wantErr: "close mountinfo: close failed",
		},
		{
			name:    "oversized mountinfo",
			rc:      &stubReadCloser{reader: bytes.NewReader(bytes.Repeat([]byte("a"), maxMountInfoSize+1))},
			wantErr: "exceeds maximum size",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			data, err := readBoundedMountInfo(tc.rc)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil || string(data) != mountInfoFixture {
				t.Fatalf("expected mountinfo fixture without error, got %q, %v", data, err)
			}
		})
	}
}

func TestReadMountInfoReturnsTheParsedMounts(t *testing.T) {
	useMountInfoDir(t, mountInfoDirWith(t, mountInfoFixture), true)
	mounts, err := readMountInfo()
	if err != nil || len(mounts) != 4 {
		t.Fatalf("expected the four parsed mounts, got %+v, %v", mounts, err)
	}
}

func TestReadMountInfoReportsFailures(t *testing.T) {
	if got := defaultIsLinux(); got != (runtime.GOOS == "linux") {
		t.Fatalf("defaultIsLinux() = %v, want %v", got, runtime.GOOS == "linux")
	}

	previousClose := closeRoot
	t.Cleanup(func() { closeRoot = previousClose })

	useMountInfoDir(t, filepath.Join(t.TempDir(), "missing-dir"), true)
	if _, err := readMountInfo(); err == nil || !strings.Contains(err.Error(), "open mountinfo directory") {
		t.Fatalf("expected missing mountinfo directory error, got %v", err)
	}

	useMountInfoDir(t, t.TempDir(), true)
	if _, err := readMountInfo(); err == nil || !strings.Contains(err.Error(), "open mountinfo") {
		t.Fatalf("expected missing mountinfo file error, got %v", err)
	}

	useMountInfoDir(t, mountInfoDirWith(t, mountInfoFixture), true)
	closeRoot = func(root *os.Root) error {
		return errors.Join(root.Close(), errors.New("simulated mountinfo root close failure"))
	}
	if _, err := readMountInfo(); err == nil || !strings.Contains(err.Error(), "close mountinfo root") {
		t.Fatalf("expected root close failure, got %v", err)
	}
}
