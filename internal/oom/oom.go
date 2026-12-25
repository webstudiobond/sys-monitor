// Package oom reports processes killed by the kernel out-of-memory killer, condensing kill storms
// into summaries.
package oom

import (
	"context"
	"log/slog"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/journal"
	"github.com/webstudiobond/sys-monitor/internal/kernel"
	"github.com/webstudiobond/sys-monitor/internal/notify"
)

const (
	maxWindow     = time.Hour
	sendRetryBase = 5 * time.Second
	maxSendShift  = 6
	maxSendDelay  = 5 * time.Minute
)

// Settings tunes the OOM kill sink.
type Settings struct {
	ServerName string
	Window     time.Duration
}

// Sink reports kernel OOM kills. The first kill after a quiet period is reported at once; kills
// that follow within the window are condensed into one summary when the window closes, and the
// window doubles after each busy one up to an hour, so a kill storm cannot flood the channels.
type Sink struct {
	notifier  notify.Notifier
	logger    *slog.Logger
	clock     func() time.Time
	window    *killWindow
	missed    *missedKills
	outbox    outbox
	server    string
	context   killContext
	base      time.Duration
	nextSize  time.Duration
	retryBase time.Duration
}

// NewSink creates a sink that reports kills to notifier. A zero window reports every kill on its
// own.
func NewSink(notifier notify.Notifier, settings Settings) *Sink {
	return &Sink{
		notifier:  notifier,
		logger:    slog.Default(),
		clock:     time.Now,
		server:    settings.ServerName,
		base:      settings.Window,
		nextSize:  settings.Window,
		retryBase: sendRetryBase,
	}
}

// Observe consumes one kernel record in journal order.
func (s *Sink) Observe(ctx context.Context, record kernel.Record) {
	event, killed := s.context.observe(record)
	if !killed {
		return
	}
	if record.Missed {
		s.deferKill(&event)
		return
	}
	s.report(ctx, &event)
}

// Settle ends the replay of the kills that happened during downtime: the first is reported in
// detail and the rest as one summary.
func (s *Sink) Settle(ctx context.Context, downtime time.Duration, now time.Time) {
	replay := s.missed
	if replay == nil {
		return
	}
	s.missed = nil
	s.outbox.offer(killMessage(s.server, replay.first, now), replay.first)
	if replay.rest.total > 0 {
		replay.rest.downtime = downtime
		s.outbox.merge(&replay.rest)
	}
	s.flush(ctx, now)
}

// Tick closes a condensation window whose time has passed and retries undelivered alerts.
func (s *Sink) Tick(ctx context.Context, now time.Time) {
	if s.window != nil && !now.Before(s.window.deadline) {
		s.closeWindow()
	}
	s.flush(ctx, now)
}

// Stop reports at once the kills that wait for the condensation window, so a restart neither loses
// nor replays them. An alert whose delivery failed lately still waits for its retry.
func (s *Sink) Stop(ctx context.Context, now time.Time) {
	if s.window != nil {
		s.closeWindow()
	}
	s.flush(ctx, now)
}

// Pending reports whether a report is still owed for records the sink has seen, which keeps the
// shared cursor behind them.
func (s *Sink) Pending() bool {
	return s.missed != nil || !s.outbox.empty() || (s.window != nil && s.window.batch.total > 0) ||
		s.context.awaiting(s.clock())
}

func (s *Sink) deferKill(event *kill) {
	if s.missed == nil {
		s.missed = &missedKills{}
	}
	s.missed.add(event)
}

func (s *Sink) report(ctx context.Context, event *kill) {
	now := s.clock()
	if s.window != nil && !now.Before(s.window.deadline) {
		s.closeWindow()
		s.flush(ctx, now)
	}
	if s.base > 0 && s.window != nil {
		s.window.batch.add(event)
	} else {
		s.outbox.offer(killMessage(s.server, event, now), event)
		if s.base > 0 {
			s.window = &killWindow{size: s.nextSize, deadline: now.Add(s.nextSize)}
		}
	}
	s.flush(ctx, now)
}

func (s *Sink) closeWindow() {
	closed := s.window
	s.window = nil
	if closed.batch.total == 0 {
		s.nextSize = s.base
		return
	}
	s.nextSize = min(closed.size*2, maxWindow)
	s.outbox.merge(&closed.batch)
}

func (s *Sink) flush(ctx context.Context, now time.Time) {
	if s.outbox.empty() || now.Before(s.outbox.retryAt) {
		return
	}
	sent := false
	for !s.outbox.empty() {
		if ctx.Err() != nil {
			return
		}
		message := s.outbox.next(s.server, now)
		if err := s.notifier.Send(ctx, message); err != nil {
			if sent && ctx.Err() != nil {
				return
			}
			s.outbox.attempts++
			s.outbox.retryAt = now.Add(journal.Backoff(s.retryBase, s.outbox.attempts, maxSendShift, maxSendDelay))
			s.logger.Error("OOM kill notification failed, retrying", "error", err, "attempt", s.outbox.attempts)
			return
		}
		s.outbox.attempts = 0
		s.outbox.retryAt = time.Time{}
		s.outbox.pop()
		sent = true
	}
}
