// Package reboot reports every new boot of the host, telling whether the daemon was stopped
// cleanly before the previous boot ended.
package reboot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/journal"
	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/state"
)

const (
	sendRetryBase  = 5 * time.Second
	maxSendShift   = 6
	maxSendDelay   = 5 * time.Minute
	stateRetryWait = time.Minute
)

// Settings tunes the reboot monitor. StatePath keeps the reported boot and the clean stop marker.
type Settings struct {
	ServerName string
	StatePath  string
}

// Monitor reports a boot of the host that differs from the recorded one and marks a clean stop of
// the daemon, so that the report of the next boot can tell a clean reboot from an abrupt one.
type Monitor struct {
	notifier   notify.Notifier
	logger     *slog.Logger
	clock      func() time.Time
	read       func() (boot, error)
	load       func(string) (state.State, error)
	update     func(string, func(*state.State)) error
	observedAt time.Time
	change     change
	path       string
	server     string
	running    boot
	retryBase  time.Duration
	stateWait  time.Duration
	pending    bool
	recorded   bool
	undecided  bool
}

// NewMonitor creates a monitor that reports new boots to notifier and keeps its records at
// settings.StatePath.
func NewMonitor(notifier notify.Notifier, settings Settings) *Monitor {
	return &Monitor{
		notifier:  notifier,
		logger:    slog.Default(),
		clock:     time.Now,
		read:      defaultBoot,
		load:      state.Load,
		update:    state.Update,
		path:      settings.StatePath,
		server:    settings.ServerName,
		retryBase: sendRetryBase,
		stateWait: stateRetryWait,
	}
}

// Observe reads the running boot and decides whether the host has booted again since the boot
// recorded last. It must run before any other monitor starts: their heartbeat overwrites the time
// of the last one before the previous boot ended, which the report quotes.
func (m *Monitor) Observe() {
	running, err := m.read()
	if err != nil {
		m.logger.Error("the running boot cannot be identified, new boots stay unreported until the daemon restarts", "error", err)
		return
	}
	m.running = running
	m.observedAt = m.clock()
	saved, err := m.load(m.path)
	if err != nil {
		if errors.Is(err, state.ErrCorrupt) {
			m.logger.Warn("reboot state is unreadable, treating this start as the first one", "error", err)
			m.decide(&state.State{})
			return
		}
		m.undecided = true
		m.logger.Warn("reboot state cannot be read, retrying until it becomes readable", "error", err)
		return
	}
	m.decide(&saved)
}

func (m *Monitor) decide(saved *state.State) {
	switch {
	case !bootIDPattern.MatchString(saved.BootID):
		m.logger.Info("recording the running boot without reporting it", "boot_id", m.running.id)
		m.record()
	case saved.BootID == m.running.id && saved.StoppedAt != nil:
		m.record()
	case saved.BootID == m.running.id:
		m.recorded = true
	default:
		m.pending = true
		m.change = newChange(m.running, saved, m.observedAt)
		m.logger.Warn("host reboot detected", "boot_id", m.running.id, "clean_stop", saved.StoppedAt != nil)
	}
}

func (m *Monitor) record() {
	if err := m.save(); err != nil {
		m.logger.Error("the running boot cannot be recorded, a reboot that follows is not reported", "error", err)
		return
	}
	m.recorded = true
}

// Run delivers the report that Observe decided on until it is delivered and records the boot.
// Once the daemon is asked to stop, it marks the stop as clean, unless the running boot is still
// unreported: a stop recorded then would belong to the report of this boot instead of the next one.
func (m *Monitor) Run(ctx context.Context) {
	if m.undecided && !m.resolve(ctx) {
		return
	}
	switch {
	case m.pending:
		m.report(ctx)
	case m.running.id != "" && !m.recorded:
		m.recorded = m.persist(ctx)
	}
	<-ctx.Done()
	if m.recorded {
		m.markStopped()
	}
}

func (m *Monitor) resolve(ctx context.Context) bool {
	for {
		if !m.waitFor(ctx, m.stateWait) {
			return false
		}
		saved, err := m.load(m.path)
		if err == nil {
			m.undecided = false
			m.decide(&saved)
			return true
		}
		if errors.Is(err, state.ErrCorrupt) {
			m.undecided = false
			m.logger.Warn("reboot state is unreadable, treating this start as the first one", "error", err)
			m.decide(&state.State{})
			return true
		}
		m.logger.Debug("reboot state still cannot be read", "error", err)
	}
}

func (m *Monitor) save() error {
	err := m.update(m.path, func(current *state.State) {
		current.BootID = m.running.id
		current.StoppedAt = nil
	})
	if err != nil {
		return fmt.Errorf("record boot %s: %w", m.running.id, err)
	}
	return nil
}

func (m *Monitor) report(ctx context.Context) {
	for attempts := 1; ; attempts++ {
		err := m.notifier.Send(ctx, rebootMessage(m.server, &m.change, m.clock()))
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return
		}
		delay := journal.Backoff(m.retryBase, attempts, maxSendShift, maxSendDelay)
		m.logger.Error("the reboot report cannot be delivered, retrying", "error", err, "attempt", attempts, "delay", delay)
		if !m.waitFor(ctx, delay) {
			return
		}
	}
	m.logger.Info("host reboot reported", "boot_id", m.change.id, "clean_stop", m.change.stoppedAt != nil)
	m.recorded = m.persist(ctx)
}

func (m *Monitor) persist(ctx context.Context) bool {
	warned := false
	for ctx.Err() == nil {
		err := m.save()
		if err == nil {
			if warned {
				m.logger.Info("boot state recorded after previous write failure", "boot_id", m.running.id)
			}
			return true
		}
		if !warned {
			warned = true
			m.logger.Error("the reported boot cannot be recorded, retrying", "error", err)
		} else {
			m.logger.Debug("the reported boot still cannot be recorded", "error", err)
		}
		if !m.waitFor(ctx, m.stateWait) {
			break
		}
	}
	return false
}

func (m *Monitor) markStopped() {
	stoppedAt := m.clock()
	err := m.update(m.path, func(current *state.State) {
		current.StoppedAt = &stoppedAt
	})
	if err != nil {
		m.logger.Error("the clean stop cannot be recorded, the next boot is reported as unexpected", "error", err)
	}
}

func (m *Monitor) waitFor(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
