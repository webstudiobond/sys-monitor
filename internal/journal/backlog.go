package journal

import "time"

// Backlog holds records replayed after a restart until it is clear which of them were missed while
// the monitor was down, so that they are reported as one batch instead of a flood. The first
// replayed record starts a limit on how long the collection may last, so that a journal which keeps
// producing old records cannot hold back live alerts for good.
type Backlog struct {
	timer      *time.Timer
	until      time.Time
	downtime   time.Duration
	limit      time.Duration
	collecting bool
}

// NewBacklog returns a backlog for a monitor that resumes from a saved position and was down for
// downtime; without a saved position nothing can be replayed, and the backlog stays idle. A limit
// of zero or less lets the collection last as long as replayed records keep arriving.
func NewBacklog(downtime time.Duration, resuming bool, limit time.Duration) *Backlog {
	if !resuming {
		return &Backlog{}
	}
	return &Backlog{collecting: true, downtime: downtime, limit: limit}
}

// Collecting reports whether replayed records are still being gathered.
func (b *Backlog) Collecting() bool {
	return b.collecting
}

// Downtime is how long the monitor was down before the replay started.
func (b *Backlog) Downtime() time.Duration {
	return b.downtime
}

// Arm restarts the grace period during which replayed records keep arriving, for a stream that
// opened before anything was replayed or reopened in the middle of a replay. It never pushes the
// deadline past the limit a replay already started.
func (b *Backlog) Arm(grace time.Duration) {
	if !b.collecting {
		return
	}
	b.restart(grace, time.Now())
}

// Extend keeps the collection running for another grace after a replayed record arrived. The first
// replayed record starts the limit; Extend reports false once the limit has passed and whatever
// follows has to be handled as live.
func (b *Backlog) Extend(grace time.Duration) bool {
	if !b.collecting {
		return false
	}
	now := time.Now()
	if b.until.IsZero() && b.limit > 0 {
		b.until = now.Add(b.limit)
	}
	if !b.until.IsZero() && !now.Before(b.until) {
		return false
	}
	b.restart(grace, now)
	return true
}

// Deadline delivers the end of the grace period, or nil while nothing is collected.
func (b *Backlog) Deadline() <-chan time.Time {
	if !b.collecting || b.timer == nil {
		return nil
	}
	return b.timer.C
}

// Close ends the collection for good.
func (b *Backlog) Close() {
	b.collecting = false
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
}

func (b *Backlog) restart(grace time.Duration, now time.Time) {
	wait := grace
	if !b.until.IsZero() {
		wait = min(grace, max(b.until.Sub(now), 0))
	}
	if b.timer != nil {
		b.timer.Stop()
	}
	b.timer = time.NewTimer(wait)
}
