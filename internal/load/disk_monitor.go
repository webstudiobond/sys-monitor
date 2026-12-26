package load

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/config"
	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/printable"
)

const (
	criticalDiskPct           = 98
	diskRecoveryHysteresisPct = 2
)

// DiskMonitor checks configured filesystem mounts and sends deduplicated low-space and low-inode alerts.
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
		if mount.AlertsEnabled() {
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

// HasAlerts reports whether at least one mount has a low-space or low-inode threshold configured.
func (m *DiskMonitor) HasAlerts() bool {
	return len(m.gates) > 0
}

// Check measures every alert-enabled mount and sends a notification when used space or inodes
// exceed their thresholds.
func (m *DiskMonitor) Check(ctx context.Context, notifier notify.Notifier, now time.Time) {
	for _, mount := range m.mounts {
		if !mount.AlertsEnabled() {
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
		if mount.InodeThresholdPct > 0 {
			gate.reportMissingInodes(mount.Path, usage)
		}
		space := diskResource{pct: usage.usedPct, threshold: mount.ThresholdPct}
		inodes := diskResource{pct: usage.inodesUsedPct, threshold: mount.InodeThresholdPct}
		gate.recordRecovery(space, inodes)
		if !space.exceeded() && !inodes.exceeded() {
			continue
		}
		if !gate.allow(space, inodes, now) {
			slog.Debug("low disk alert suppressed by cooldown", "path", mount.Path, "used_pct", usage.usedPct, "inodes_used_pct", usage.inodesUsedPct)
			continue
		}

		msg := lowDiskMessage(m.server, usage, space, inodes, now)
		if err := notifier.Send(ctx, msg); err != nil {
			slog.Error("low disk notification failed", "path", mount.Path, "error", err)
			continue
		}
		gate.recordSent(space, inodes, now)
	}
}

type diskAlertGate struct {
	lastAlert             time.Time
	cooldown              time.Duration
	escalationStep        int
	spaceAlertedPct       int
	inodesAlertedPct      int
	missingInodesReported bool
}

type diskResource struct {
	pct       int
	threshold int
}

func (r diskResource) exceeded() bool {
	return r.threshold > 0 && r.pct >= r.threshold
}

func (r diskResource) recovered() bool {
	if r.threshold <= 0 {
		return true
	}
	return r.pct <= max(0, r.threshold-diskRecoveryHysteresisPct)
}

func (r diskResource) escalates(alertedPct, escalationStep int) bool {
	if !r.exceeded() {
		return false
	}
	if alertedPct == 0 {
		return true
	}
	if r.pct >= criticalDiskPct && r.pct > alertedPct {
		return true
	}
	return escalationStep > 0 && r.pct >= alertedPct+escalationStep
}

func (g *diskAlertGate) allow(space, inodes diskResource, now time.Time) bool {
	if space.escalates(g.spaceAlertedPct, g.escalationStep) || inodes.escalates(g.inodesAlertedPct, g.escalationStep) {
		return true
	}
	if g.cooldown <= 0 {
		return true
	}
	elapsed := now.Sub(g.lastAlert)
	return elapsed < 0 || elapsed >= g.cooldown
}

func (g *diskAlertGate) recordSent(space, inodes diskResource, now time.Time) {
	g.lastAlert = now
	g.spaceAlertedPct = alertedPct(space)
	g.inodesAlertedPct = alertedPct(inodes)
}

func (g *diskAlertGate) recordRecovery(space, inodes diskResource) {
	if space.recovered() {
		g.spaceAlertedPct = 0
	}
	if inodes.recovered() {
		g.inodesAlertedPct = 0
	}
	if g.spaceAlertedPct == 0 && g.inodesAlertedPct == 0 {
		g.lastAlert = time.Time{}
	}
}

func (g *diskAlertGate) reportMissingInodes(path string, usage diskUsage) {
	if usage.inodesKnown {
		g.missingInodesReported = false
		return
	}
	if g.missingInodesReported {
		return
	}
	g.missingInodesReported = true
	slog.Warn("filesystem reports no inode count, inode_threshold_pct is ignored", "path", path)
}

func alertedPct(resource diskResource) int {
	if resource.exceeded() {
		return resource.pct
	}
	return 0
}

func lowDiskMessage(server string, usage diskUsage, space, inodes diskResource, at time.Time) notify.Message {
	spaceAlert, inodesAlert := space.exceeded(), inodes.exceeded()
	title := "💾 Low Disk Space"
	switch {
	case spaceAlert && inodesAlert:
		title = "💾 Low Disk Space & Inodes"
	case inodesAlert:
		title = "💾 Low Disk Inodes"
	}

	var body strings.Builder
	fmt.Fprintf(&body, "Time: %s\nMount: %s\n", at.Format(time.DateTime), printable.Text(usage.path))
	if spaceAlert {
		fmt.Fprintf(&body, "Usage: %d%% (threshold: %d%%)\n", usage.usedPct, space.threshold)
	}
	if inodesAlert {
		fmt.Fprintf(&body, "Inodes: %d%% (threshold: %d%%), %s free / %s\n", usage.inodesUsedPct, inodes.threshold,
			formatInodeCount(usage.inodesFree), formatInodeCount(usage.inodesTotal))
	}
	fmt.Fprintf(&body, "Free: %.2f GB / %.2f GB", usage.freeGB, usage.totalGB)
	return notify.Message{
		Category: notify.CategoryDisk,
		Title:    title + ": " + server,
		Body:     body.String(),
	}
}
