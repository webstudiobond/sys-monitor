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
	stopTimeout          = 10 * time.Second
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
// for records it has seen holds back the persisted cursor by reporting Pending. Stop is called
// once when the monitor stops, so the sink can report at once what it was still holding back.
type Sink interface {
	Observe(ctx context.Context, record Record)
	Settle(ctx context.Context, downtime time.Duration, now time.Time)
	Tick(ctx context.Context, now time.Time)
	Stop(ctx context.Context, now time.Time)
	Pending() bool
}

// Settings tunes the kernel journal monitor. StatePath is where the cursor is persisted; empty
// disables persistence.
type Settings struct {
	ServerName string
	StatePath  string
}

// Monitor follows the kernel journal, reports stream problems as healthchecks of the daemon, and
// persists the position that every sink has fully reported. When it stops, every sink gets the
// chance to report what it was still holding back; the position is saved then unless a sink still
// owes a report, whose records the next start replays as a whole.
type Monitor struct {
	sender          notify.Notifier
	runner          cmdexec.Runner
	logger          *slog.Logger
	clock           func() time.Time
	path            string
	server          string
	sinks           []Sink
	downtime        time.Duration
	heartbeat       time.Duration
	tick            time.Duration
	grace           time.Duration
	collectLimit    time.Duration
	streamBase      time.Duration
	oversizedWindow time.Duration
	stopTimeout     time.Duration
	sendSlice       time.Duration
}

// NewMonitor creates a monitor that hands the kernel journal to sinks and resumes from the cursor
// stored at settings.StatePath, or from the last heartbeat of the state when it holds no cursor.
func NewMonitor(runner cmdexec.Runner, notifier notify.Notifier, settings Settings, sinks ...Sink) *Monitor {
	return &Monitor{
		sender:          notifier,
		runner:          runner,
		logger:          slog.Default(),
		clock:           time.Now,
		path:            settings.StatePath,
		server:          settings.ServerName,
		sinks:           sinks,
		heartbeat:       heartbeatInterval,
		tick:            progressInterval,
		grace:           journal.BacklogGrace,
		collectLimit:    journal.BacklogLimit,
		streamBase:      journal.RetryBase,
		oversizedWindow: oversizedAlertWindow,
		stopTimeout:     stopTimeout,
		sendSlice:       notify.SendSlice,
	}
}

// Run follows the kernel journal until ctx is done. The progress callback is invoked whenever the
// monitor proves that it is still advancing, which lets a watchdog tell a stalled daemon from an
// idle one.
func (m *Monitor) Run(ctx context.Context, progress func()) {
	saved := m.saved()
	started := m.clock()
	m.downtime = elapsed(saved.SavedAt, started)
	resumeSince := lastHeartbeat(saved.SavedAt)
	current := position{seen: saved.KernelCursor, acked: saved.KernelCursor, persisted: saved.KernelCursor}
	missed := journal.NewBacklog(m.downtime, saved.KernelCursor != "" || !resumeSince.IsZero(), m.collectLimit)

	var supervisor journal.Supervisor
	var lastOversized time.Time
	cursorCleared := false
	for ctx.Err() == nil {
		ran, err := m.watch(ctx, &current, missed, started, resumeSince, &lastOversized, progress)
		if ctx.Err() != nil {
			break
		}
		if ran >= journal.StableSession {
			cursorCleared = false
		}
		alert := m.restart(ctx, &supervisor, ran, err, progress)
		resumeSince, cursorCleared = m.recover(&current, started, resumeSince, alert, cursorCleared)
	}
	m.stop(ctx, &current)
}

func (m *Monitor) stop(ctx context.Context, current *position) {
	bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), m.stopTimeout)
	defer cancel()
	now := m.clock()
	for _, sink := range m.sinks {
		sink.Stop(bounded, now)
	}
	if m.pending() {
		return
	}
	current.acked = current.seen
	m.persist(current)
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

func elapsed(savedAt, started time.Time) time.Duration {
	if !usable(savedAt) {
		return 0
	}
	return max(started.Sub(savedAt), 0)
}

func lastHeartbeat(savedAt time.Time) time.Time {
	if !usable(savedAt) {
		return time.Time{}
	}
	return savedAt
}

func usable(at time.Time) bool {
	return !at.IsZero() && at.Unix() >= 0
}

func (m *Monitor) recover(current *position, started, resumeSince time.Time, alert, cursorCleared bool) (time.Time, bool) {
	if alert && current.seen != "" && !cursorCleared {
		m.logger.Warn("clearing failing kernel journal cursor and falling back to timestamp resume", "cursor", current.seen)
		nextSince := journal.FallbackSince(current.seenAt, started, resumeSince)
		current.reset()
		return nextSince, true
	}
	if current.seen == "" && resumeSince.IsZero() && usable(started) {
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
	if usable(at) {
		p.seenAt = at
	}
}

func (p *position) reset() {
	p.seen = ""
	p.acked = ""
	p.persisted = ""
}
