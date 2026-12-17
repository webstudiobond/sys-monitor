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

const mountInfoFixture = `24 0 253:0 / / rw,relatime shared:1 - ext4 /dev/mapper/vg0-root rw
30 24 253:1 / /home rw,relatime shared:2 - ext4 /dev/mapper/vg0-home rw
35 24 0:25 / /mnt/with\040space rw,relatime shared:3 - tmpfs tmpfs rw
malformed line
`

func TestParseMountPoints(t *testing.T) {
	t.Parallel()

	mounts := parseMountPoints([]byte(mountInfoFixture))
	got := slices.Sorted(maps.Keys(mounts))
	want := []string{"/", "/home", "/mnt/with space"}
	if !slices.Equal(got, want) {
		t.Fatalf("expected mountpoints %q, got %q", want, got)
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
		{raw: `/mnt/bad\999`, want: `/mnt/bad\999`},
	}
	for _, tc := range cases {
		if got := unescapeMountField(tc.raw); got != tc.want {
			t.Fatalf("unescapeMountField(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestValidateMountPointsData(t *testing.T) {
	t.Parallel()

	if err := validateMountPointsData([]string{"/", "/home"}, []byte(mountInfoFixture)); err != nil {
		t.Fatalf("expected active mountpoints to validate, got %v", err)
	}

	for _, missing := range []string{"/hom", "/backups"} {
		err := validateMountPointsData([]string{"/", missing}, []byte(mountInfoFixture))
		if err == nil || !strings.Contains(err.Error(), "not an active mountpoint") {
			t.Fatalf("expected error for %q, got %v", missing, err)
		}
	}
}

func TestValidateMountPoints(t *testing.T) {
	if got := defaultIsLinux(); got != (runtime.GOOS == "linux") {
		t.Fatalf("defaultIsLinux() = %v, want %v", got, runtime.GOOS == "linux")
	}

	prevIsLinux, prevDir, prevClose := isLinux, mountInfoDir, closeRoot
	t.Cleanup(func() {
		isLinux = prevIsLinux
		mountInfoDir = prevDir
		closeRoot = prevClose
	})

	isLinux = func() bool { return false }
	if err := ValidateMountPoints([]string{"/srv/absent"}); err != nil {
		t.Fatalf("expected no mount validation off Linux, got %v", err)
	}

	isLinux = func() bool { return true }
	mountInfoDir = filepath.Join(t.TempDir(), "missing-dir")
	if err := ValidateMountPoints([]string{"/"}); err == nil || !strings.Contains(err.Error(), "open mountinfo directory") {
		t.Fatalf("expected missing mountinfo directory error, got %v", err)
	}

	emptyDir := t.TempDir()
	mountInfoDir = emptyDir
	if err := ValidateMountPoints([]string{"/"}); err == nil || !strings.Contains(err.Error(), "open mountinfo") {
		t.Fatalf("expected missing mountinfo file error, got %v", err)
	}

	mountDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(mountDir, mountInfoName), []byte(mountInfoFixture), 0o600); err != nil {
		t.Fatalf("write mountinfo fixture: %v", err)
	}
	mountInfoDir = mountDir

	if err := ValidateMountPoints([]string{"/", "/mnt/with space"}); err != nil {
		t.Fatalf("expected valid mountpoints to pass, got %v", err)
	}
	if err := ValidateMountPoints([]string{"/", "/missing"}); err == nil || !strings.Contains(err.Error(), "not an active mountpoint") {
		t.Fatalf("expected missing mountpoint error, got %v", err)
	}

	closeRoot = func(root *os.Root) error {
		return errors.Join(root.Close(), errors.New("simulated mountinfo root close failure"))
	}
	if err := ValidateMountPoints([]string{"/"}); err == nil || !strings.Contains(err.Error(), "close mountinfo root") {
		t.Fatalf("expected root close failure, got %v", err)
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
