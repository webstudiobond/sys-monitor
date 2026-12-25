// Package audit reports successful SSH logins by following the journal of the SSH service.
package audit

import (
	"context"
	"log/slog"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/cmdexec"
	"github.com/webstudiobond/sys-monitor/internal/config"
	"github.com/webstudiobond/sys-monitor/internal/journal"
	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/state"
)

// DefaultStatePath is where systemd keeps the state directory of the daemon.
const DefaultStatePath = state.DefaultPath

const (
	sshUnitMatch         = "_SYSTEMD_UNIT=ssh.service"
	sshdUnitMatch        = "_SYSTEMD_UNIT=sshd.service"
	rootMatch            = "_UID=0"
	heartbeatInterval    = time.Minute
	progressInterval     = 10 * time.Second
	sendRetryBase        = 5 * time.Second
	oversizedAlertWindow = time.Hour
)

// Settings tunes the SSH login monitor. StatePath is where the position is persisted; empty disables
// persistence.
type Settings struct {
	ServerName   string
	StatePath    string
	Whitelist    []config.WhitelistRule
	RepeatWindow time.Duration
}

// Monitor follows the SSH journal, drops whitelisted logins, and reports the remaining ones in the
// order they were accepted.
type Monitor struct {
	sender          notify.Notifier
	runner          cmdexec.Runner
	logger          *slog.Logger
	clock           func() time.Time
	path            string
	server          string
	whitelist       []config.WhitelistRule
	heartbeat       time.Duration
	tick            time.Duration
	grace           time.Duration
	collectLimit    time.Duration
	retryBase       time.Duration
	streamBase      time.Duration
	repeat          time.Duration
	oversizedWindow time.Duration
	sendSlice       time.Duration
}

// NewMonitor creates a monitor that resumes from the position stored at settings.StatePath.
func NewMonitor(runner cmdexec.Runner, notifier notify.Notifier, settings Settings) *Monitor {
	return &Monitor{
		sender:          notifier,
		runner:          runner,
		logger:          slog.Default(),
		clock:           time.Now,
		path:            settings.StatePath,
		server:          settings.ServerName,
		whitelist:       settings.Whitelist,
		heartbeat:       heartbeatInterval,
		tick:            progressInterval,
		grace:           journal.BacklogGrace,
		collectLimit:    journal.BacklogLimit,
		retryBase:       sendRetryBase,
		streamBase:      journal.RetryBase,
		repeat:          settings.RepeatWindow,
		oversizedWindow: oversizedAlertWindow,
		sendSlice:       notify.SendSlice,
	}
}

// Run follows the journal until ctx is done. The progress callback is invoked whenever the monitor
// proves that it is still advancing, which lets a watchdog tell a stuck daemon from an idle one.
func (m *Monitor) Run(ctx context.Context, progress func()) {
	saved := m.saved()
	started := m.clock()
	since := resumeSince(&saved)
	tracker := newPipeline(m.server, saved.Cursor, since, m.repeat)
	missed := journal.NewBacklog(downtime(saved.SavedAt, started), saved.Cursor != "" || !since.IsZero(), m.collectLimit)
	var supervisor journal.Supervisor
	var lastOversized time.Time
	cursorCleared := false
	for ctx.Err() == nil {
		ran, err := m.watch(ctx, tracker, missed, started, &lastOversized, progress)
		if ctx.Err() != nil {
			return
		}
		if ran >= journal.StableSession {
			cursorCleared = false
		}
		alert := m.restart(ctx, &supervisor, ran, err, progress)
		cursorCleared = m.recoverStream(tracker, started, alert, cursorCleared)
	}
}

func (m *Monitor) saved() state.State {
	if m.path == "" {
		return state.State{}
	}
	saved, err := state.Load(m.path)
	if err != nil {
		m.logger.Warn("audit state is unreadable, starting from the live journal", "error", err)
		return state.State{}
	}
	return saved
}

func resumeSince(saved *state.State) time.Time {
	if saved.AuditResumeAt != nil && usable(*saved.AuditResumeAt) {
		return *saved.AuditResumeAt
	}
	if usable(saved.SavedAt) {
		return saved.SavedAt
	}
	return time.Time{}
}

func downtime(savedAt, started time.Time) time.Duration {
	if !usable(savedAt) {
		return 0
	}
	return max(started.Sub(savedAt), 0)
}

func usable(at time.Time) bool {
	return !at.IsZero() && at.Unix() >= 0
}

func (m *Monitor) recoverStream(tracker *pipeline, started time.Time, alert, cursorCleared bool) bool {
	if alert && tracker.seen != "" && !cursorCleared {
		m.logger.Warn("clearing failing journal cursor and falling back to timestamp resume", "cursor", tracker.seen)
		tracker.resetCursor(journal.FallbackSince(tracker.seenAt, started, tracker.since))
		return true
	}
	if tracker.seen == "" && tracker.since.IsZero() && started.Unix() >= 0 {
		tracker.since = started
	}
	return cursorCleared
}
