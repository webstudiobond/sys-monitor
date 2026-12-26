package reboot

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestReadBootReadsTheRunningKernel(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeProcFile(t, dir, bootIDFile, runningBoot+"\n")
	writeProcFile(t, dir, uptimeFile, "83.20 1700.55\n")

	got, err := readBoot(dir)
	want := boot{id: runningBoot, uptime: 83*time.Second + 200*time.Millisecond, hasUptime: true}
	if err != nil || got != want {
		t.Fatalf("expected %+v, got %+v, %v", want, got, err)
	}
}

func TestReadBootToleratesAnUnusableUptime(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		uptime string
		asDir  bool
	}{
		{name: "missing file"},
		{name: "malformed file", uptime: "soon"},
		{name: "empty file", uptime: "\n"},
		{name: "directory", asDir: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			writeProcFile(t, dir, bootIDFile, runningBoot+"\n")
			switch {
			case tc.asDir:
				if err := os.Mkdir(filepath.Join(dir, uptimeFile), 0o700); err != nil {
					t.Fatalf("create uptime directory: %v", err)
				}
			case tc.uptime != "":
				writeProcFile(t, dir, uptimeFile, tc.uptime)
			}

			got, err := readBoot(dir)
			if want := (boot{id: runningBoot}); err != nil || got != want {
				t.Fatalf("expected %+v without uptime, got %+v, %v", want, got, err)
			}
		})
	}
}

func TestReadBootRejectsAnUnusableIdentifier(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		bootID  string
		wantErr string
		absent  bool
		asDir   bool
	}{
		{name: "missing proc directory", absent: true, wantErr: "open proc filesystem"},
		{name: "missing boot id", wantErr: "open sys/kernel/random/boot_id:"},
		{name: "boot id as directory", asDir: true, wantErr: "read sys/kernel/random/boot_id:"},
		{name: "short identifier", bootID: "aaaa\n", wantErr: `holds "aaaa"`},
		{name: "uppercase identifier", bootID: strings.ToUpper(runningBoot), wantErr: `holds "AAAA`},
		{name: "identifier with a foreign character", bootID: "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeee e\n", wantErr: `holds "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeee e"`},
		{name: "empty identifier", bootID: "\n", wantErr: `holds ""`},
		{name: "oversized identifier", bootID: strings.Repeat("a", procLimit+1), wantErr: "sys/kernel/random/boot_id exceeds 4096 bytes"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			proc := dir
			switch {
			case tc.absent:
				proc = filepath.Join(dir, "absent")
			case tc.asDir:
				if err := os.MkdirAll(filepath.Join(dir, bootIDFile), 0o700); err != nil {
					t.Fatalf("create boot id directory: %v", err)
				}
			case tc.bootID != "":
				writeProcFile(t, dir, bootIDFile, tc.bootID)
			}

			got, err := readBoot(proc)
			if got != (boot{}) || err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %+v, %v", tc.wantErr, got, err)
			}
		})
	}
}

func TestReadBootSurfacesTheRootCloseFailure(t *testing.T) {
	dir := t.TempDir()
	writeProcFile(t, dir, bootIDFile, runningBoot+"\n")

	previous := closeRoot
	t.Cleanup(func() { closeRoot = previous })
	closeRoot = func(root *os.Root) error {
		return errors.Join(root.Close(), errors.New("simulated procfs root close failure"))
	}

	if _, err := readBoot(dir); err == nil || !strings.Contains(err.Error(), "close proc filesystem: simulated procfs root close failure") {
		t.Fatalf("expected the root close failure to surface, got %v", err)
	}
}

func TestDefaultBootReadsTheHostProc(t *testing.T) {
	_, err := defaultBoot()
	if got, want := errors.Is(err, fs.ErrNotExist), runtime.GOOS != "linux"; got != want {
		t.Fatalf("expected a missing proc filesystem to surface as %v, got %v", want, err)
	}
}

func TestReadBoundedReportsReadCloseAndLimitFailures(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		file    io.ReadCloser
		want    string
		wantErr string
	}{
		{
			name: "trimmed content",
			file: &procReadCloser{reader: strings.NewReader(runningBoot + "\n")},
			want: runningBoot,
		},
		{
			name:    "read failure",
			file:    &procReadCloser{reader: failingReader{err: errors.New("proc read boom")}},
			wantErr: "read boot_id: proc read boom",
		},
		{
			name:    "close failure",
			file:    &procReadCloser{reader: strings.NewReader("x"), closeErr: errors.New("proc close boom")},
			wantErr: "close boot_id: proc close boom",
		},
		{
			name:    "exceeds the limit",
			file:    &procReadCloser{reader: strings.NewReader(strings.Repeat("1", 65))},
			wantErr: "boot_id exceeds 64 bytes",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := readBounded(tc.file, "boot_id", 64)
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("expected error %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("expected %q without error, got %q, %v", tc.want, got, err)
			}
		})
	}
}

func TestReadProcValueRejectsPathsOutsideTheRoot(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeProcFile(t, dir, bootIDFile, runningBoot+"\n")
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close root: %v", closeErr)
		}
	})

	if _, err := readProcValue(root, "../outside"); err == nil || !strings.Contains(err.Error(), "open ../outside:") {
		t.Fatalf("expected a path outside the root to be rejected, got %v", err)
	}
}

func TestParseUptime(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		text  string
		want  time.Duration
		valid bool
	}{
		{name: "two counters", text: "131154.20 1023040.31\n", want: 131154*time.Second + 200*time.Millisecond, valid: true},
		{name: "freshly booted", text: "0.00 0.00\n", valid: true},
		{name: "whole seconds", text: "42", want: 42 * time.Second, valid: true},
		{name: "one fractional digit", text: "1.5", want: 1500 * time.Millisecond, valid: true},
		{name: "nine fractional digits", text: "1.123456789", want: time.Second + 123456789, valid: true},
		{name: "leading whitespace", text: "  7.25\t99.5\n", want: 7250 * time.Millisecond, valid: true},
		{name: "empty text", text: ""},
		{name: "blank text", text: " \n"},
		{name: "no number", text: "soon"},
		{name: "negative", text: "-1.00"},
		{name: "negative zero", text: "-0.50"},
		{name: "explicit plus sign", text: "+1.5"},
		{name: "dropped fraction", text: "1."},
		{name: "too many fractional digits", text: "1.1234567890"},
		{name: "fraction instead of digits", text: "1.5ms"},
		{name: "beyond the duration range", text: "99999999999999999999"},
		{name: "maximum representable duration", text: "9223372036.854775807", want: 9223372036*time.Second + 854775807, valid: true},
		{name: "fractional nanosecond overflow", text: "9223372036.854775808"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, ok := parseUptime(tc.text)
			if ok != tc.valid || got != tc.want {
				t.Fatalf("parseUptime(%q) = %s, %v, want %s, %v", tc.text, got, ok, tc.want, tc.valid)
			}
		})
	}
}
