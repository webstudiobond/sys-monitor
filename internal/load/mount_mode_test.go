package load

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/config"
	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/state"
)

var modeStartedAt = time.Date(2026, time.June, 1, 12, 0, 0, 0, time.UTC)

const modeInterval = 30 * time.Second

func modePath(index int) string {
	return "/mnt/vol" + strconv.Itoa(index)
}

func modeMount(index int) config.DiskMountConfig {
	return config.DiskMountConfig{Path: modePath(index)}
}

func snapshotMountAt(index int) string {
	return "/mnt/snapshot" + strconv.Itoa(index)
}

func volumeDeviceAt(index int) string {
	return fmt.Sprintf("/dev/sd%c1", 'a'+index)
}

func volumeEntry(index int, superOptions string) mountEntry {
	return mountEntry{root: "/", fsType: "ext4", source: volumeDeviceAt(index), superOptions: superOptions}
}

func writableEntry(index int) mountEntry {
	return volumeEntry(index, "rw,errors=remount-ro")
}

func readonlyEntry(index int) mountEntry {
	return volumeEntry(index, "ro,errors=remount-ro")
}

func readOnlyBody(at, device, options, current string) string {
	return "Time: 2026-06-01 " + at + "\nMount: " + modePath(1) + "\nFilesystem: ext4 on " + device + "\n" + options + "\nState: " + current
}

func assertReadOnlyAlert(t *testing.T, message notify.Message, body string) {
	t.Helper()

	if message.Category != notify.CategoryStorage || message.Title != "🔒 Read-Only Filesystem: srv" || message.Body != body {
		t.Fatalf("unexpected read-only alert %+v", message)
	}
}

type modesRig struct {
	monitor    *MountModes
	sink       *recordedNotifier
	entries    map[string]mountEntry
	readErr    error
	loadErr    error
	persistErr error
	saved      state.State
	persists   int
	reads      int
}

func newModesRig(t *testing.T, mounts ...config.DiskMountConfig) *modesRig {
	t.Helper()

	r := &modesRig{sink: &recordedNotifier{}, entries: make(map[string]mountEntry, len(mounts))}
	r.monitor = NewMountModes(config.DiskConfig{
		Mounts:   mounts,
		ReadOnly: config.ReadOnlyConfig{Enabled: true, CheckInterval: modeInterval},
	}, "srv", filepath.Join(t.TempDir(), "state.json"))
	r.monitor.read = func() (map[string]mountEntry, error) {
		r.reads++
		return r.entries, r.readErr
	}
	r.monitor.load = func(string) (state.State, error) {
		return r.saved, r.loadErr
	}
	r.monitor.persist = func(_ string, mutate func(*state.State)) error {
		r.persists++
		if r.persistErr != nil {
			return r.persistErr
		}
		mutate(&r.saved)
		return nil
	}
	return r
}

func (r *modesRig) checkAt(t *testing.T, offset time.Duration) {
	t.Helper()

	r.monitor.Check(t.Context(), r.sink, modeStartedAt.Add(offset))
}

func TestNewMountModesSkipsMountsDeclaredReadOnly(t *testing.T) {
	t.Parallel()

	mounts := []config.DiskMountConfig{modeMount(1), {Path: snapshotMountAt(1), ReadOnly: true}, {Path: snapshotMountAt(2), ReadOnly: true}}
	monitor := NewMountModes(config.DiskConfig{Mounts: mounts, ReadOnly: config.ReadOnlyConfig{Enabled: true, CheckInterval: 45 * time.Second}}, "srv", "state.json")
	if monitor.Interval() != 45*time.Second || !monitor.Active() {
		t.Fatalf("expected a running monitor with its own interval, got %+v", monitor)
	}
	if !slices.Equal(monitor.mounts, []config.DiskMountConfig{modeMount(1)}) {
		t.Fatalf("expected only the writable mounts to be watched, got %+v", monitor.mounts)
	}
	if monitor.read == nil || monitor.load == nil || monitor.persist == nil {
		t.Fatalf("expected the monitor to read the mount table and the state on its own, got %+v", monitor)
	}

	switchedOff := NewMountModes(config.DiskConfig{Mounts: mounts}, "srv", "state.json")
	nothingToWatch := NewMountModes(config.DiskConfig{
		Mounts:   mounts[1:],
		ReadOnly: config.ReadOnlyConfig{Enabled: true, CheckInterval: modeInterval},
	}, "srv", "state.json")
	if switchedOff.Active() || nothingToWatch.Active() {
		t.Fatalf("expected a switched off monitor and one without writable mounts to stay idle, got %+v and %+v", switchedOff, nothingToWatch)
	}
}

func TestMountModesCheckIgnoresWritableFilesystems(t *testing.T) {
	t.Parallel()

	r := newModesRig(t, modeMount(1), modeMount(2))
	r.entries = map[string]mountEntry{modePath(1): writableEntry(1), modePath(2): volumeEntry(2, "rw")}
	r.checkAt(t, 0)
	r.checkAt(t, modeInterval)

	if len(r.sink.msgs) != 0 || r.persists != 0 {
		t.Fatalf("expected writable filesystems to stay unreported, got %+v and %d saves", r.sink.msgs, r.persists)
	}
}

func TestMountModesReportsATransitionToReadOnlyOnce(t *testing.T) {
	t.Parallel()

	r := newModesRig(t, modeMount(1))
	r.entries = map[string]mountEntry{modePath(1): writableEntry(1)}
	r.checkAt(t, 0)

	r.entries[modePath(1)] = readonlyEntry(1)
	r.checkAt(t, modeInterval)
	r.checkAt(t, 2*modeInterval)
	r.checkAt(t, time.Hour)

	if len(r.sink.msgs) != 1 {
		t.Fatalf("expected one alert for the transition, got %+v", r.sink.msgs)
	}
	want := readOnlyBody("12:00:30", volumeDeviceAt(1), "Options: ro,errors=remount-ro", "remounted read-only, writable at 12:00:00")
	assertReadOnlyAlert(t, r.sink.msgs[0], want)
	if r.sink.msgs[0].ID == "" {
		t.Fatalf("expected the alert to carry an idempotency key, got %+v", r.sink.msgs[0])
	}
	if !slices.Equal(r.saved.ReadOnlyMounts, []string{modePath(1)}) || r.persists != 1 {
		t.Fatalf("expected the reported mount to be saved once, got %+v and %d saves", r.saved.ReadOnlyMounts, r.persists)
	}
}

func TestMountModesReportsAFilesystemReadOnlyWhenFirstObserved(t *testing.T) {
	t.Parallel()

	r := newModesRig(t, modeMount(1))
	r.entries = map[string]mountEntry{modePath(1): {root: "/", fsType: "zfs", superOptions: "ro"}}
	r.checkAt(t, 0)
	r.checkAt(t, modeInterval)

	if len(r.sink.msgs) != 1 {
		t.Fatalf("expected one alert for a filesystem that is already read-only, got %+v", r.sink.msgs)
	}
	want := "Time: 2026-06-01 12:00:00\nMount: " + modePath(1) + "\nFilesystem: zfs\nOptions: ro\nState: read-only when first observed"
	if message := r.sink.msgs[0]; message.Body != want {
		t.Fatalf("expected %q, got %q", want, message.Body)
	}
}

func TestMountModesReportsEveryWatchedMount(t *testing.T) {
	t.Parallel()

	r := newModesRig(t, modeMount(2), modeMount(1), modeMount(3))
	r.entries = map[string]mountEntry{modePath(1): readonlyEntry(1), modePath(2): readonlyEntry(2), modePath(3): writableEntry(3)}
	r.checkAt(t, 0)

	if len(r.sink.msgs) != 2 {
		t.Fatalf("expected one alert per read-only mount, got %+v", r.sink.msgs)
	}
	want := "Time: 2026-06-01 12:00:00\nMount: " + modePath(2) + "\nFilesystem: ext4 on " + volumeDeviceAt(2) +
		"\nOptions: ro,errors=remount-ro\nState: read-only when first observed"
	if r.sink.msgs[0].Body != want {
		t.Fatalf("expected the mounts to be reported in configuration order, got %q", r.sink.msgs[0].Body)
	}
	if !slices.Equal(r.saved.ReadOnlyMounts, []string{modePath(1), modePath(2)}) || r.persists != 2 {
		t.Fatalf("expected every reported mount to be saved, got %+v and %d saves", r.saved.ReadOnlyMounts, r.persists)
	}
}

func TestMountModesStaysQuietAfterARestartUntilTheFilesystemRecovers(t *testing.T) {
	logs := useRecordedLog(t)

	r := newModesRig(t, modeMount(1))
	r.saved.ReadOnlyMounts = []string{modePath(1), "/mnt/gone"}
	r.entries = map[string]mountEntry{modePath(1): readonlyEntry(1)}
	r.checkAt(t, 0)
	if len(r.sink.msgs) != 0 {
		t.Fatalf("expected a restart not to repeat the alert of a filesystem that is still read-only, got %+v", r.sink.msgs)
	}

	r.entries[modePath(1)] = writableEntry(1)
	r.checkAt(t, modeInterval)
	if len(r.sink.msgs) != 0 || r.saved.ReadOnlyMounts != nil || r.persists != 1 {
		t.Fatalf("expected the recovery to clear the saved mounts without an alert, got %+v and %d saves", r.saved.ReadOnlyMounts, r.persists)
	}
	if !strings.Contains(logs.String(), "filesystem is writable again") {
		t.Fatalf("expected the recovery to be logged, got %q", logs.String())
	}

	r.entries[modePath(1)] = readonlyEntry(1)
	r.checkAt(t, 2*modeInterval)
	if len(r.sink.msgs) != 1 {
		t.Fatalf("expected the next transition to be reported again, got %+v", r.sink.msgs)
	}
	if want := "State: remounted read-only, writable at 12:00:30"; !strings.HasSuffix(r.sink.msgs[0].Body, want) {
		t.Fatalf("expected the alert to end with %q, got %q", want, r.sink.msgs[0].Body)
	}
}

func TestMountModesKeepsTheReportedStateWhenItCannotBeSaved(t *testing.T) {
	logs := useRecordedLog(t)

	r := newModesRig(t, modeMount(1))
	r.persistErr = errors.New("write state.json: read-only file system")
	r.entries = map[string]mountEntry{modePath(1): readonlyEntry(1)}
	r.checkAt(t, 0)
	r.checkAt(t, modeInterval)
	r.checkAt(t, time.Hour)

	if len(r.sink.msgs) != 1 || r.sink.calls != 1 {
		t.Fatalf("expected a single alert although the state cannot be saved, got %+v and %d attempts", r.sink.msgs, r.sink.calls)
	}
	if !strings.Contains(logs.String(), "read-only mounts cannot be saved") || !strings.Contains(logs.String(), "read-only file system") {
		t.Fatalf("expected the failed save to be reported once, got %q", logs.String())
	}
}

func TestMountModesRetriesAnUndeliveredAlertWithBackoff(t *testing.T) {
	t.Parallel()

	r := newModesRig(t, modeMount(1))
	r.sink.err = errors.New("notification channel is down")
	r.entries = map[string]mountEntry{modePath(1): readonlyEntry(1)}
	r.checkAt(t, 0)

	steps := []struct {
		offset time.Duration
		calls  int
	}{
		{offset: 29 * time.Second, calls: 1},
		{offset: 30 * time.Second, calls: 2},
		{offset: 89 * time.Second, calls: 2},
		{offset: 90 * time.Second, calls: 3},
		{offset: 209 * time.Second, calls: 3},
		{offset: 210 * time.Second, calls: 4},
		{offset: 449 * time.Second, calls: 4},
		{offset: 450 * time.Second, calls: 5},
		{offset: 749 * time.Second, calls: 5},
		{offset: 750 * time.Second, calls: 6},
		{offset: 1049 * time.Second, calls: 6},
		{offset: 1050 * time.Second, calls: 7},
		{offset: 1349 * time.Second, calls: 7},
		{offset: 1350 * time.Second, calls: 8},
	}
	for _, step := range steps {
		r.checkAt(t, step.offset)
		if r.sink.calls != step.calls {
			t.Fatalf("at %s: expected %d attempts, got %d", step.offset, step.calls, r.sink.calls)
		}
	}
	if r.persists != 0 {
		t.Fatalf("expected no saved state while nothing was delivered, got %d saves", r.persists)
	}

	r.sink.err = nil
	r.checkAt(t, 1649*time.Second)
	if r.sink.calls != 8 {
		t.Fatalf("expected the backoff to hold after the channel is back, got %d attempts", r.sink.calls)
	}
	r.checkAt(t, 1650*time.Second)
	if len(r.sink.msgs) != 1 || r.sink.calls != 9 {
		t.Fatalf("expected the alert to be delivered once the channel is back, got %+v and %d attempts", r.sink.msgs, r.sink.calls)
	}
	if want := "Time: 2026-06-01 12:00:00\n"; !strings.HasPrefix(r.sink.msgs[0].Body, want) {
		t.Fatalf("expected the delivered alert to keep the time of the detection, got %q", r.sink.msgs[0].Body)
	}
	if !slices.Equal(r.saved.ReadOnlyMounts, []string{modePath(1)}) || r.persists != 1 {
		t.Fatalf("expected the delivered alert to be saved, got %+v and %d saves", r.saved.ReadOnlyMounts, r.persists)
	}

	r.checkAt(t, 1700*time.Second)
	if r.sink.calls != 9 {
		t.Fatalf("expected no further attempt after the delivery, got %d attempts", r.sink.calls)
	}
}

func TestMountModesDropsAnAlertWhenTheFilesystemRecoversBeforeDelivery(t *testing.T) {
	logs := useRecordedLog(t)

	r := newModesRig(t, modeMount(1))
	r.sink.err = errors.New("notification channel is down")
	r.entries = map[string]mountEntry{modePath(1): writableEntry(1)}
	r.checkAt(t, 0)

	r.entries[modePath(1)] = readonlyEntry(1)
	r.checkAt(t, modeInterval)
	if r.sink.calls != 1 {
		t.Fatalf("expected the alert to be attempted once, got %d attempts", r.sink.calls)
	}

	r.entries[modePath(1)] = writableEntry(1)
	r.checkAt(t, modeInterval+10*time.Second)
	if !strings.Contains(logs.String(), "filesystem is writable again before its read-only alert was delivered") {
		t.Fatalf("expected the dropped alert to be logged, got %q", logs.String())
	}

	r.sink.err = nil
	r.checkAt(t, 3*modeInterval)
	if r.sink.calls != 1 || len(r.sink.msgs) != 0 {
		t.Fatalf("expected the recovered filesystem not to be reported, got %d attempts and %+v", r.sink.calls, r.sink.msgs)
	}

	r.entries[modePath(1)] = readonlyEntry(1)
	r.checkAt(t, 4*modeInterval)
	if len(r.sink.msgs) != 1 || r.sink.calls != 2 {
		t.Fatalf("expected the new transition to be reported, got %+v and %d attempts", r.sink.msgs, r.sink.calls)
	}
	want := readOnlyBody("12:02:00", volumeDeviceAt(1), "Options: ro,errors=remount-ro", "remounted read-only, writable at 12:01:30")
	assertReadOnlyAlert(t, r.sink.msgs[0], want)
}

func TestMountModesToleratesAnUnreadableMountTable(t *testing.T) {
	logs := useRecordedLog(t)

	r := newModesRig(t, modeMount(1))
	r.readErr = errors.New("open mountinfo: permission denied")
	r.checkAt(t, 0)
	r.checkAt(t, modeInterval)
	if r.reads != 2 || len(r.sink.msgs) != 0 || r.persists != 0 || strings.Count(logs.String(), "mount table cannot be read") != 1 {
		t.Fatalf("expected one warning for an unreadable mount table, got %d reads, %+v, %d saves and %q",
			r.reads, r.sink.msgs, r.persists, logs.String())
	}

	r.readErr = nil
	r.entries = map[string]mountEntry{modePath(1): readonlyEntry(1)}
	r.checkAt(t, 2*modeInterval)
	if len(r.sink.msgs) != 1 {
		t.Fatalf("expected the monitor to resume once the mount table is readable, got %+v", r.sink.msgs)
	}

	r.readErr = errors.New("open mountinfo: permission denied")
	r.checkAt(t, 3*modeInterval)
	if strings.Count(logs.String(), "mount table cannot be read") != 2 {
		t.Fatalf("expected a later outage to be warned about again, got %q", logs.String())
	}
}

func TestMountModesWarnsOnceAboutAMountMissingFromTheMountTable(t *testing.T) {
	logs := useRecordedLog(t)

	r := newModesRig(t, modeMount(1), modeMount(2))
	r.entries = map[string]mountEntry{modePath(2): readonlyEntry(2)}
	r.checkAt(t, 0)
	r.checkAt(t, modeInterval)
	if strings.Count(logs.String(), "is not listed in the mount table") != 1 || len(r.sink.msgs) != 1 {
		t.Fatalf("expected one warning for the vanished mount and an alert for the other one, got %q and %+v", logs.String(), r.sink.msgs)
	}

	r.entries[modePath(1)] = writableEntry(1)
	r.checkAt(t, 2*modeInterval)
	delete(r.entries, modePath(1))
	r.checkAt(t, 3*modeInterval)
	if strings.Count(logs.String(), "is not listed in the mount table") != 2 {
		t.Fatalf("expected the mount to be warned about again after it returns and vanishes, got %q", logs.String())
	}
}

func TestMountModesIgnoresAMountHiddenByAPlaceholder(t *testing.T) {
	logs := useRecordedLog(t)

	r := newModesRig(t, modeMount(1), modeMount(2))
	r.entries = map[string]mountEntry{
		modePath(1): {root: inaccessibleRoot + "dir", fsType: "devtmpfs", source: "devtmpfs", superOptions: "ro"},
		modePath(2): readonlyEntry(2),
	}
	r.checkAt(t, 0)
	r.checkAt(t, modeInterval)

	if len(r.sink.msgs) != 1 || !strings.Contains(r.sink.msgs[0].Body, "Mount: "+modePath(2)+"\n") {
		t.Fatalf("expected only the real filesystem to be reported, got %+v", r.sink.msgs)
	}
	if got := strings.Count(logs.String(), "the systemd sandbox hides it behind a placeholder"); got != 1 {
		t.Fatalf("expected one warning for the hidden mount, got %d in %q", got, logs.String())
	}
	if !slices.Equal(r.saved.ReadOnlyMounts, []string{modePath(2)}) {
		t.Fatalf("expected only the real filesystem to be saved, got %q", r.saved.ReadOnlyMounts)
	}
}

func TestMountModesReportsEvenWhenTheStateIsUnreadable(t *testing.T) {
	logs := useRecordedLog(t)

	r := newModesRig(t, modeMount(1))
	r.loadErr = errors.New("state file is corrupt")
	r.saved.ReadOnlyMounts = []string{modePath(1)}
	r.entries = map[string]mountEntry{modePath(1): readonlyEntry(1)}
	r.checkAt(t, 0)

	if len(r.sink.msgs) != 1 {
		t.Fatalf("expected a filesystem that is read-only to be reported without the saved state, got %+v", r.sink.msgs)
	}
	if !strings.Contains(logs.String(), "read-only mounts could not be loaded") {
		t.Fatalf("expected the unreadable state to be reported, got %q", logs.String())
	}
}

func TestMountModesWorksWithoutAStatePath(t *testing.T) {
	t.Parallel()

	monitor := NewMountModes(config.DiskConfig{
		Mounts:   []config.DiskMountConfig{modeMount(1)},
		ReadOnly: config.ReadOnlyConfig{Enabled: true, CheckInterval: modeInterval},
	}, "srv", "")
	sink := &recordedNotifier{}
	monitor.read = func() (map[string]mountEntry, error) {
		return map[string]mountEntry{modePath(1): readonlyEntry(1)}, nil
	}
	monitor.Check(t.Context(), sink, modeStartedAt)
	monitor.Check(t.Context(), sink, modeStartedAt.Add(modeInterval))

	if len(sink.msgs) != 1 {
		t.Fatalf("expected the monitor to report without a state file, got %+v", sink.msgs)
	}
}

func TestMountModesCheckDoesNothingWithoutWatches(t *testing.T) {
	t.Parallel()

	monitor := NewMountModes(config.DiskConfig{
		Mounts:   []config.DiskMountConfig{{Path: snapshotMountAt(3), ReadOnly: true}},
		ReadOnly: config.ReadOnlyConfig{Enabled: true, CheckInterval: modeInterval},
	}, "srv", "state.json")
	monitor.read = func() (map[string]mountEntry, error) {
		t.Error("expected the mount table to stay unread without watches")
		return nil, errors.New("the mount table must stay unread")
	}
	monitor.load = func(string) (state.State, error) {
		t.Error("expected the state to stay unread without watches")
		return state.State{}, errors.New("the state must stay unread")
	}
	monitor.Check(t.Context(), &recordedNotifier{}, modeStartedAt)
}

func TestMountModesSurvivesARestartThroughTheStateFile(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.json")
	settings := config.DiskConfig{
		Mounts:   []config.DiskMountConfig{modeMount(1), modeMount(2)},
		ReadOnly: config.ReadOnlyConfig{Enabled: true, CheckInterval: modeInterval},
	}
	entries := map[string]mountEntry{modePath(1): readonlyEntry(1), modePath(2): writableEntry(2)}
	read := func() (map[string]mountEntry, error) { return entries, nil }

	first := NewMountModes(settings, "srv", path)
	first.read = read
	sink := &recordedNotifier{}
	first.Check(t.Context(), sink, modeStartedAt)
	if len(sink.msgs) != 1 {
		t.Fatalf("expected the read-only mount to be reported by the first run, got %+v", sink.msgs)
	}

	restarted := NewMountModes(settings, "srv", path)
	restarted.read = read
	sink = &recordedNotifier{}
	restarted.Check(t.Context(), sink, modeStartedAt.Add(modeInterval))
	if len(sink.msgs) != 0 {
		t.Fatalf("expected the second run to keep the reported mount, got %+v", sink.msgs)
	}

	entries[modePath(1)] = writableEntry(1)
	restarted.Check(t.Context(), sink, modeStartedAt.Add(2*modeInterval))
	saved, err := state.Load(path)
	if err != nil || saved.ReadOnlyMounts != nil {
		t.Fatalf("expected the recovery to clear the state file, got %+v, %v", saved.ReadOnlyMounts, err)
	}
}

func TestReadOnlyMessageSanitisesTheMountDetails(t *testing.T) {
	t.Parallel()

	entry := mountEntry{
		fsType:       "ex\x1b[31mt4",
		source:       "/dev/mapper/vg0-da\nta",
		superOptions: "rw,\x00errors=remount-ro",
	}
	want := "Time: 2026-06-01 12:00:00\nMount: " + modePath(1) + "\nFilesystem: ex\\x1b[31mt4 on /dev/mapper/vg0-da\\x0ata" +
		"\nOptions: rw,\\x00errors=remount-ro\nState: remounted read-only, writable at 11:59:30"
	assertReadOnlyAlert(t, readOnlyMessage("srv", modePath(1), entry, modeStartedAt, modeStartedAt.Add(-modeInterval)), want)

	cut := readOnlyMessage("srv", modePath(1), mountEntry{
		fsType:       "f2fs",
		source:       strings.Repeat("s", maxSourceBytes+10),
		superOptions: strings.Repeat("o", maxOptionsBytes+10),
	}, modeStartedAt, time.Time{})
	if !strings.Contains(cut.Body, "Filesystem: f2fs on "+strings.Repeat("s", maxSourceBytes)) ||
		!strings.Contains(cut.Body, "\nOptions: "+strings.Repeat("o", maxOptionsBytes)+"\nState: read-only when first observed") {
		t.Fatalf("expected the device and the options to be cut, got %q", cut.Body)
	}

	bidi := readOnlyMessage("srv", "/mnt/a\u202eb\nc", mountEntry{fsType: "xfs", superOptions: "ro"}, modeStartedAt, time.Time{})
	if !strings.Contains(bidi.Body, "Mount: /mnt/a\\u202eb\\x0ac\n") {
		t.Fatalf("expected mount path control and bidi characters to be escaped, got %q", bidi.Body)
	}
}

func TestMountModesContinuesProcessingOtherMountsAfterSendFailure(t *testing.T) {
	logs := useRecordedLog(t)

	r := newModesRig(t, modeMount(1), modeMount(2), modeMount(3))
	r.saved.ReadOnlyMounts = []string{modePath(2)}
	r.entries = map[string]mountEntry{
		modePath(1): readonlyEntry(1),
		modePath(2): readonlyEntry(2),
		modePath(3): writableEntry(3),
	}
	r.checkAt(t, 0)
	if r.sink.calls != 1 {
		t.Fatalf("expected initial alert for mount 1, got %d calls", r.sink.calls)
	}

	r.sink.err = errors.New("channel offline")
	r.entries[modePath(1)] = writableEntry(1)
	r.checkAt(t, modeInterval)
	r.entries[modePath(1)] = readonlyEntry(1)
	r.entries[modePath(2)] = writableEntry(2)
	r.entries[modePath(3)] = readonlyEntry(3)
	r.checkAt(t, 2*modeInterval)

	if r.sink.calls != 2 {
		t.Fatalf("expected only mount 1 to attempt delivery while mount 3 stays blocked in the same pass, got %d calls", r.sink.calls)
	}
	if !strings.Contains(logs.String(), "filesystem is writable again") {
		t.Fatalf("expected mount 2 recovery to be logged in the same pass after mount 1 failed, got %q", logs.String())
	}

	r.sink.err = nil
	r.entries[modePath(1)] = writableEntry(1)
	r.checkAt(t, 2*modeInterval+10*time.Second)
	if r.monitor.attempts != 0 || !r.monitor.retryAt.IsZero() {
		t.Fatalf("expected empty undelivered queue to reset backoff, got attempts=%d retryAt=%s", r.monitor.attempts, r.monitor.retryAt)
	}
	if r.sink.calls != 3 || !strings.Contains(r.sink.msgs[len(r.sink.msgs)-1].Body, "Mount: "+modePath(3)+"\n") {
		t.Fatalf("expected mount 3 to send immediately inside mount 1 backoff window after reset, got calls=%d msgs=%+v", r.sink.calls, r.sink.msgs)
	}
}

func TestMountModesRetriesDirtySaveAndLogsTransitions(t *testing.T) {
	logs := useRecordedLog(t)

	r := newModesRig(t, modeMount(1))
	r.persistErr = errors.New("disk full")
	r.entries = map[string]mountEntry{modePath(1): readonlyEntry(1)}
	r.checkAt(t, 0)
	r.checkAt(t, modeInterval)

	if !r.monitor.dirty || r.persists != 2 {
		t.Fatalf("expected dirty save to retry on next check, got dirty=%v persists=%d", r.monitor.dirty, r.persists)
	}
	if got := strings.Count(logs.String(), "read-only mounts cannot be saved"); got != 1 {
		t.Fatalf("expected a single warn log for repeated save failures, got %d in %q", got, logs.String())
	}

	r.persistErr = nil
	r.checkAt(t, 2*modeInterval)
	if r.monitor.dirty || r.persists != 3 {
		t.Fatalf("expected dirty save to clear on success, got dirty=%v persists=%d", r.monitor.dirty, r.persists)
	}
	if !strings.Contains(logs.String(), "read-only mounts saved after previous write failure") {
		t.Fatalf("expected recovery info log after save succeeds, got %q", logs.String())
	}
}

func TestMountModesRetriesTransientLoadAndUnionsSavedMounts(t *testing.T) {
	logs := useRecordedLog(t)

	r := newModesRig(t, modeMount(1), modeMount(2))
	r.loadErr = errors.New("temporary read error")
	r.persistErr = errors.New("temporary write error")
	r.saved.ReadOnlyMounts = []string{modePath(2)}
	r.entries = map[string]mountEntry{modePath(1): readonlyEntry(1)}

	r.checkAt(t, 0)
	r.checkAt(t, modeInterval)
	if r.monitor.loaded || !r.monitor.dirty || r.sink.calls != 1 {
		t.Fatalf("expected unloaded dirty state after single alert, got loaded=%v dirty=%v calls=%d", r.monitor.loaded, r.monitor.dirty, r.sink.calls)
	}
	if got := strings.Count(logs.String(), "read-only mounts could not be loaded"); got != 1 {
		t.Fatalf("expected a single warn log on repeated load errors, got %d in %q", got, logs.String())
	}

	r.loadErr = nil
	r.persistErr = nil
	r.entries[modePath(2)] = readonlyEntry(2)
	r.checkAt(t, 2*modeInterval)
	if !r.monitor.loaded || r.monitor.dirty {
		t.Fatalf("expected monitor to load and flush dirty state, got loaded=%v dirty=%v", r.monitor.loaded, r.monitor.dirty)
	}
	if r.sink.calls != 1 || len(r.sink.msgs) != 1 {
		t.Fatalf("expected saved mount 2 to suppress duplicate alert, got calls=%d msgs=%+v", r.sink.calls, r.sink.msgs)
	}
	if want := []string{modePath(1), modePath(2)}; !slices.Equal(r.saved.ReadOnlyMounts, want) {
		t.Fatalf("expected flushed state %q to union observed and saved mounts, got %q", want, r.saved.ReadOnlyMounts)
	}
}

func TestMountModesWarnsPlaceholderCauseForOccludedAndUnlistedChildren(t *testing.T) {
	logs := useRecordedLog(t)

	userDir := inaccessiblePrefixes[2]
	homeDir := inaccessiblePrefixes[0]
	userChild := userDir + "/42"
	homeChild := homeDir + "/backup"
	r := newModesRig(t,
		config.DiskMountConfig{Path: userChild},
		config.DiskMountConfig{Path: homeChild},
	)
	r.entries = map[string]mountEntry{
		userDir:   {root: inaccessibleRoot + "dir", superOptions: "ro"},
		userChild: {root: "/", superOptions: "rw"},
		homeDir:   {root: inaccessibleRoot + "dir", superOptions: "ro"},
	}
	r.checkAt(t, 0)

	if got := strings.Count(logs.String(), "the systemd sandbox hides it behind a placeholder"); got != 2 {
		t.Fatalf("expected both occluded and unlisted children to warn with placeholder cause, got %d in %q", got, logs.String())
	}
}
