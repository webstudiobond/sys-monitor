package load

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/config"
	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/printable"
)

const (
	maxRestartSamples  = 256
	maxRestartCooldown = 24 * time.Hour
)

type restartSample struct {
	at    time.Time
	count uint64
}

type unitRestartState struct {
	nextAlert   time.Time
	samples     []restartSample
	wait        time.Duration
	lastCount   uint64
	initialized bool
	inLoop      bool
}

type restartTracker struct {
	units     map[string]*unitRestartState
	window    time.Duration
	cooldown  time.Duration
	threshold uint64
	enabled   bool
}

func newRestartTracker(cfg config.UnitRestartsConfig, capacity int) *restartTracker {
	if !cfg.Enabled || cfg.Threshold <= 0 {
		return &restartTracker{}
	}
	return &restartTracker{
		units:     make(map[string]*unitRestartState, capacity),
		window:    cfg.Window,
		cooldown:  cfg.Cooldown,
		threshold: uint64(cfg.Threshold),
		enabled:   true,
	}
}

func (t *restartTracker) observe(unit string, count uint64, ok bool, now time.Time) (recent uint64, alert bool) {
	if !t.enabled || !ok {
		return 0, false
	}
	st := t.stateFor(unit)
	if !st.initialized {
		st.lastCount = count
		st.initialized = true
		return 0, false
	}
	st.prune(now, t.window)
	switch {
	case count < st.lastCount:
		st.lastCount = count
		if count > 0 {
			st.recordSample(now, count, t.window)
		}
	case count > st.lastCount:
		delta := count - st.lastCount
		st.lastCount = count
		st.recordSample(now, delta, t.window)
	}
	recent = st.sumSamples()
	if recent == 0 {
		if st.inLoop {
			st.inLoop = false
			st.nextAlert = time.Time{}
			st.wait = 0
			slog.Info("unit restart loop cleared", "unit", unit)
		}
		return 0, false
	}
	if recent < t.threshold {
		return recent, false
	}
	if !st.nextAlert.IsZero() && now.Before(st.nextAlert) {
		return recent, false
	}
	return recent, true
}

func (t *restartTracker) recordReported(unit string, now time.Time) {
	st := t.stateFor(unit)
	st.inLoop = true
	if st.wait <= 0 {
		st.wait = t.cooldown
	}
	st.nextAlert = now.Add(st.wait)
	st.wait = min(2*st.wait, maxRestartCooldown)
}

func (t *restartTracker) stateFor(unit string) *unitRestartState {
	st, exists := t.units[unit]
	if !exists {
		st = &unitRestartState{}
		t.units[unit] = st
	}
	return st
}

func (st *unitRestartState) recordSample(at time.Time, delta uint64, window time.Duration) {
	if n := len(st.samples); n > 0 {
		bucket := max(window/maxRestartSamples, 0)
		if at.Sub(st.samples[n-1].at) < bucket {
			st.samples[n-1].count = saturatingAdd(st.samples[n-1].count, delta)
			return
		}
	}
	if len(st.samples) >= maxRestartSamples {
		st.samples[0] = restartSample{
			at:    st.samples[0].at,
			count: saturatingAdd(st.samples[0].count, st.samples[1].count),
		}
		st.samples = append(st.samples[:1], st.samples[2:]...)
	}
	st.samples = append(st.samples, restartSample{at: at, count: delta})
}

func (st *unitRestartState) prune(now time.Time, window time.Duration) {
	keep := 0
	for keep < len(st.samples) && now.Sub(st.samples[keep].at) > window {
		keep++
	}
	if keep == 0 {
		return
	}
	remaining := copy(st.samples, st.samples[keep:])
	st.samples = st.samples[:remaining]
}

func (st *unitRestartState) sumSamples() uint64 {
	var total uint64
	for _, sample := range st.samples {
		total = saturatingAdd(total, sample.count)
	}
	return total
}

func saturatingAdd(a, b uint64) uint64 {
	if a > math.MaxUint64-b {
		return math.MaxUint64
	}
	return a + b
}

func (m *UnitMonitor) reportRestartLoop(ctx context.Context, notifier notify.Notifier, status *unitStatus, recent uint64, now time.Time) {
	logs := m.fetchUnitRestartLogs(ctx, status.unit)
	msg := unitRestartingMessage(m.server, status, recent, m.restarts.window, logs, now)
	if err := notifier.Send(ctx, msg); err != nil {
		slog.Error("unit restart notification failed", "unit", status.unit, "error", err)
		return
	}
	m.restarts.recordReported(status.unit, now)
}

func (m *UnitMonitor) fetchUnitRestartLogs(ctx context.Context, unit string) string {
	logs, err := m.fetchJournalExcerpt(ctx, "--unit="+unit)
	if err != nil {
		slog.Warn("unit restart logs could not be read", "unit", unit, "error", err)
		return ""
	}
	return logs
}

func unitRestartingMessage(server string, status *unitStatus, recent uint64, window time.Duration, logs string, now time.Time) notify.Message {
	var body strings.Builder
	fmt.Fprintf(&body, "Time: %s\nUnit: %s\nState: %s\nRestarts: +%d in %s (total %d)",
		now.Format(time.DateTime), printable.Text(status.unit), formatUnitState(status), recent, window, status.restarts)
	if status.result != "" && (status.result != "success" || (status.execMainStatus != "" && status.execMainStatus != "0")) {
		fmt.Fprintf(&body, "\nResult: %s", formatUnitResult(status, ""))
	}
	appendUnitLogs(&body, logs)

	return notify.Message{
		Category: notify.CategoryUnits,
		ID:       rand.Text(),
		Title:    "🔁 Unit Restarting: " + server,
		Body:     body.String(),
	}
}
