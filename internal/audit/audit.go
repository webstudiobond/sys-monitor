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
	heartbeatInterval    = time.Minute
	progressInterval     = 10 * time.Second
	sendRetryBase        = 5 * time.Second
	oversizedAlertWindow = time.Hour
)

// Settings tunes the SSH login monitor.
type Settings struct {
	ServerName   string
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
	retryBase       time.Duration
	streamBase      time.Duration
	repeat          time.Duration
	oversizedWindow time.Duration
}

// NewMonitor creates a monitor that resumes from the state stored in the systemd state directory.
func NewMonitor(runner cmdexec.Runner, notifier notify.Notifier, settings Settings) *Monitor {
	return newMonitor(runner, notifier, settings, DefaultStatePath)
}

func newMonitor(runner cmdexec.Runner, notifier notify.Notifier, settings Settings, path string) *Monitor {
	return &Monitor{
		sender:          notifier,
		runner:          runner,
		logger:          slog.Default(),
		clock:           time.Now,
		path:            path,
		server:          settings.ServerName,
		whitelist:       settings.Whitelist,
		heartbeat:       heartbeatInterval,
		tick:            progressInterval,
		grace:           journal.BacklogGrace,
		retryBase:       sendRetryBase,
		streamBase:      journal.RetryBase,
		repeat:          settings.RepeatWindow,
		oversizedWindow: oversizedAlertWindow,
	}
}

// Run follows the journal until ctx is done. The progress callback is invoked whenever the monitor
// proves that it is still advancing, which lets a watchdog tell a stuck daemon from an idle one.
func (m *Monitor) Run(ctx context.Context, progress func()) {
	saved, err := state.Load(m.path)
	if err != nil {
		m.logger.Warn("audit state is unreadable, starting from the live journal", "error", err)
		saved = state.State{}
	}

	started := m.clock()
	tracker := newPipeline(m.server, saved.Cursor, m.repeat)
	hasSince := !saved.SavedAt.IsZero() && saved.SavedAt.Unix() >= 0
	resuming := saved.Cursor != "" || hasSince
	downtime := max(started.Sub(saved.SavedAt), 0)
	missed := journal.NewBacklog(downtime, resuming)
	var resumeSince time.Time
	if hasSince {
		resumeSince = saved.SavedAt
	}
	var supervisor journal.Supervisor
	var lastOversized time.Time
	cursorCleared := false
	for ctx.Err() == nil {
		ran, err := m.watch(ctx, tracker, missed, started, resumeSince, &lastOversized, progress)
		if ctx.Err() != nil {
			return
		}
		if ran >= journal.StableSession {
			cursorCleared = false
		}
		alert := m.restart(ctx, &supervisor, ran, err, progress)
		resumeSince, cursorCleared = m.recoverStream(tracker, started, resumeSince, alert, cursorCleared)
	}
}

func (m *Monitor) recoverStream(tracker *pipeline, started, resumeSince time.Time, alert, cursorCleared bool) (time.Time, bool) {
	if alert && tracker.seen != "" && !cursorCleared {
		m.logger.Warn("clearing failing journal cursor and falling back to timestamp resume", "cursor", tracker.seen)
		nextSince := journal.FallbackSince(tracker.seenAt, started, resumeSince)
		tracker.resetCursor()
		return nextSince, true
	}
	if tracker.seen == "" && resumeSince.IsZero() && started.Unix() >= 0 {
		return started, cursorCleared
	}
	return resumeSince, cursorCleared
}

func (m *Monitor) watch(ctx context.Context, tracker *pipeline, missed *journal.Backlog, started, since time.Time, lastOversized *time.Time, progress func()) (time.Duration, error) {
	stream := journal.Open(ctx, m.runner, journal.Args(tracker.seen, since, sshUnitMatch, sshdUnitMatch))
	defer stream.Close()
	opened := m.clock()
	report(progress)
	missed.Arm(m.grace)

	ticker := time.NewTicker(m.tick)
	defer ticker.Stop()

	oversized := stream.Oversized()
	lastSaved := time.Now()
	retry := m.dispatch(ctx, tracker)
	for {
		select {
		case <-ctx.Done():
			return m.clock().Sub(opened), nil
		case current, ok := <-stream.Entries():
			if !ok {
				stream.Close()
				return m.clock().Sub(opened), <-stream.Exit()
			}
			m.handle(tracker, missed, current, started, progress)
			retry = m.dispatchWhenIdle(ctx, tracker, retry)
		case size, ok := <-oversized:
			if !ok {
				oversized = nil
				continue
			}
			m.handleOversized(ctx, lastOversized, size)
		case now := <-ticker.C:
			report(progress)
			if now.Sub(lastSaved) >= m.heartbeat {
				lastSaved = now
				if m.persist(tracker.acked, now) {
					tracker.persisted = tracker.acked
				}
			}
		case <-retry:
			retry = m.dispatch(ctx, tracker)
		case <-missed.Deadline():
			m.settle(tracker, missed)
			retry = m.dispatchWhenIdle(ctx, tracker, retry)
		}
	}
}

func (m *Monitor) handle(tracker *pipeline, missed *journal.Backlog, current journal.Entry, started time.Time, progress func()) {
	report(progress)
	tracker.observe(current.Cursor, current.At)
	if missed.Collecting() {
		if current.At.After(started) {
			m.settle(tracker, missed)
		} else {
			missed.Arm(m.grace)
		}
	}

	detected, ok := parseLogin(current.Message)
	if !ok {
		tracker.skip()
		return
	}
	if m.whitelisted(&detected) {
		tracker.skip()
		return
	}
	if missed.Collecting() {
		tracker.deferLogin(&missedLogin{current: &detected, at: current.At, identity: detected.identity()}, time.Now())
		return
	}
	tracker.takeLogin(&detected, current.At, time.Now())
}

func (m *Monitor) handleOversized(ctx context.Context, lastAlert *time.Time, size int64) {
	m.logger.Warn("skipping oversized SSH journal record", "bytes", size, "limit", journal.LineLimit)
	now := time.Now()
	if !lastAlert.IsZero() && now.Sub(*lastAlert) < m.oversizedWindow {
		return
	}
	*lastAlert = now
	if err := m.sender.Send(ctx, oversizedMessage(m.server, size, journal.LineLimit, now)); err != nil {
		m.logger.Error("oversized journal alert cannot be delivered", "error", err)
	}
}

func (m *Monitor) settle(tracker *pipeline, missed *journal.Backlog) {
	downtime := missed.Downtime()
	missed.Close()
	tracker.settle(downtime, time.Now())
}

func (m *Monitor) dispatch(ctx context.Context, tracker *pipeline) <-chan time.Time {
	delivered, err := tracker.deliver(ctx, m.sender, time.Now())
	if delivered && tracker.acked != tracker.persisted {
		if m.persist(tracker.acked, time.Now()) {
			tracker.persisted = tracker.acked
		}
	}
	if err != nil {
		m.logger.Error("SSH login notification failed, retrying", "error", err, "attempt", tracker.attempts)
		return time.After(sendRetryDelay(m.retryBase, tracker.attempts))
	}
	return nil
}

func (m *Monitor) dispatchWhenIdle(ctx context.Context, tracker *pipeline, retry <-chan time.Time) <-chan time.Time {
	if retry != nil {
		return retry
	}
	return m.dispatch(ctx, tracker)
}

func (m *Monitor) restart(ctx context.Context, supervisor *journal.Supervisor, ran time.Duration, cause error, progress func()) bool {
	delay, failures, alert := supervisor.Ended(ran, m.streamBase)
	m.logger.Warn("SSH journal stream ended, restarting", "attempt", failures, "delay", delay, "error", cause)
	report(progress)
	if alert {
		m.selfAlert(ctx, failures, cause)
	}

	timer := time.NewTimer(delay)
	defer timer.Stop()
	ticker := time.NewTicker(m.tick)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return alert
		case <-ticker.C:
			report(progress)
		case <-timer.C:
			report(progress)
			return alert
		}
	}
}

func (m *Monitor) selfAlert(ctx context.Context, failures int, cause error) {
	if err := m.sender.Send(ctx, streamMessage(m.server, failures, cause, time.Now())); err != nil {
		m.logger.Error("journal stream alert cannot be delivered", "error", err)
	}
}

func (m *Monitor) whitelisted(current *login) bool {
	addr := current.address()
	for _, rule := range m.whitelist {
		if rule.Matches(current.user, addr, current.fingerprint) {
			m.logger.Info("whitelisted SSH login", "user", current.user, "from", current.host)
			return true
		}
	}
	return false
}

func (m *Monitor) persist(cursor string, at time.Time) bool {
	err := state.Update(m.path, func(current *state.State) {
		current.Cursor = cursor
		current.SavedAt = at
	})
	if err != nil {
		m.logger.Error("audit state cannot be saved", "error", err)
		return false
	}
	return true
}

func report(progress func()) {
	if progress != nil {
		progress()
	}
}
