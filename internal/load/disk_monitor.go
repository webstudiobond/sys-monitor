package load

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/config"
	"github.com/webstudiobond/sys-monitor/internal/notify"
)

const criticalDiskPct = 98

// DiskMonitor checks configured filesystem mounts and sends deduplicated low-space alerts.
type DiskMonitor struct {
	measure        func(string) (diskUsage, error)
	gates          map[string]*diskAlertGate
	server         string
	mounts         []config.DiskMountConfig
	interval       time.Duration
	cooldown       time.Duration
	escalationStep int
}

// NewDiskMonitor creates a disk monitor for the configured mounts, intervals, and alert escalation settings.
func NewDiskMonitor(settings config.DiskConfig, serverName string) *DiskMonitor {
	mounts := slices.Clone(settings.Mounts)
	gates := make(map[string]*diskAlertGate, len(mounts))
	for _, mount := range mounts {
		if mount.ThresholdPct > 0 {
			gates[mount.Path] = &diskAlertGate{
				cooldown:       settings.Cooldown,
				escalationStep: settings.EscalationStepPct,
			}
		}
	}
	return &DiskMonitor{
		measure:        measureDisk,
		gates:          gates,
		server:         serverName,
		mounts:         mounts,
		interval:       settings.CheckInterval,
		cooldown:       settings.Cooldown,
		escalationStep: settings.EscalationStepPct,
	}
}

// Interval returns the delay between two consecutive disk space checks.
func (m *DiskMonitor) Interval() time.Duration {
	return m.interval
}

// HasAlerts reports whether at least one mount has a standalone low-space threshold configured.
func (m *DiskMonitor) HasAlerts() bool {
	return len(m.gates) > 0
}

// Check measures every alert-enabled mount and sends notifications when thresholds are exceeded.
func (m *DiskMonitor) Check(ctx context.Context, notifier notify.Notifier, now time.Time) {
	for _, mount := range m.mounts {
		if mount.ThresholdPct <= 0 {
			continue
		}
		gate := m.gates[mount.Path]
		if gate == nil {
			gate = &diskAlertGate{cooldown: m.cooldown, escalationStep: m.escalationStep}
			m.gates[mount.Path] = gate
		}

		usage, err := m.measure(mount.Path)
		if err != nil {
			slog.Warn("disk usage check failed", "path", mount.Path, "error", err)
			continue
		}
		if usage.usedPct < mount.ThresholdPct {
			gate.recordHealthy()
			continue
		}
		if !gate.allow(usage.usedPct, now) {
			slog.Debug("low disk alert suppressed by cooldown", "path", mount.Path, "used_pct", usage.usedPct)
			continue
		}

		msg := lowDiskMessage(m.server, usage, mount.ThresholdPct, now)
		if err := notifier.Send(ctx, msg); err != nil {
			slog.Error("low disk notification failed", "path", mount.Path, "error", err)
			continue
		}
		gate.recordSent(usage.usedPct, now)
	}
}

type diskAlertGate struct {
	lastAlert      time.Time
	cooldown       time.Duration
	escalationStep int
	lastAlertedPct int
}

func (g *diskAlertGate) allow(usedPct int, now time.Time) bool {
	if g.lastAlertedPct == 0 {
		return true
	}
	if usedPct >= criticalDiskPct && usedPct > g.lastAlertedPct {
		return true
	}
	if usedPct >= g.lastAlertedPct+g.escalationStep {
		return true
	}
	if g.cooldown <= 0 {
		return true
	}
	elapsed := now.Sub(g.lastAlert)
	return elapsed < 0 || elapsed >= g.cooldown
}

func (g *diskAlertGate) recordSent(usedPct int, now time.Time) {
	g.lastAlert = now
	g.lastAlertedPct = usedPct
}

func (g *diskAlertGate) recordHealthy() {
	g.lastAlert = time.Time{}
	g.lastAlertedPct = 0
}

func lowDiskMessage(server string, usage diskUsage, thresholdPct int, at time.Time) notify.Message {
	return notify.Message{
		Category: notify.CategoryDisk,
		Title:    "💾 Low Disk Space: " + server,
		Body: fmt.Sprintf("Time: %s\nMount: %s\nUsage: %d%% (threshold: %d%%)\nFree: %.2f GB / %.2f GB",
			at.Format(time.DateTime), usage.path, usage.usedPct, thresholdPct, usage.freeGB, usage.totalGB),
	}
}
