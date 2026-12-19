package journal

import "time"

// Backlog holds records replayed after a restart until it is clear which of them were missed while
// the monitor was down, so that they are reported as one batch instead of a flood.
type Backlog struct {
	timer      *time.Timer
	collecting bool
	downtime   time.Duration
}

// NewBacklog returns a backlog for a monitor that resumes from a saved position and was down for
// downtime; without a saved position nothing can be replayed, and the backlog stays idle.
func NewBacklog(downtime time.Duration, resuming bool) *Backlog {
	if !resuming {
		return &Backlog{}
	}
	return &Backlog{collecting: true, downtime: downtime}
}

// Collecting reports whether replayed records are still being gathered.
func (b *Backlog) Collecting() bool {
	return b.collecting
}

// Downtime is how long the monitor was down before the replay started.
func (b *Backlog) Downtime() time.Duration {
	return b.downtime
}

// Arm restarts the grace period during which replayed records keep arriving.
func (b *Backlog) Arm(grace time.Duration) {
	if !b.collecting {
		return
	}
	if b.timer != nil {
		b.timer.Stop()
	}
	b.timer = time.NewTimer(grace)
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
