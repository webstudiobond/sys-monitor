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
	if monitor.gates["/var/backups"].lastAlertedPct != 0 {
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
	if gate == nil || gate.cooldown != time.Hour || gate.escalationStep != 10 || !gate.lastAlert.Equal(now) || gate.lastAlertedPct != 85 {
		t.Fatalf("expected the gate to inherit the monitor settings and record the alert, got %+v", gate)
	}
}
