package reboot

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/state"
)

// PendingSettings tunes pending reboot alerts triggered by /run/reboot-required or an installed
// kernel newer than the running one. Grace waits before the first alert; Cooldown spaces out
// reminders, or zero alerts once per boot.
type PendingSettings struct {
	ServerName    string
	StatePath     string
	CheckInterval time.Duration
	Grace         time.Duration
	Cooldown      time.Duration
}

// PendingMonitor watches whether the host needs a reboot after updates. Alerts wait for Grace,
// retry with the same identity when delivery fails, and persist the last reported boot and kernel
// so daemon restarts do not duplicate notifications.
type PendingMonitor struct {
	logger            *slog.Logger
	inspect           func() (pendingStatus, error)
	load              func(string) (state.State, error)
	update            func(string, func(*state.State)) error
	undelivered       *notify.Message
	pendingRecord     *state.PendingRebootState
	firstSeen         time.Time
	nextAlert         time.Time
	server            string
	statePath         string
	lastKernel        string
	undeliveredKernel string
	interval          time.Duration
	grace             time.Duration
	cooldown          time.Duration
	loaded            bool
	loadWarned        bool
	saveWarned        bool
	reported          bool
	unknown           bool
	savedPresent      bool
}

// NewPendingMonitor creates a pending reboot monitor using settings.
func NewPendingMonitor(settings PendingSettings) *PendingMonitor {
	return &PendingMonitor{
		logger:    slog.Default(),
		inspect:   defaultPendingStatus,
		load:      state.Load,
		update:    state.Update,
		server:    settings.ServerName,
		statePath: settings.StatePath,
		interval:  settings.CheckInterval,
		grace:     settings.Grace,
		cooldown:  settings.Cooldown,
	}
}

// Interval returns the delay between two consecutive checks for a pending reboot.
func (m *PendingMonitor) Interval() time.Duration {
	return m.interval
}

// Check inspects kernel and marker state and sends a reminder once the active gate has passed.
func (m *PendingMonitor) Check(ctx context.Context, notifier notify.Notifier, now time.Time) {
	status, err := m.inspect()
	if err != nil {
		m.recordUnknown(err)
		return
	}
	m.recordReadable()

	if !m.loaded {
		m.restore(status.bootID, now)
	}
	if !status.required() {
		m.clear(now)
		return
	}
	m.flushPendingRecord()
	m.advanceGate(&status, now)
	if m.undelivered == nil && (m.nextAlert.IsZero() || now.Before(m.nextAlert)) {
		return
	}
	m.report(ctx, notifier, &status, now)
}

func (m *PendingMonitor) restore(bootID string, now time.Time) {
	if m.statePath == "" {
		m.loaded = true
		return
	}
	saved, err := m.load(m.statePath)
	if err != nil {
		if !m.loadWarned {
			m.loadWarned = true
			m.logger.Warn("pending reboot state is unreadable, starting fresh", "error", err)
		} else {
			m.logger.Debug("pending reboot state still cannot be loaded", "error", err)
		}
		return
	}
	m.loaded = true
	m.loadWarned = false
	if saved.RebootRequired == nil {
		return
	}
	m.savedPresent = true
	if m.reported {
		return
	}
	if bootID == "" || saved.RebootRequired.BootID != bootID {
		return
	}
	m.reported = true
	m.firstSeen = time.Time{}
	m.lastKernel = saved.RebootRequired.Kernel
	if m.cooldown <= 0 {
		m.nextAlert = time.Time{}
		return
	}
	elapsed := now.Sub(saved.RebootRequired.ReportedAt)
	switch {
	case elapsed >= m.cooldown:
		m.nextAlert = now
	case elapsed < 0:
		m.nextAlert = now.Add(m.cooldown)
	default:
		m.nextAlert = now.Add(m.cooldown - elapsed)
	}
}

func (m *PendingMonitor) advanceGate(status *pendingStatus, now time.Time) {
	newerKernel := m.reported && status.installedKernel != "" &&
		(m.lastKernel == "" || compareKernelReleases(status.installedKernel, m.lastKernel) > 0)
	if newerKernel {
		m.reported = false
		m.undelivered = nil
		m.undeliveredKernel = ""
		m.firstSeen = now
		m.nextAlert = now.Add(m.grace)
		m.logger.Warn("newer kernel installed while a reboot is pending", "kernel", status.installedKernel, "alert_after", m.grace)
		return
	}
	if !m.reported && m.firstSeen.IsZero() {
		m.firstSeen = now
		m.nextAlert = now.Add(m.grace)
		m.logger.Warn("host reboot is required", "kernel", status.installedKernel, "marker", status.marker, "alert_after", m.grace)
	}
}

func (m *PendingMonitor) clear(now time.Time) {
	if !m.firstSeen.IsZero() || m.reported || m.undelivered != nil {
		m.logger.Info("pending reboot condition cleared", "pending_for", m.pendingDuration(now))
	}
	m.firstSeen = time.Time{}
	m.nextAlert = time.Time{}
	m.undelivered = nil
	m.undeliveredKernel = ""
	m.pendingRecord = nil
	m.saveWarned = false
	m.reported = false
	m.lastKernel = ""
	if !m.savedPresent || m.statePath == "" {
		return
	}
	err := m.update(m.statePath, func(current *state.State) {
		current.RebootRequired = nil
	})
	if err != nil {
		m.logger.Warn("pending reboot state cannot be cleared", "error", err)
		return
	}
	m.savedPresent = false
}

func (m *PendingMonitor) pendingDuration(now time.Time) time.Duration {
	if m.firstSeen.IsZero() {
		return 0
	}
	return max(now.Sub(m.firstSeen), 0)
}

func (m *PendingMonitor) report(ctx context.Context, notifier notify.Notifier, status *pendingStatus, now time.Time) {
	message := m.undelivered
	kernel := m.undeliveredKernel
	if message == nil || status.installedKernel != kernel {
		built := pendingRebootMessage(m.server, status, now)
		message = &built
		kernel = status.installedKernel
	}
	if err := notifier.Send(ctx, *message); err != nil {
		m.undelivered = message
		m.undeliveredKernel = kernel
		m.logger.Error("the pending reboot alert cannot be delivered, it is retried at the next check", "error", err)
		return
	}

	m.undelivered = nil
	m.undeliveredKernel = ""
	m.reported = true
	m.lastKernel = kernel
	if m.cooldown <= 0 {
		m.nextAlert = time.Time{}
	} else {
		m.nextAlert = now.Add(m.cooldown)
	}
	m.logger.Warn("pending reboot reported", "kernel", kernel, "marker", status.marker)
	m.persist(status, now)
}

func (m *PendingMonitor) persist(status *pendingStatus, now time.Time) {
	if status.bootID == "" || m.statePath == "" {
		return
	}
	m.pendingRecord = &state.PendingRebootState{
		ReportedAt: now,
		BootID:     status.bootID,
		Kernel:     status.installedKernel,
		Marker:     status.marker,
	}
	m.flushPendingRecord()
}

func (m *PendingMonitor) flushPendingRecord() {
	if m.pendingRecord == nil {
		return
	}
	record := m.pendingRecord
	err := m.update(m.statePath, func(current *state.State) {
		current.RebootRequired = record
	})
	if err != nil {
		if !m.saveWarned {
			m.saveWarned = true
			m.logger.Warn("pending reboot state cannot be persisted", "error", err)
		} else {
			m.logger.Debug("pending reboot state still cannot be persisted", "error", err)
		}
		return
	}
	m.pendingRecord = nil
	m.savedPresent = true
	if m.saveWarned {
		m.saveWarned = false
		m.logger.Info("pending reboot state persisted after previous write failure")
	}
}

func (m *PendingMonitor) recordUnknown(err error) {
	if m.unknown {
		return
	}
	m.unknown = true
	m.logger.Warn("pending reboot state cannot be inspected until the next successful check", "error", err)
}

func (m *PendingMonitor) recordReadable() {
	if !m.unknown {
		return
	}
	m.unknown = false
	m.logger.Info("pending reboot state can be inspected again")
}

func pendingRebootMessage(server string, status *pendingStatus, now time.Time) notify.Message {
	var body strings.Builder
	fmt.Fprintf(&body, "Time: %s", now.Format(time.DateTime))
	if status.installedKernel != "" {
		fmt.Fprintf(&body, "\nRunning Kernel: %s\nInstalled Kernel: %s", status.runningKernel, status.installedKernel)
	}
	if len(status.packages) > 0 {
		fmt.Fprintf(&body, "\nPackages: %s", strings.Join(status.packages, ", "))
		if status.extraPackages > 0 {
			fmt.Fprintf(&body, ", and %d more", status.extraPackages)
		}
	}
	if status.installedKernel == "" && len(status.packages) == 0 && status.marker {
		body.WriteString("\nReason: /run/reboot-required is present")
	}
	return notify.Message{
		Category: notify.CategoryReboot,
		ID:       rand.Text(),
		Title:    "🔁 Reboot Required: " + server,
		Body:     body.String(),
	}
}
