package load

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/config"
	"github.com/webstudiobond/sys-monitor/internal/notify"
)

func TestDiskMonitorChecksThresholdsCooldownAndEscalation(t *testing.T) {
	t.Parallel()

	cfg := config.DiskConfig{
		CheckInterval:     2 * time.Minute,
		Cooldown:          6 * time.Hour,
		EscalationStepPct: 5,
		Mounts: []config.DiskMountConfig{
			{Path: "/", ThresholdPct: 85},
			{Path: "/srv/display", ThresholdPct: 0},
		},
	}
	monitor := NewDiskMonitor(cfg, "srv-01")
	if monitor.Interval() != 2*time.Minute || !monitor.HasAlerts() {
		t.Fatalf("unexpected monitor configuration: interval=%s hasAlerts=%v", monitor.Interval(), monitor.HasAlerts())
	}

	rootPct := 80
	var measured []string
	monitor.measure = func(path string) (diskUsage, error) {
		measured = append(measured, path)
		return diskUsage{path: path, freeGB: 10, totalGB: 100, usedPct: rootPct, known: true}, nil
	}

	sink := &recordedNotifier{}
	base := time.Date(2026, time.June, 1, 12, 0, 0, 0, time.UTC)
	steps := []struct {
		name      string
		usedPct   int
		offset    time.Duration
		wantCount int
	}{
		{name: "below threshold", usedPct: 80, offset: 0, wantCount: 0},
		{name: "first crossing", usedPct: 86, offset: time.Minute, wantCount: 1},
		{name: "suppressed minor increase", usedPct: 88, offset: time.Hour, wantCount: 1},
		{name: "step escalation overrides cooldown", usedPct: 91, offset: 2 * time.Hour, wantCount: 2},
		{name: "critical increase escalates", usedPct: 98, offset: 3 * time.Hour, wantCount: 3},
		{name: "flat critical stays suppressed", usedPct: 98, offset: 4 * time.Hour, wantCount: 3},
		{name: "critical step 98 to 99 escalates", usedPct: 99, offset: 5 * time.Hour, wantCount: 4},
		{name: "cooldown elapsed repeats", usedPct: 99, offset: 12 * time.Hour, wantCount: 5},
		{name: "recovery resets gate", usedPct: 80, offset: 13 * time.Hour, wantCount: 5},
		{name: "new crossing after recovery", usedPct: 85, offset: 14 * time.Hour, wantCount: 6},
	}

	for _, step := range steps {
		rootPct = step.usedPct
		monitor.Check(t.Context(), sink, base.Add(step.offset))
		if len(sink.msgs) != step.wantCount {
			t.Fatalf("%s: expected %d total alerts, got %d", step.name, step.wantCount, len(sink.msgs))
		}
	}

	if len(measured) != len(steps) || measured[0] != "/" {
		t.Fatalf("expected only / to be measured %d times, got %v", len(steps), measured)
	}
	first := sink.msgs[0]
	if first.Category != notify.CategoryDisk || first.Title != "💾 Low Disk Space: srv-01" || !strings.Contains(first.Body, "Usage: 86% (threshold: 85%)") {
		t.Fatalf("unexpected first alert: %+v", first)
	}
}

func TestDiskMonitorHandlesErrorsAndDisplayOnlyMounts(t *testing.T) {
	t.Parallel()

	displayOnly := NewDiskMonitor(config.DiskConfig{
		Mounts: []config.DiskMountConfig{{Path: "/"}},
	}, "srv")
	if displayOnly.HasAlerts() {
		t.Fatal("expected HasAlerts to be false when all mounts are display-only")
	}

	monitor := NewDiskMonitor(config.DiskConfig{
		Cooldown:          time.Hour,
		EscalationStepPct: 5,
		Mounts: []config.DiskMountConfig{
			{Path: "/", ThresholdPct: 80},
			{Path: "/var/backups", ThresholdPct: 80},
		},
	}, "srv")
	monitor.measure = func(path string) (diskUsage, error) {
		if path == "/" {
			return diskUsage{}, errors.New("statfs failed")
		}
		return diskUsage{path: "/var/backups", freeGB: 5, totalGB: 100, usedPct: 95, known: true}, nil
	}

	sink := &recordedNotifier{err: errors.New("delivery failed")}
	now := time.Date(2026, time.June, 1, 12, 0, 0, 0, time.UTC)
	monitor.Check(t.Context(), sink, now)
	if monitor.gates["/var/backups"].spaceAlertedPct != 0 {
		t.Fatal("expected failed Send not to record cooldown state")
	}

	sink.err = nil
	monitor.Check(t.Context(), sink, now.Add(time.Minute))
	if len(sink.msgs) != 1 || !strings.Contains(sink.msgs[0].Body, "Mount: /var/backups") {
		t.Fatalf("expected /var/backups alert to retry immediately after delivery failure, got %+v", sink.msgs)
	}
}

func TestDiskMonitorRepeatsAlertsWithoutCooldown(t *testing.T) {
	t.Parallel()

	monitor := NewDiskMonitor(config.DiskConfig{
		EscalationStepPct: 5,
		Mounts:            []config.DiskMountConfig{{Path: "/var/log", ThresholdPct: 80}},
	}, "srv")
	monitor.measure = func(path string) (diskUsage, error) {
		return diskUsage{path: path, freeGB: 2, totalGB: 100, usedPct: 90, known: true}, nil
	}

	sink := &recordedNotifier{}
	now := time.Date(2026, time.June, 1, 12, 0, 0, 0, time.UTC)
	for range 3 {
		monitor.Check(t.Context(), sink, now)
	}

	if len(sink.msgs) != 3 {
		t.Fatalf("expected every check to alert without a cooldown, got %d alerts", len(sink.msgs))
	}
}

func TestDiskMonitorCheckCreatesMissingGate(t *testing.T) {
	t.Parallel()

	mount := config.DiskMountConfig{Path: "/srv/backups", ThresholdPct: 80}
	monitor := NewDiskMonitor(config.DiskConfig{
		Cooldown:          time.Hour,
		EscalationStepPct: 10,
		Mounts:            []config.DiskMountConfig{mount},
	}, "srv")
	delete(monitor.gates, mount.Path)
	monitor.measure = func(path string) (diskUsage, error) {
		return diskUsage{path: path, freeGB: 3, totalGB: 100, usedPct: 85, known: true}, nil
	}

	sink := &recordedNotifier{}
	now := time.Date(2026, time.May, 2, 9, 30, 0, 0, time.UTC)
	monitor.Check(t.Context(), sink, now)

	if len(sink.msgs) != 1 {
		t.Fatalf("expected the lazily created gate to admit the first alert, got %+v", sink.msgs)
	}
	gate := monitor.gates[mount.Path]
	if gate == nil || gate.cooldown != time.Hour || gate.escalationStep != 10 || !gate.lastAlert.Equal(now) || gate.spaceAlertedPct != 85 {
		t.Fatalf("expected the gate to inherit the monitor settings and record the alert, got %+v", gate)
	}
}

func TestDiskMonitorAlertsOnInodesOnly(t *testing.T) {
	t.Parallel()

	monitor := NewDiskMonitor(config.DiskConfig{
		CheckInterval:     2 * time.Minute,
		Cooldown:          6 * time.Hour,
		EscalationStepPct: 5,
		Mounts:            []config.DiskMountConfig{{Path: "/srv/files", InodeThresholdPct: 90}},
	}, "srv-01")
	if monitor.Interval() != 2*time.Minute || !monitor.HasAlerts() {
		t.Fatalf("an inode threshold alone must enable the monitor: interval=%s hasAlerts=%v", monitor.Interval(), monitor.HasAlerts())
	}
	monitor.measure = func(path string) (diskUsage, error) {
		return diskUsage{
			path:          path,
			freeGB:        41.2,
			totalGB:       100,
			inodesFree:    140000,
			inodesTotal:   2000000,
			usedPct:       59,
			inodesUsedPct: 93,
			known:         true,
			inodesKnown:   true,
		}, nil
	}

	sink := &recordedNotifier{}
	base := time.Date(2026, time.June, 1, 12, 0, 0, 0, time.UTC)
	monitor.Check(t.Context(), sink, base)
	monitor.Check(t.Context(), sink, base.Add(time.Minute))

	if len(sink.msgs) != 1 {
		t.Fatalf("expected one inode alert and a suppressed repeat, got %+v", sink.msgs)
	}
	first := sink.msgs[0]
	want := "Time: 2026-06-01 12:00:00\nMount: /srv/files\nInodes: 93% (threshold: 90%), 140.0K free / 2.0M\nFree: 41.20 GB / 100.00 GB"
	if first.Category != notify.CategoryDisk || first.Title != "💾 Low Disk Inodes: srv-01" || first.Body != want {
		t.Fatalf("unexpected inode alert: %+v", first)
	}
	gate := monitor.gates["/srv/files"]
	if gate.spaceAlertedPct != 0 || gate.inodesAlertedPct != 93 {
		t.Fatalf("expected only the inode resource to be recorded, got %+v", gate)
	}
}

func TestDiskMonitorCombinesSpaceAndInodeAlerts(t *testing.T) {
	t.Parallel()

	monitor := NewDiskMonitor(config.DiskConfig{
		Cooldown:          6 * time.Hour,
		EscalationStepPct: 5,
		Mounts:            []config.DiskMountConfig{{Path: "/", ThresholdPct: 85, InodeThresholdPct: 90}},
	}, "srv-01")
	usage := diskUsage{known: true, inodesKnown: true, freeGB: 10, totalGB: 100, inodesFree: 140000, inodesTotal: 2000000}
	monitor.measure = func(path string) (diskUsage, error) {
		usage.path = path
		return usage, nil
	}

	sink := &recordedNotifier{}
	base := time.Date(2026, time.June, 1, 12, 0, 0, 0, time.UTC)
	steps := []struct {
		name       string
		wantBody   string
		offset     time.Duration
		inodePct   int
		spacePct   int
		wantSum    int
		wantInodes bool
		wantSpace  bool
	}{
		{name: "space alone", spacePct: 86, inodePct: 80, wantSum: 1, wantSpace: true,
			wantBody: "Time: 2026-06-01 12:00:00\nMount: /\nUsage: 86% (threshold: 85%)\nFree: 10.00 GB / 100.00 GB"},
		{name: "inodes cross during the cooldown", spacePct: 88, inodePct: 93, offset: time.Minute, wantSum: 2, wantSpace: true, wantInodes: true,
			wantBody: "Time: 2026-06-01 12:01:00\nMount: /\nUsage: 88% (threshold: 85%)\nInodes: 93% (threshold: 90%), 140.0K free / 2.0M\nFree: 10.00 GB / 100.00 GB"},
		{name: "minor growth stays suppressed", spacePct: 89, inodePct: 95, offset: 2 * time.Minute, wantSum: 2},
		{name: "recovered space is not reminded", spacePct: 50, inodePct: 94, offset: 3 * time.Minute, wantSum: 2},
		{name: "space recrosses its threshold", spacePct: 86, inodePct: 94, offset: 4 * time.Minute, wantSum: 3, wantSpace: true, wantInodes: true,
			wantBody: "Time: 2026-06-01 12:04:00\nMount: /\nUsage: 86% (threshold: 85%)\nInodes: 94% (threshold: 90%), 140.0K free / 2.0M\nFree: 10.00 GB / 100.00 GB"},
		{name: "critical inode growth escalates", spacePct: 89, inodePct: 98, offset: 5 * time.Minute, wantSum: 4, wantSpace: true, wantInodes: true,
			wantBody: "Time: 2026-06-01 12:05:00\nMount: /\nUsage: 89% (threshold: 85%)\nInodes: 98% (threshold: 90%), 140.0K free / 2.0M\nFree: 10.00 GB / 100.00 GB"},
		{name: "recovered space is left out of the reminder", spacePct: 80, inodePct: 98, offset: 6*time.Hour + 5*time.Minute, wantSum: 5, wantInodes: true,
			wantBody: "Time: 2026-06-01 18:05:00\nMount: /\nInodes: 98% (threshold: 90%), 140.0K free / 2.0M\nFree: 10.00 GB / 100.00 GB"},
	}

	for _, step := range steps {
		usage.usedPct, usage.inodesUsedPct = step.spacePct, step.inodePct
		monitor.Check(t.Context(), sink, base.Add(step.offset))
		if len(sink.msgs) != step.wantSum {
			t.Fatalf("%s: expected %d total alerts, got %d", step.name, step.wantSum, len(sink.msgs))
		}
		if step.wantBody == "" {
			continue
		}
		if got := sink.msgs[step.wantSum-1]; got.Category != notify.CategoryDisk || got.Title != diskTitle(step.wantSpace, step.wantInodes, "srv-01") || got.Body != step.wantBody {
			t.Fatalf("%s: unexpected alert: %+v", step.name, got)
		}
	}

	gate := monitor.gates["/"]
	if gate.spaceAlertedPct != 0 || gate.inodesAlertedPct != 98 {
		t.Fatalf("expected only the inode resource to stay alerted, got %+v", gate)
	}
	usage.usedPct, usage.inodesUsedPct = 50, 50
	monitor.Check(t.Context(), sink, base.Add(7*time.Hour))
	if gate.spaceAlertedPct != 0 || gate.inodesAlertedPct != 0 || !gate.lastAlert.IsZero() {
		t.Fatalf("expected the shared cooldown to reset once both resources recovered, got %+v", gate)
	}
}

func TestDiskMonitorFollowsInodeEscalation(t *testing.T) {
	t.Parallel()

	monitor := NewDiskMonitor(config.DiskConfig{
		Cooldown:          6 * time.Hour,
		EscalationStepPct: 5,
		Mounts:            []config.DiskMountConfig{{Path: "/srv/mail", InodeThresholdPct: 90}},
	}, "srv")
	inodePct := 80
	monitor.measure = func(path string) (diskUsage, error) {
		return diskUsage{path: path, freeGB: 50, totalGB: 100, usedPct: 50, inodesUsedPct: inodePct, known: true, inodesKnown: true}, nil
	}

	sink := &recordedNotifier{}
	base := time.Date(2026, time.June, 1, 12, 0, 0, 0, time.UTC)
	steps := []struct {
		name      string
		usedPct   int
		offset    time.Duration
		wantCount int
	}{
		{name: "below threshold", usedPct: 80, wantCount: 0},
		{name: "first crossing", usedPct: 91, offset: time.Minute, wantCount: 1},
		{name: "suppressed minor increase", usedPct: 93, offset: time.Hour, wantCount: 1},
		{name: "step escalation overrides cooldown", usedPct: 96, offset: 2 * time.Hour, wantCount: 2},
		{name: "critical increase escalates", usedPct: 98, offset: 3 * time.Hour, wantCount: 3},
		{name: "flat critical stays suppressed", usedPct: 98, offset: 4 * time.Hour, wantCount: 3},
		{name: "critical step 98 to 99 escalates", usedPct: 99, offset: 5 * time.Hour, wantCount: 4},
		{name: "cooldown elapsed repeats", usedPct: 99, offset: 12 * time.Hour, wantCount: 5},
		{name: "recovery resets gate", usedPct: 80, offset: 13 * time.Hour, wantCount: 5},
		{name: "new crossing after recovery", usedPct: 90, offset: 14 * time.Hour, wantCount: 6},
	}

	for _, step := range steps {
		inodePct = step.usedPct
		monitor.Check(t.Context(), sink, base.Add(step.offset))
		if len(sink.msgs) != step.wantCount {
			t.Fatalf("%s: expected %d total alerts, got %d", step.name, step.wantCount, len(sink.msgs))
		}
	}

	first := sink.msgs[0]
	if first.Category != notify.CategoryDisk || first.Title != "💾 Low Disk Inodes: srv" || !strings.Contains(first.Body, "Inodes: 91% (threshold: 90%)") {
		t.Fatalf("unexpected first inode alert: %+v", first)
	}
}

func TestDiskMonitorWarnsOnceAboutMissingInodeCount(t *testing.T) {
	logs := useRecordedLog(t)
	monitor := NewDiskMonitor(config.DiskConfig{
		Cooldown:          time.Hour,
		EscalationStepPct: 5,
		Mounts:            []config.DiskMountConfig{{Path: "/srv/cgroupfs", InodeThresholdPct: 90}},
	}, "srv")
	monitor.measure = func(path string) (diskUsage, error) {
		return diskUsage{path: path, freeGB: 1, totalGB: 1, known: true}, nil
	}

	sink := &recordedNotifier{}
	now := time.Date(2026, time.June, 1, 12, 0, 0, 0, time.UTC)
	for range 2 {
		monitor.Check(t.Context(), sink, now)
	}

	if len(sink.msgs) != 0 {
		t.Fatalf("expected no alert from a filesystem without inode count, got %+v", sink.msgs)
	}
	if got := strings.Count(logs.String(), `msg="filesystem reports no inode count, inode_threshold_pct is ignored"`); got != 1 {
		t.Fatalf("expected a single warning about the missing inode count, got %d records", got)
	}
}

func TestDiskAlertGateAlertsOnNewCrossingDuringCooldown(t *testing.T) {
	t.Parallel()

	space := diskResource{threshold: 85}
	inodes := diskResource{threshold: 90}
	gate := &diskAlertGate{cooldown: time.Hour, escalationStep: 5}
	now := time.Date(2026, time.June, 1, 12, 0, 0, 0, time.UTC)

	space.pct, inodes.pct = 50, 93
	if !gate.allow(space, inodes, now) {
		t.Fatal("expected the first inode crossing to alert")
	}
	gate.recordSent(space, inodes, now)
	if gate.spaceAlertedPct != 0 || gate.inodesAlertedPct != 93 || !gate.lastAlert.Equal(now) {
		t.Fatalf("expected only the exceeded resource to be recorded, got %+v", gate)
	}
	if gate.allow(space, inodes, now.Add(time.Minute)) {
		t.Fatal("expected the cooldown to suppress a flat inode usage")
	}

	space.pct = 86
	if !gate.allow(space, inodes, now.Add(2*time.Minute)) {
		t.Fatal("expected a space crossing to alert during the inode cooldown")
	}
	gate.recordSent(space, inodes, now.Add(2*time.Minute))
	if gate.spaceAlertedPct != 86 || gate.inodesAlertedPct != 93 || !gate.lastAlert.Equal(now.Add(2*time.Minute)) {
		t.Fatalf("expected both exceeded resources to restart the shared cooldown, got %+v", gate)
	}
}

func TestDiskAlertGateResetsOnlyRecoveredResources(t *testing.T) {
	t.Parallel()

	space := diskResource{threshold: 85}
	inodes := diskResource{threshold: 90}
	gate := &diskAlertGate{cooldown: time.Hour, escalationStep: 5}
	now := time.Date(2026, time.June, 1, 12, 0, 0, 0, time.UTC)

	space.pct, inodes.pct = 86, 93
	gate.recordSent(space, inodes, now)

	inodes.pct = 50
	gate.recordRecovery(space, inodes)
	if gate.inodesAlertedPct != 0 || gate.spaceAlertedPct != 86 || !gate.lastAlert.Equal(now) {
		t.Fatalf("expected the recovered resource to reset alone, got %+v", gate)
	}
	if gate.allow(space, inodes, now.Add(time.Minute)) {
		t.Fatal("expected the shared cooldown to keep suppressing the remaining resource")
	}

	space.pct = 91
	if !gate.allow(space, inodes, now.Add(2*time.Minute)) {
		t.Fatal("expected the escalation step to alert before the cooldown expires")
	}

	space.pct = 50
	gate.recordRecovery(space, inodes)
	if gate.spaceAlertedPct != 0 || !gate.lastAlert.IsZero() {
		t.Fatalf("expected the shared cooldown to reset once every resource recovered, got %+v", gate)
	}

	space.pct = 86
	if !gate.allow(space, inodes, now.Add(3*time.Minute)) {
		t.Fatal("expected a new crossing after recovery to alert immediately")
	}
}

func TestDiskMonitorRecoveryHysteresisAndEscalationDisabled(t *testing.T) {
	t.Parallel()

	t.Run("hysteresis suppresses oscillation", func(t *testing.T) {
		t.Parallel()

		monitor := NewDiskMonitor(config.DiskConfig{
			Cooldown:          6 * time.Hour,
			EscalationStepPct: 5,
			Mounts:            []config.DiskMountConfig{{Path: "/srv/hysteresis", ThresholdPct: 85}},
		}, "srv")
		pct := 85
		monitor.measure = func(path string) (diskUsage, error) {
			return diskUsage{path: path, freeGB: 10, totalGB: 100, usedPct: pct, known: true}, nil
		}

		sink := &recordedNotifier{}
		base := time.Date(2026, time.June, 1, 12, 0, 0, 0, time.UTC)
		for _, step := range []struct {
			pct    int
			offset time.Duration
			want   int
		}{
			{pct: 85, offset: 0, want: 1},
			{pct: 84, offset: time.Minute, want: 1},
			{pct: 85, offset: 2 * time.Minute, want: 1},
			{pct: 83, offset: 3 * time.Minute, want: 1},
			{pct: 85, offset: 4 * time.Minute, want: 2},
		} {
			pct = step.pct
			monitor.Check(t.Context(), sink, base.Add(step.offset))
			if len(sink.msgs) != step.want {
				t.Fatalf("at pct=%d offset=%s: expected %d alerts, got %d", step.pct, step.offset, step.want, len(sink.msgs))
			}
		}
	})

	t.Run("small thresholds recover without looping", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			threshold int
			stillPct  int
			clearPct  int
		}{
			{threshold: 0, stillPct: 0, clearPct: 0},
			{threshold: 1, stillPct: 1, clearPct: 0},
			{threshold: 2, stillPct: 1, clearPct: 0},
			{threshold: 3, stillPct: 2, clearPct: 1},
			{threshold: 4, stillPct: 3, clearPct: 2},
		} {
			if tc.threshold > 0 && (diskResource{pct: tc.stillPct, threshold: tc.threshold}).recovered() {
				t.Fatalf("threshold %d: expected pct %d not to recover", tc.threshold, tc.stillPct)
			}
			if !(diskResource{pct: tc.clearPct, threshold: tc.threshold}).recovered() {
				t.Fatalf("threshold %d: expected pct %d to recover", tc.threshold, tc.clearPct)
			}
		}

		monitor := NewDiskMonitor(config.DiskConfig{
			Cooldown:          time.Hour,
			EscalationStepPct: 5,
			Mounts:            []config.DiskMountConfig{{Path: "/srv/tiny", ThresholdPct: 1}},
		}, "srv")
		pct := 1
		monitor.measure = func(path string) (diskUsage, error) {
			return diskUsage{path: path, freeGB: 99, totalGB: 100, usedPct: pct, known: true}, nil
		}
		sink := &recordedNotifier{}
		base := time.Date(2026, time.June, 1, 12, 0, 0, 0, time.UTC)
		monitor.Check(t.Context(), sink, base)
		monitor.Check(t.Context(), sink, base.Add(time.Minute))
		if len(sink.msgs) != 1 {
			t.Fatalf("expected repeat at pct=1 threshold=1 to be suppressed, got %d alerts", len(sink.msgs))
		}
		pct = 0
		monitor.Check(t.Context(), sink, base.Add(2*time.Minute))
		pct = 1
		monitor.Check(t.Context(), sink, base.Add(3*time.Minute))
		if len(sink.msgs) != 2 {
			t.Fatalf("expected recovery at pct=0 to allow next alert at pct=1, got %d alerts", len(sink.msgs))
		}
	})

	t.Run("disabled escalation step keeps critical rule", func(t *testing.T) {
		t.Parallel()

		gate := &diskAlertGate{cooldown: 6 * time.Hour, escalationStep: 0}
		now := time.Date(2026, time.June, 1, 12, 0, 0, 0, time.UTC)
		space := diskResource{pct: 85, threshold: 85}
		inodes := diskResource{}
		gate.recordSent(space, inodes, now)

		space.pct = 90
		if gate.allow(space, inodes, now.Add(time.Minute)) {
			t.Fatal("expected escalationStep=0 not to bypass cooldown on +5%")
		}
		space.pct = 98
		if !gate.allow(space, inodes, now.Add(2*time.Minute)) {
			t.Fatal("expected critical threshold 98% to escalate even with escalationStep=0")
		}
	})
}

func TestLowDiskMessageEscapesMountPath(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, time.June, 1, 12, 0, 0, 0, time.UTC)
	msg := lowDiskMessage("srv", diskUsage{path: "/mnt/a\u202eb\nc", usedPct: 90, freeGB: 10, totalGB: 100, known: true},
		diskResource{pct: 90, threshold: 85}, diskResource{}, at)
	if !strings.Contains(msg.Body, "Mount: /mnt/a\\u202eb\\x0ac\n") {
		t.Fatalf("expected mount path to be escaped, got %q", msg.Body)
	}
}
