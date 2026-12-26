// Package storage reports storage and filesystem errors that the kernel logs, condensing error
// storms into one report per burst and periodic summaries.
package storage

import (
	"context"
	"log/slog"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/kernel"
	"github.com/webstudiobond/sys-monitor/internal/notify"
)

const (
	maxFaults   = 64
	maxCooldown = 24 * time.Hour
)

// Settings tunes the storage error sink. Burst is how long errors that follow the first one are
// collected before they are reported together; zero reports the first error at once. Cooldown is
// how long one device and error class then holds back the next report, and how long its errors
// must stop before its episode ends.
type Settings struct {
	ServerName string
	Burst      time.Duration
	Cooldown   time.Duration
}

// Sink reports storage and filesystem errors from the kernel journal. Errors are counted per
// error class and device. The first error of a device opens a burst window and everything
// collected until it closes is reported in one message; while errors keep coming, the next report
// waits for a cooldown that doubles after every summary up to a day. Once a device stays quiet
// for a cooldown, its episode ends with a closing summary of what was not reported yet.
type Sink struct {
	notifier            notify.Notifier
	logger              *slog.Logger
	clock               func() time.Time
	faults              map[faultKey]*fault
	nameCache           map[string]nameCacheEntry
	burst               *burstWindow
	retryAt             time.Time
	server              string
	namesDir            string
	queue               []notify.Message
	wait                time.Duration
	gap                 time.Duration
	retryBase           time.Duration
	attempts            int
	replaying           bool
	nameFailureReported bool
}

// NewSink creates a sink that reports storage errors to notifier.
func NewSink(notifier notify.Notifier, settings Settings) *Sink {
	return &Sink{
		notifier:  notifier,
		logger:    slog.Default(),
		clock:     time.Now,
		faults:    make(map[faultKey]*fault),
		nameCache: make(map[string]nameCacheEntry),
		server:    settings.ServerName,
		namesDir:  sysDir,
		wait:      settings.Burst,
		gap:       settings.Cooldown,
		retryBase: sendRetryBase,
	}
}

// Observe consumes one kernel record in journal order. Errors that happened while the daemon was
// down are only counted until Settle reports them together.
func (s *Sink) Observe(ctx context.Context, record kernel.Record) {
	event, matched := classify(record.Message)
	if !matched {
		return
	}
	now := s.clock()
	event.name = s.volumeName(event.device, now)
	if record.Missed {
		s.add(event, eventTime(record.At, now), now, true)
		return
	}
	s.advance(ctx, now)
	current := s.add(event, eventTime(record.At, now), now, false)
	if !current.next.IsZero() {
		return
	}
	switch {
	case s.wait == 0:
		s.closeBurst(ctx, now)
	case s.burst == nil:
		s.burst = &burstWindow{deadline: now.Add(s.wait)}
	}
}

// Settle ends the replay of the errors that happened during downtime by reporting them in one
// message that quotes the downtime. Their episode is counted from the report, so an error that
// keeps coming after the restart waits for the cooldown like any other reported one.
func (s *Sink) Settle(ctx context.Context, downtime time.Duration, now time.Time) {
	if !s.replaying {
		return
	}
	s.replaying = false
	faults := s.fresh()
	s.enqueue(faults, replayReport, downtime, now)
	for _, current := range faults {
		current.seenAt = now
	}
	s.markReported(faults, now, false)
	s.deliver(ctx, now)
}

// Tick closes a burst window whose time has passed, sends the summaries that are due, ends the
// episodes that went quiet, and retries undelivered reports.
func (s *Sink) Tick(ctx context.Context, now time.Time) {
	s.advance(ctx, now)
}

// Stop reports at once the errors that wait for their burst window, so a restart neither loses
// nor replays them. A report whose delivery failed lately still waits for its retry.
func (s *Sink) Stop(ctx context.Context, now time.Time) {
	if s.burst != nil {
		s.closeBurst(ctx, now)
	} else {
		s.deliver(ctx, now)
	}
}

// Pending reports whether a report is still owed for records the sink has seen, which keeps the
// shared cursor behind them. Errors that wait for a cooldown do not: their report is a summary,
// not the one that raises the alarm.
func (s *Sink) Pending() bool {
	return s.replaying || s.burst != nil || len(s.queue) > 0
}

func (s *Sink) advance(ctx context.Context, now time.Time) {
	if s.burst != nil && !now.Before(s.burst.deadline) {
		s.closeBurst(ctx, now)
	}
	if s.burst == nil {
		s.sweep(now)
	}
	s.summarize(ctx, now)
	s.deliver(ctx, now)
}

func eventTime(at, now time.Time) time.Time {
	if at.IsZero() || at.After(now) {
		return now
	}
	return at
}
