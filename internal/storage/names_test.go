package storage

import (
	"errors"
	"os"
	"path"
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

func TestSysfsFixtureKeepsMapperDevicesOutsideTheBlockDirectory(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeMapperName(t, dir, mapperDeviceAt(0), mapperNameAt(0))

	file, err := os.OpenInRoot(filepath.Join(dir, sysBlockDir), path.Join(mapperDeviceAt(0), mapperNameFile))
	if err == nil {
		closeErr := file.Close()
		t.Fatalf("expected the device to stay outside %s, closed with %v", sysBlockDir, closeErr)
	}
	if !strings.Contains(err.Error(), "path escapes from parent") {
		t.Fatalf("expected the device link to escape %s, got %v", sysBlockDir, err)
	}
}

func TestMapperNameRefusesLinksOutsideSysfs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		target  string
		prepare func(t *testing.T, dir string)
		wantErr string
		escapes bool
	}{
		{name: "link above the sysfs root", target: "../../outside/dm-0", escapes: true},
		{name: "absolute link", target: "/dm-0", escapes: true},
		{name: "dangling link", target: "../devices/virtual/block/dm-9", wantErr: "no such file or directory"},
		{name: "link to a regular file", target: "../devices/virtual/block/dm-1/dm/name", prepare: func(t *testing.T, dir string) {
			writeMapperName(t, dir, mapperDeviceAt(1), mapperNameAt(1))
		}, wantErr: "not a directory"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			if tc.prepare != nil {
				tc.prepare(t, dir)
			}
			if err := linkMapperDeviceTo(dir, mapperDeviceAt(0), tc.target); err != nil {
				t.Fatalf("prepare the device link: %v", err)
			}

			name, err := mapperName(dir, mapperDeviceAt(0))
			wantErr := tc.wantErr
			if tc.escapes {
				wantErr = "path escapes from parent"
			}
			if err == nil || name != "" || !strings.Contains(err.Error(), wantErr) {
				t.Fatalf("expected an error containing %q, got %q, %v", wantErr, name, err)
			}
		})
	}
}

func TestMapperNameAcceptsTheLongestName(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	long := strings.Repeat("v", mapperNameLimit)
	writeMapperName(t, dir, mapperDeviceAt(1), long)

	name, err := mapperName(dir, mapperDeviceAt(1))
	if err != nil || name != long {
		t.Fatalf("expected a %d-byte mapper name, got %q, %v", mapperNameLimit, name, err)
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
			linkMapperDevice(t, dir, device)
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
		{name: "second newline", device: mapperDeviceAt(9), prepare: func(t *testing.T, dir, device string) {
			writeMapperNameFile(t, dir, device, mapperNameAt(9)+"\n\n")
		}, wantErr: "dm-9/dm/name holds \"vg9-lv9"},
		{name: "space before the name", device: mapperDeviceAt(10), prepare: func(t *testing.T, dir, device string) {
			writeMapperName(t, dir, device, " "+mapperNameAt(10))
		}, wantErr: `holds " vg10-lv10" instead of a mapper name`},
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

func TestReadNameAcceptsOnlyANameAndItsNewline(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("v", mapperNameLimit)
	tests := []struct {
		name    string
		content string
		want    string
		wantErr bool
	}{
		{name: "name with its newline", content: mapperNameAt(2) + "\n", want: mapperNameAt(2)},
		{name: "name without its newline", content: mapperNameAt(2), want: mapperNameAt(2)},
		{name: "longest name with its newline", content: long + "\n", want: long},
		{name: "bytes after the newline", content: long + "\nx", wantErr: true},
		{name: "newline after the newline", content: mapperNameAt(2) + "\n\n", wantErr: true},
		{name: "space before the name", content: " " + mapperNameAt(2) + "\n", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			name, err := readName(&fakeFile{reader: strings.NewReader(tc.content)}, mapperDeviceAt(2))
			if tc.wantErr {
				if err == nil || name != "" {
					t.Fatalf("expected the content to be rejected, got %q, %v", name, err)
				}
				return
			}
			if err != nil || name != tc.want {
				t.Fatalf("expected the mapper name %q, got %q, %v", tc.want, name, err)
			}
		})
	}
}

func TestVolumeNameReadsAMapperNameOncePerCacheWindow(t *testing.T) {
	r := newRig(t)
	writeMapperName(t, r.sink.namesDir, mapperDeviceAt(0), mapperNameAt(0))
	countRootOpens(t)

	now := r.now()
	for range 3 {
		if got := r.sink.volumeName(mapperDeviceAt(0), now); got != mapperNameAt(0) {
			t.Fatalf("expected the mapper name %q, got %q", mapperNameAt(0), got)
		}
	}
	if got := rootOpens.Load(); got != 1 {
		t.Fatalf("expected one lookup for errors on one device within a second, got %d", got)
	}

	r.sink.volumeName(mapperDeviceAt(0), now.Add(nameCacheTTL))
	if got := rootOpens.Load(); got != 2 {
		t.Fatalf("expected the expired cache entry to be looked up again, got %d lookups", got)
	}
}

func TestVolumeNameTrustsACacheEntryOnlyWithinItsWindow(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		want   string
		offset time.Duration
	}{
		{name: "just before the window ends", want: mapperNameAt(0), offset: nameCacheTTL - time.Nanosecond},
		{name: "when the window ends", want: mapperNameAt(9), offset: nameCacheTTL},
		{name: "after the clock stepped back", want: mapperNameAt(9), offset: -time.Nanosecond},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t)
			device := mapperDeviceAt(0)
			writeMapperName(t, r.sink.namesDir, device, mapperNameAt(0))
			now := r.now()
			r.sink.volumeName(device, now)
			writeMapperName(t, r.sink.namesDir, device, mapperNameAt(9))

			if got := r.sink.volumeName(device, now.Add(tc.offset)); got != tc.want {
				t.Fatalf("expected the mapper name %q, got %q", tc.want, got)
			}
		})
	}
}

func TestVolumeNameSkipsOtherDevices(t *testing.T) {
	r := newRig(t)
	countRootOpens(t)

	if got := r.sink.volumeName(blockDeviceAt(0), r.now()); got != "" || rootOpens.Load() != 0 || len(r.sink.nameCache) != 0 {
		t.Fatalf("expected no lookup for an ordinary device, got %q, %d lookups, %d cache entries", got, rootOpens.Load(), len(r.sink.nameCache))
	}
}

func TestVolumeNameCachesAFailedLookup(t *testing.T) {
	var logs syncedBuffer
	r := newRig(t)
	r.sink.logger = debugLogger(&logs)
	countRootOpens(t)

	now := r.now()
	for range 3 {
		if got := r.sink.volumeName(mapperDeviceAt(4), now); got != "" {
			t.Fatalf("expected no mapper name for a missing device, got %q", got)
		}
	}
	if got := rootOpens.Load(); got != 1 {
		t.Fatalf("expected one lookup for a missing device within a second, got %d", got)
	}
	if warnings, debugs := nameFailureLogs(&logs); warnings != 0 || debugs != 1 {
		t.Fatalf("expected one debug line for a missing device, got %d warnings and %d debug lines", warnings, debugs)
	}
}

func TestVolumeNameKeepsItsCacheBounded(t *testing.T) {
	r := newRig(t)
	countRootOpens(t)

	now := r.now()
	for index := range maxNameCacheSize {
		r.sink.volumeName(mapperDeviceAt(index), now)
	}
	if got := len(r.sink.nameCache); got != maxNameCacheSize {
		t.Fatalf("expected the cache to hold %d devices, got %d", maxNameCacheSize, got)
	}

	uncached := mapperDeviceAt(maxNameCacheSize)
	r.sink.volumeName(uncached, now)
	r.sink.volumeName(uncached, now)
	if got := rootOpens.Load(); got != maxNameCacheSize+2 {
		t.Fatalf("expected the device beyond the cache limit to be looked up every time, got %d lookups", got)
	}
	if got := len(r.sink.nameCache); got != maxNameCacheSize {
		t.Fatalf("expected a full cache to stay at %d entries while nothing expired, got %d", maxNameCacheSize, got)
	}

	r.sink.volumeName(mapperDeviceAt(maxNameCacheSize+1), now.Add(nameCacheTTL))
	if got := len(r.sink.nameCache); got != 1 {
		t.Fatalf("expected the expired entries to make room for one device, got %d entries", got)
	}
}

func TestVolumeNameKeepsAMissingDeviceAtDebug(t *testing.T) {
	var logs syncedBuffer
	r := newRig(t)
	r.sink.logger = debugLogger(&logs)

	now := r.now()
	r.sink.volumeName(mapperDeviceAt(1), now)
	r.sink.volumeName(mapperDeviceAt(1), now.Add(nameCacheTTL))
	if warnings, debugs := nameFailureLogs(&logs); warnings != 0 || debugs != 2 {
		t.Fatalf("expected a missing device to stay at debug, got %d warnings and %d debug lines", warnings, debugs)
	}
}

func TestVolumeNameReportsTheFirstUnexpectedFailureOnce(t *testing.T) {
	var logs syncedBuffer
	r := newRig(t)
	r.sink.logger = debugLogger(&logs)
	broken, spare := mapperDeviceAt(2), mapperDeviceAt(3)
	writeMapperName(t, r.sink.namesDir, broken, "bad name")
	writeMapperName(t, r.sink.namesDir, spare, "worse name")

	now := r.now()
	r.sink.volumeName(broken, now)
	if warnings, debugs := nameFailureLogs(&logs); warnings != 1 || debugs != 0 {
		t.Fatalf("expected the first unexpected failure to be warned about, got %d warnings and %d debug lines", warnings, debugs)
	}

	r.sink.volumeName(broken, now.Add(nameCacheTTL))
	r.sink.volumeName(spare, now.Add(nameCacheTTL))
	r.sink.volumeName(mapperDeviceAt(4), now.Add(nameCacheTTL))
	if warnings, debugs := nameFailureLogs(&logs); warnings != 1 || debugs != 3 {
		t.Fatalf("expected later failures to stay at debug, got %d warnings and %d debug lines", warnings, debugs)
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

func TestObserveReadsAMapperNameOnceWhileErrorsStorm(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	writeMapperName(t, r.sink.namesDir, mapperDeviceAt(6), mapperNameAt(6))
	countRootOpens(t)

	for range 50 {
		r.live(ctx, fsErrorAt(6, 1))
	}
	if got := rootOpens.Load(); got != 1 {
		t.Fatalf("expected one lookup for a storm on one device, got %d", got)
	}

	messages := r.reportBurst(ctx)
	if len(messages) != 1 || !strings.Contains(messages[0].Body, "Filesystem — dm-6 (vg6-lv6): 50 messages, ") {
		t.Fatalf("expected the storm to be reported with its volume name, got %+v", messages)
	}
}

func TestObserveReportsAMapperDeviceWithoutItsVolumeName(t *testing.T) {
	t.Parallel()

	var logs syncedBuffer
	r := newRig(t)
	r.sink.namesDir = filepath.Join(t.TempDir(), "unmounted")
	r.sink.logger = debugLogger(&logs)
	ctx := t.Context()
	r.live(ctx, fsErrorAt(0, 1))

	messages := r.reportBurst(ctx)
	if len(messages) != 1 || !strings.Contains(messages[0].Body, "Filesystem — dm-0: 1 message, ") {
		t.Fatalf("expected the device without a volume name, got %+v", messages)
	}
	assertLogged(t, &logs, "mapper name is unavailable")
	if warnings, _ := nameFailureLogs(&logs); warnings != 0 {
		t.Fatalf("expected a device without a sysfs entry to stay at debug, got %d warnings", warnings)
	}
}
