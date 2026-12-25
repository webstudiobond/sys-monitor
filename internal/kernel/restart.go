package kernel

import (
	"context"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/journal"
)

func (m *Monitor) restart(ctx context.Context, supervisor *journal.Supervisor, ran time.Duration, cause error, progress func()) bool {
	delay, failures, alert := supervisor.Ended(ran, m.streamBase)
	m.logger.Warn("kernel journal stream ended, restarting", "attempt", failures, "delay", delay, "error", cause)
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
	turn, cancel := m.slice(ctx)
	defer cancel()
	if err := m.sender.Send(turn, streamMessage(m.server, failures, cause, m.clock())); err != nil {
		m.logger.Error("kernel journal stream alert cannot be delivered", "error", err)
	}
}
