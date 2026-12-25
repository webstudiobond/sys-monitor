package audit

import (
	"context"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/journal"
	"github.com/webstudiobond/sys-monitor/internal/state"
)

func (m *Monitor) watch(ctx context.Context, tracker *pipeline, missed *journal.Backlog, started time.Time, lastOversized *time.Time, progress func()) (time.Duration, error) {
	stream := journal.Open(ctx, m.runner, journal.Args(tracker.seen, tracker.since, sshUnitMatch, sshdUnitMatch, rootMatch))
	defer stream.Close()
	opened := m.clock()
	report(progress)
	missed.Arm(m.grace)

	ticker := time.NewTicker(m.tick)
	defer ticker.Stop()

	oversized := stream.Oversized()
	lastSaved := opened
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
		case <-ticker.C:
			report(progress)
			if now := m.clock(); now.Sub(lastSaved) >= m.heartbeat {
				lastSaved = now
				m.confirm(tracker, now)
			}
		case <-retry:
			report(progress)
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
	if missed.Collecting() && (current.At.After(started) || !missed.Extend(m.grace)) {
		m.settle(tracker, missed)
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
	now := m.clock()
	if missed.Collecting() {
		tracker.deferLogin(&missedLogin{current: &detected, at: current.At, identity: detected.identity()}, now)
		return
	}
	tracker.takeLogin(&detected, current.At, now)
}

func (m *Monitor) handleOversized(ctx context.Context, lastAlert *time.Time, size int64) {
	m.logger.Warn("skipping oversized SSH journal record", "bytes", size, "limit", journal.LineLimit)
	now := m.clock()
	if !lastAlert.IsZero() && now.Sub(*lastAlert) < m.oversizedWindow {
		return
	}
	*lastAlert = now
	turn, cancel := m.slice(ctx)
	defer cancel()
	if err := m.sender.Send(turn, oversizedMessage(m.server, size, journal.LineLimit, now)); err != nil {
		m.logger.Error("oversized journal alert cannot be delivered", "error", err)
	}
}

func (m *Monitor) settle(tracker *pipeline, missed *journal.Backlog) {
	downtime := missed.Downtime()
	missed.Close()
	tracker.settle(downtime, m.clock())
}

func (m *Monitor) dispatch(ctx context.Context, tracker *pipeline) <-chan time.Time {
	now := m.clock()
	if now.Before(tracker.retryAt) {
		return time.After(retryWait(now, tracker.retryAt))
	}
	tracker.retryAt = time.Time{}
	turn, cancel := m.slice(ctx)
	defer cancel()
	delivered, err := tracker.deliver(turn, m.sender, now)
	if delivered && tracker.acked != tracker.persisted {
		m.confirm(tracker, now)
	}
	if err != nil {
		wait := sendRetryDelay(m.retryBase, tracker.attempts)
		m.logger.Error("SSH login notification failed, retrying", "error", err, "attempt", tracker.attempts)
		tracker.retryAt = now.Add(wait)
		return time.After(wait)
	}
	if tracker.ready() {
		return time.After(0)
	}
	return nil
}

func retryWait(now, retryAt time.Time) time.Duration {
	return min(retryAt.Sub(now), maxSendDelay)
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

func (m *Monitor) slice(ctx context.Context) (context.Context, context.CancelFunc) {
	if m.sendSlice <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, m.sendSlice)
}

func (m *Monitor) selfAlert(ctx context.Context, failures int, cause error) {
	turn, cancel := m.slice(ctx)
	defer cancel()
	if err := m.sender.Send(turn, streamMessage(m.server, failures, cause, m.clock())); err != nil {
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

func (m *Monitor) confirm(tracker *pipeline, now time.Time) {
	if m.persist(tracker, now) {
		tracker.persisted = tracker.acked
	}
}

func (m *Monitor) persist(tracker *pipeline, now time.Time) bool {
	if m.path == "" {
		return true
	}
	err := state.Update(m.path, func(current *state.State) {
		current.Cursor = tracker.acked
		current.AuditResumeAt = tracker.resumeAt()
		current.SavedAt = now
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
