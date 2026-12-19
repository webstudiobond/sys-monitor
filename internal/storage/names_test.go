package storage

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMapperNameReadsTheNameOfAMapperDevice(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeMapperName(t, dir, mapperDeviceAt(0), mapperNameAt(0))

	name, err := mapperName(dir, mapperDeviceAt(0))
	if err != nil || name != mapperNameAt(0) {
		t.Fatalf("expected the mapper name %q, got %q, %v", mapperNameAt(0), name, err)
	}
}

func TestMapperNameSkipsOtherDevices(t *testing.T) {
	t.Parallel()

	name, err := mapperName(filepath.Join(t.TempDir(), "absent"), "sdac")
	if err != nil || name != "" {
		t.Fatalf("expected no lookup for an ordinary device, got %q, %v", name, err)
	}
}

func TestMapperNameRejectsUnusableNames(t *testing.T) {
	t.Parallel()

	tests := []struct {
		prepare func(t *testing.T, dir, device string)
		dir     func(t *testing.T) string
		name    string
		device  string
		wantErr string
	}{
		{name: "missing directory", dir: func(t *testing.T) string { return filepath.Join(t.TempDir(), "absent") }, device: "dm-1", wantErr: "open "},
		{name: "missing file", device: "dm-2", wantErr: "dm-2/dm/name"},
		{name: "directory instead of a file", device: mapperDeviceAt(3), prepare: func(t *testing.T, dir, device string) {
			if err := os.MkdirAll(mapperNamePath(dir, device), 0o700); err != nil {
				t.Fatalf("create %q: %v", dir, err)
			}
		}, wantErr: "read dm-3/dm/name"},
		{name: "name with spaces", device: "dm-4", prepare: func(t *testing.T, dir, device string) {
			writeMapperName(t, dir, device, "bad name")
		}, wantErr: `holds "bad name" instead of a mapper name`},
		{name: "name with a path", device: "dm-5", prepare: func(t *testing.T, dir, device string) {
			writeMapperName(t, dir, device, "../escape")
		}, wantErr: `holds "../escape" instead of a mapper name`},
		{name: "empty name", device: "dm-6", prepare: func(t *testing.T, dir, device string) {
			writeMapperName(t, dir, device, "")
		}, wantErr: `holds "" instead of a mapper name`},
		{name: "name too long", device: "dm-7", prepare: func(t *testing.T, dir, device string) {
			writeMapperName(t, dir, device, strings.Repeat("v", mapperNameLimit+1))
		}, wantErr: "dm-7/dm/name holds"},
		{name: "name with control characters", device: mapperDeviceAt(8), prepare: func(t *testing.T, dir, device string) {
			writeMapperName(t, dir, device, "\x1b[31mred")
		}, wantErr: "instead of a mapper name"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			if tc.dir != nil {
				dir = tc.dir(t)
			}
			if tc.prepare != nil {
				tc.prepare(t, dir, tc.device)
			}

			name, err := mapperName(dir, tc.device)
			if err == nil || name != "" || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected an error containing %q, got %q, %v", tc.wantErr, name, err)
			}
		})
	}
}

func failClose(*os.Root) error {
	return errMapperName
}

func TestMapperNameReportsAFailingRootClose(t *testing.T) {
	dir := t.TempDir()
	writeMapperName(t, dir, mapperDeviceAt(1), mapperNameAt(1))
	original := closeRoot
	closeRoot = failClose
	t.Cleanup(func() { closeRoot = original })

	name, err := mapperName(dir, mapperDeviceAt(1))
	if err == nil || name != "" || !strings.Contains(err.Error(), "close ") || !errors.Is(err, errMapperName) {
		t.Fatalf("expected the failed close to surface, got %q, %v", name, err)
	}
}

func TestReadNameReportsUnusableFiles(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		file    *fakeFile
		wantErr string
	}{
		{
			name:    "unreadable name",
			file:    &fakeFile{reader: failingReader{err: errMapperName}},
			wantErr: "read dm-1/dm/name: mapper name is unavailable",
		},
		{
			name:    "name file that cannot be closed",
			file:    &fakeFile{reader: strings.NewReader(mapperNameAt(0)), closeErr: errMapperName},
			wantErr: "close dm-1/dm/name: mapper name is unavailable",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			name, err := readName(tc.file, mapperDeviceAt(1))
			if err == nil || name != "" || err.Error() != tc.wantErr {
				t.Fatalf("expected %q, got %q, %v", tc.wantErr, name, err)
			}
		})
	}
}

func TestReadNameReturnsTheTrimmedName(t *testing.T) {
	t.Parallel()

	name, err := readName(&fakeFile{reader: strings.NewReader(" " + mapperNameAt(2) + "\n\n")}, mapperDeviceAt(2))
	if err != nil || name != mapperNameAt(2) {
		t.Fatalf("expected the mapper name %q, got %q, %v", mapperNameAt(2), name, err)
	}
}

func TestLocationNamesTheDeviceOfAFault(t *testing.T) {
	t.Parallel()

	tests := []struct {
		current *fault
		want    string
	}{
		{current: &fault{device: blockDeviceAt(1), class: classBlock}, want: "Block I/O — " + blockDeviceAt(1)},
		{current: &fault{class: classBlock}, want: "Block I/O — unknown device"},
		{current: &fault{device: mapperDeviceAt(0), class: classFilesystem, firstName: mapperNameAt(0)}, want: "Filesystem — dm-0 (vg0-lv0)"},
		{current: &fault{device: mapperDeviceAt(5), class: classJournal}, want: "Journal — dm-5"},
		{current: &fault{device: mapperDeviceAt(3), class: classMapper, firstName: mapperNameAt(3)}, want: "Device mapper — dm-3 (vg3-lv3)"},
		{current: &fault{class: classMapper}, want: "Device mapper"},
		{current: &fault{class: classOther}, want: "Other"},
	}

	for _, tc := range tests {
		t.Run(tc.want, func(t *testing.T) {
			t.Parallel()

			if got := location(tc.current); got != tc.want {
				t.Fatalf("expected %q, got %q", tc.want, got)
			}
		})
	}
}

func TestVolumeFollowsTheMessageTheReportQuotes(t *testing.T) {
	t.Parallel()

	current := &fault{firstName: mapperNameAt(0), latestName: mapperNameAt(9)}
	if got := current.volume(); got != mapperNameAt(0) {
		t.Fatalf("expected the volume that was running when the episode opened %q, got %q", mapperNameAt(0), got)
	}

	current.next = startedAt.Add(time.Hour)
	if got := current.volume(); got != mapperNameAt(9) {
		t.Fatalf("expected the volume of the latest error %q, got %q", mapperNameAt(9), got)
	}
}

func TestReportsNameTheLogicalVolumeOfAMapperDevice(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	ctx := t.Context()
	writeMapperName(t, r.sink.namesDir, mapperDeviceAt(2), mapperNameAt(2))
	lookup := tableMessage(deviceNumberAt(2), "linear", "Device lookup failed (-ENOENT)")
	r.live(ctx, lookup)
	r.live(ctx, fsErrorAt(2, 2))

	messages := r.reportBurst(ctx)
	if len(messages) != 1 {
		t.Fatalf("expected one report for the burst, got %+v", messages)
	}
	want := "Time: 2026-12-19 23:40:28\n\n" +
		"Filesystem — dm-2 (vg2-lv2): 1 message, 23:39:58 - 23:39:58\n  " + fsErrorAt(2, 2) + "\n\n" +
		"Device mapper — dm-2 (vg2-lv2): 1 message, 23:39:58 - 23:39:58\n  " + lookup
	assertMessage(t, messages[0], errorTitle+serverName, want)
}

func TestObserveNamesTheVolumeThatRanWhenTheErrorHappened(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	ctx := t.Context()
	writeMapperName(t, r.sink.namesDir, mapperDeviceAt(0), mapperNameAt(0))
	r.live(ctx, fsErrorAt(0, 1))

	writeMapperName(t, r.sink.namesDir, mapperDeviceAt(0), mapperNameAt(9))
	messages := r.reportBurst(ctx)
	if len(messages) != 1 || !strings.Contains(messages[0].Body, "Filesystem — dm-0 (vg0-lv0): 1 message, ") {
		t.Fatalf("expected the volume name of the moment of the error, got %+v", messages)
	}

	r.advance(10 * time.Minute)
	r.live(ctx, fsErrorAt(0, 2))
	r.advance(testCooldown - 10*time.Minute)
	r.tick(ctx)
	messages = r.sender.messages()
	if len(messages) != 2 || !strings.Contains(messages[1].Body, "Filesystem — dm-0 (vg9-lv9): 1 message since the last report") {
		t.Fatalf("expected the summary to name the volume that produced the latest error, got %+v", messages)
	}
}

func TestObserveReportsAMapperDeviceWithoutItsVolumeName(t *testing.T) {
	t.Parallel()

	var logs syncedBuffer
	r := newRig(t)
	r.sink.namesDir = filepath.Join(t.TempDir(), "unmounted")
	r.sink.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ctx := t.Context()
	r.live(ctx, fsErrorAt(0, 1))

	messages := r.reportBurst(ctx)
	if len(messages) != 1 || !strings.Contains(messages[0].Body, "Filesystem — dm-0: 1 message, ") {
		t.Fatalf("expected the device without a volume name, got %+v", messages)
	}
	assertLogged(t, &logs, "mapper name is unavailable")
}
