// Package kernel follows the kernel journal through one journalctl process and hands its records to
// the sinks that report them, advancing one cursor that all of the sinks share.
package kernel

import (
	"context"
	"log/slog"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/cmdexec"
	"github.com/webstudiobond/sys-monitor/internal/journal"
	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/state"
)

const (
	kernelMatch          = "_TRANSPORT=kernel"
	heartbeatInterval    = time.Minute
	progressInterval     = 10 * time.Second
	oversizedAlertWindow = time.Hour
)

// Record is one kernel journal entry handed to sinks in journal order. Missed marks a record that
// was written while the monitor was down and is replayed after a restart.
type Record struct {
	At      time.Time
	Message string
	Cursor  string
	Missed  bool
}

// Sink consumes kernel records in journal order and reports them. A sink that still owes a report
// for records it has seen holds back the persisted cursor by reporting Pending.
type Sink interface {
	Observe(ctx context.Context, record Record)
	Settle(ctx context.Context, downtime time.Duration, now time.Time)
	Tick(ctx context.Context, now time.Time)
	Pending() bool
}

// Settings tunes the kernel journal monitor. Monitor names the feature it serves in alerts about the
// stream itself, and StatePath is where the cursor is persisted; empty disables persistence.
type Settings struct {
	ServerName string
	StatePath  string
	Monitor    string
	Category   notify.Category
}

// Monitor follows the kernel journal, reports stream problems in the name of the feature it
// serves, and persists the position that every sink has fully reported.
type Monitor struct {
	sender          notify.Notifier
	runner          cmdexec.Runner
	logger          *slog.Logger
	clock           func() time.Time
	path            string
	server          string
	label           string
	category        notify.Category
	sinks           []Sink
	downtime        time.Duration
	heartbeat       time.Duration
	tick            time.Duration
	grace           time.Duration
	streamBase      time.Duration
	oversizedWindow time.Duration
}

// NewMonitor creates a monitor that hands the kernel journal to sinks and resumes from the cursor
// stored at settings.StatePath.
func NewMonitor(runner cmdexec.Runner, notifier notify.Notifier, settings Settings, sinks ...Sink) *Monitor {
	return &Monitor{
		sender:          notifier,
		runner:          runner,
		logger:          slog.Default(),
		clock:           time.Now,
		path:            settings.StatePath,
		server:          settings.ServerName,
		label:           settings.Monitor,
		category:        settings.Category,
		sinks:           sinks,
		heartbeat:       heartbeatInterval,
		tick:            progressInterval,
		grace:           journal.BacklogGrace,
		streamBase:      journal.RetryBase,
		oversizedWindow: oversizedAlertWindow,
	}
}

// Run follows the kernel journal until ctx is done. The progress callback is invoked whenever the
// monitor proves that it is still advancing, which lets a watchdog tell a stalled daemon from an
// idle one.
func (m *Monitor) Run(ctx context.Context, progress func()) {
	saved := m.saved()
	started := m.clock()
	m.downtime = elapsed(saved, started)
	current := position{seen: saved.KernelCursor, acked: saved.KernelCursor, persisted: saved.KernelCursor}
	missed := journal.NewBacklog(m.downtime, saved.KernelCursor != "")

	var resumeSince time.Time
	var supervisor journal.Supervisor
	var lastOversized time.Time
	cursorCleared := false
	for ctx.Err() == nil {
		ran, err := m.watch(ctx, &current, missed, started, resumeSince, &lastOversized, progress)
		if ctx.Err() != nil {
			return
		}
		if ran >= journal.StableSession {
			cursorCleared = false
		}
		alert := m.restart(ctx, &supervisor, ran, err, progress)
		resumeSince, cursorCleared = m.recover(&current, started, resumeSince, alert, cursorCleared)
	}
}

func (m *Monitor) saved() state.State {
	if m.path == "" {
		return state.State{}
	}
	saved, err := state.Load(m.path)
	if err != nil {
		m.logger.Warn("kernel state is unreadable, starting from the live journal", "error", err)
		return state.State{}
	}
	return saved
}

func elapsed(saved state.State, started time.Time) time.Duration {
	if saved.SavedAt.IsZero() {
		return 0
	}
	return max(started.Sub(saved.SavedAt), 0)
}

func (m *Monitor) recover(current *position, started, resumeSince time.Time, alert, cursorCleared bool) (time.Time, bool) {
	if alert && current.seen != "" && !cursorCleared {
		m.logger.Warn("clearing failing kernel journal cursor and falling back to timestamp resume", "cursor", current.seen)
		nextSince := journal.FallbackSince(current.seenAt, started, resumeSince)
		current.reset()
		return nextSince, true
	}
	if current.seen == "" && resumeSince.IsZero() && started.Unix() >= 0 {
		return started, cursorCleared
	}
	return resumeSince, cursorCleared
}

type position struct {
	seenAt    time.Time
	seen      string
	acked     string
	persisted string
}

func (p *position) observe(cursor string, at time.Time) {
	p.seen = cursor
	if !at.IsZero() && at.Unix() >= 0 {
		p.seenAt = at
	}
}

func (p *position) reset() {
	p.seen = ""
	p.acked = ""
	p.persisted = ""
}
