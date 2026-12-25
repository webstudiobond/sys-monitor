package kernel

import (
	"context"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/journal"
	"github.com/webstudiobond/sys-monitor/internal/state"
)

func (m *Monitor) watch(ctx context.Context, current *position, missed *journal.Backlog, started, since time.Time, lastOversized *time.Time, progress func()) (time.Duration, error) {
	stream := journal.Open(ctx, m.runner, journal.Args(current.seen, since, kernelMatch))
	defer stream.Close()
	opened := m.clock()
	report(progress)
	missed.Arm(m.grace)

	ticker := time.NewTicker(m.tick)
	defer ticker.Stop()

	oversized := stream.Oversized()
	lastSaved := m.clock()
	awaiting := false
	for {
		select {
		case <-ctx.Done():
			return m.clock().Sub(opened), nil
		case entry, ok := <-stream.Entries():
			if !ok {
				stream.Close()
				return m.clock().Sub(opened), <-stream.Exit()
			}
			m.handle(ctx, entry, current, missed, started, progress)
			awaiting = m.confirm(current, awaiting)
		case size, ok := <-oversized:
			if !ok {
				oversized = nil
				continue
			}
			m.handleOversized(ctx, lastOversized, size)
		case <-ticker.C:
			report(progress)
			now := m.clock()
			m.tickSinks(ctx, now)
			awaiting = m.confirm(current, awaiting)
			if now.Sub(lastSaved) >= m.heartbeat {
				lastSaved = now
				m.persist(current)
			}
		case <-missed.Deadline():
			m.settle(ctx, missed)
			report(progress)
			awaiting = m.confirm(current, awaiting)
		}
	}
}

func (m *Monitor) handle(ctx context.Context, entry journal.Entry, current *position, missed *journal.Backlog, started time.Time, progress func()) {
	report(progress)
	current.observe(entry.Cursor, entry.At)
	record := Record{Cursor: entry.Cursor, At: entry.At, Message: entry.Message}
	if missed.Collecting() {
		if entry.At.After(started) || !missed.Extend(m.grace) {
			m.settle(ctx, missed)
			report(progress)
		} else {
			record.Missed = true
		}
	}
	turn, cancel := m.slice(ctx)
	defer cancel()
	for _, sink := range m.sinks {
		sink.Observe(turn, record)
	}
}

func (m *Monitor) handleOversized(ctx context.Context, lastAlert *time.Time, size int64) {
	m.logger.Warn("skipping oversized kernel journal record", "bytes", size, "limit", journal.LineLimit)
	now := m.clock()
	if !lastAlert.IsZero() && now.Sub(*lastAlert) < m.oversizedWindow {
		return
	}
	*lastAlert = now
	turn, cancel := m.slice(ctx)
	defer cancel()
	if err := m.sender.Send(turn, oversizedMessage(m.server, size, journal.LineLimit, now)); err != nil {
		m.logger.Error("oversized kernel journal alert cannot be delivered", "error", err)
	}
}

func (m *Monitor) settle(ctx context.Context, missed *journal.Backlog) {
	missed.Close()
	now := m.clock()
	turn, cancel := m.slice(ctx)
	defer cancel()
	for _, sink := range m.sinks {
		sink.Settle(turn, m.downtime, now)
	}
}

func (m *Monitor) tickSinks(ctx context.Context, now time.Time) {
	turn, cancel := m.slice(ctx)
	defer cancel()
	for _, sink := range m.sinks {
		sink.Tick(turn, now)
	}
}

func (m *Monitor) slice(ctx context.Context) (context.Context, context.CancelFunc) {
	if m.sendSlice <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, m.sendSlice)
}

func (m *Monitor) confirm(current *position, wasAwaiting bool) bool {
	awaiting := m.pending()
	if awaiting {
		return true
	}
	current.acked = current.seen
	if wasAwaiting {
		m.persist(current)
	}
	return false
}

func (m *Monitor) pending() bool {
	for _, sink := range m.sinks {
		if sink.Pending() {
			return true
		}
	}
	return false
}

func (m *Monitor) persist(current *position) {
	if current.acked == "" || current.acked == current.persisted {
		return
	}
	if m.path == "" {
		current.persisted = current.acked
		return
	}
	err := state.Update(m.path, func(saved *state.State) {
		saved.KernelCursor = current.acked
	})
	if err != nil {
		m.logger.Error("kernel state cannot be saved", "error", err)
		return
	}
	current.persisted = current.acked
}

func report(progress func()) {
	if progress != nil {
		progress()
	}
}
