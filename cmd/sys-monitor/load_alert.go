package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/notify"
)

const (
	maxLoadCooldown      = 15 * time.Minute
	maxLoadCooldownShift = 4
)

type loadAlertGate struct {
	lastAlert time.Time
	base      time.Duration
	streak    int
}

func (g *loadAlertGate) allow(now time.Time) bool {
	if g.base <= 0 || g.lastAlert.IsZero() {
		return true
	}
	elapsed := now.Sub(g.lastAlert)
	return elapsed < 0 || elapsed >= g.delay()
}

func (g *loadAlertGate) delay() time.Duration {
	if g.base <= 0 {
		return 0
	}
	ceiling := max(g.base, maxLoadCooldown)
	delay := g.base
	for range min(max(g.streak-1, 0), maxLoadCooldownShift) {
		if delay > ceiling/2 {
			return ceiling
		}
		delay *= 2
	}
	return min(delay, ceiling)
}

func (g *loadAlertGate) recordSent(now time.Time) {
	if g.base <= 0 {
		return
	}
	g.lastAlert = now
	g.streak++
}

func (g *loadAlertGate) recordHealthy() {
	g.streak = 0
}

func watchLoad(ctx context.Context, monitor loadProbe, dispatcher *notify.Dispatcher, cooldown, housekeeping time.Duration, now func() time.Time, progress func()) {
	ticker := time.NewTicker(monitor.Interval())
	defer ticker.Stop()
	alive := time.NewTicker(housekeeping)
	defer alive.Stop()

	gate := loadAlertGate{base: cooldown}
	for {
		select {
		case <-ctx.Done():
			return
		case <-alive.C:
			progress()
		case <-ticker.C:
			checkLoad(ctx, monitor, dispatcher, &gate, now, progress)
			progress()
		}
	}
}

func checkLoad(ctx context.Context, monitor loadProbe, dispatcher *notify.Dispatcher, gate *loadAlertGate, now func() time.Time, progress func()) {
	overloaded, err := monitor.Overloaded()
	if err != nil {
		slog.Error("load check failed", "error", err)
		return
	}
	if !overloaded {
		gate.recordHealthy()
		return
	}

	currentTime := now()
	if !gate.allow(currentTime) {
		slog.Debug("high load alert suppressed by cooldown", "delay", gate.delay())
		return
	}

	slog.Warn("high load detected, building the report")
	message, err := monitor.Report(ctx)
	if err != nil {
		slog.Error("high load report failed", "error", err)
		return
	}
	progress()
	turn, cancel := context.WithTimeout(ctx, notify.SendSlice)
	defer cancel()
	if err := dispatcher.Send(turn, *message); err != nil {
		slog.Error("high load notification failed", "error", err)
		return
	}
	gate.recordSent(now())
}
