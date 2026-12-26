package storage

import (
	"context"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/journal"
	"github.com/webstudiobond/sys-monitor/internal/notify"
)

const (
	sendRetryBase    = 5 * time.Second
	maxSendShift     = 6
	maxSendDelay     = 5 * time.Minute
	maxQueuedReports = 64
)

func (s *Sink) closeBurst(ctx context.Context, now time.Time) {
	s.burst = nil
	faults := s.fresh()
	s.enqueue(faults, burstReport, 0, now)
	s.markReported(faults, now, false)
	s.deliver(ctx, now)
}

func (s *Sink) enqueue(faults []*fault, kind reportKind, downtime time.Duration, now time.Time) {
	message := faultMessage(s.server, faults, kind, downtime, now, location)
	s.logger.Warn("storage error report is queued", "title", message.Title, "faults", len(faults))
	if len(s.queue) == maxQueuedReports {
		s.logger.Warn("undelivered storage error reports fill the queue, the newest one replaces the previous tail",
			"dropped", s.queue[maxQueuedReports-1].Title, "title", message.Title)
		s.queue[maxQueuedReports-1] = message
		return
	}
	s.queue = append(s.queue, message)
}

func (s *Sink) deliver(ctx context.Context, now time.Time) {
	if len(s.queue) == 0 || now.Before(s.retryAt) {
		return
	}
	sent := false
	for len(s.queue) > 0 {
		if ctx.Err() != nil {
			return
		}
		if err := s.notifier.Send(ctx, s.queue[0]); err != nil {
			if sent && ctx.Err() != nil {
				return
			}
			s.attempts++
			s.retryAt = now.Add(journal.Backoff(s.retryBase, s.attempts, maxSendShift, maxSendDelay))
			s.logger.Error("storage error report cannot be delivered, retrying", "error", err, "attempt", s.attempts)
			return
		}
		s.attempts = 0
		s.retryAt = time.Time{}
		s.queue[0] = notify.Message{}
		s.queue = s.queue[1:]
		sent = true
	}
	s.queue = nil
}
