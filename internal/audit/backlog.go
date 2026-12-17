package audit

import "time"

const (
	individualLimit    = 20
	individualDowntime = 10 * time.Minute
	backlogGrace       = 15 * time.Second
)

type backlog struct {
	timer      *time.Timer
	collecting bool
	downtime   time.Duration
}

func newBacklog(downtime time.Duration, resuming bool) *backlog {
	if !resuming {
		return &backlog{}
	}
	return &backlog{collecting: true, downtime: downtime}
}

func (b *backlog) arm(grace time.Duration) {
	if !b.collecting {
		return
	}
	if b.timer != nil {
		b.timer.Stop()
	}
	b.timer = time.NewTimer(grace)
}

func (b *backlog) deadline() <-chan time.Time {
	if !b.collecting || b.timer == nil {
		return nil
	}
	return b.timer.C
}

func (b *backlog) close() {
	b.collecting = false
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
}
