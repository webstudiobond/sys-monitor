// Package ntp watches whether the system clock stays synchronized and reports a clock that lost
// its synchronization. The state of the clock is read from the time service of the system over
// D-Bus, so the daemon never touches the clock itself.
package ntp

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/notify"
)

const maxCooldown = 24 * time.Hour

// Settings tunes the clock monitor. Grace is how long the clock must stay unsynchronized before
// the first alert of an episode. Cooldown is how long that alert holds back the next one, which
// then doubles after every alert up to a day; zero reports one alert per episode.
type Settings struct {
	ServerName    string
	CheckInterval time.Duration
	Grace         time.Duration
	Cooldown      time.Duration
}

// Status is what the system reports about its clock. NTPEnabled tells whether an NTP client is
// set up at all; it is only read when the clock is not synchronized, because a synchronized clock
// needs no alert whatever brought it there.
type Status struct {
	Synchronized bool
	NTPEnabled   bool
}

// Monitor reports a system clock that stays unsynchronized. An episode starts when the clock is
// first seen without synchronization; its first alert waits for the grace period, every further
// alert waits for the cooldown that doubles after each alert, and an alert that no channel
// accepted is sent again at the next check with the same identity. The gates are measured with
// the monotonic reading of the clock, so a step of the system clock, the very problem the monitor
// watches, can neither shorten nor lengthen them.
type Monitor struct {
	logger      *slog.Logger
	query       func(context.Context) (Status, error)
	clock       func() time.Time
	undelivered *notify.Message
	since       time.Time
	nextAlert   time.Time
	server      string
	interval    time.Duration
	grace       time.Duration
	cooldown    time.Duration
	wait        time.Duration
	reports     int
	unknown     bool
}

// NewMonitor creates a clock monitor for the host named in settings.
func NewMonitor(settings Settings) *Monitor {
	return &Monitor{
		logger:   slog.Default(),
		query:    QueryStatus,
		clock:    time.Now,
		server:   settings.ServerName,
		interval: settings.CheckInterval,
		grace:    settings.Grace,
		cooldown: settings.Cooldown,
	}
}

// Interval returns the delay between two consecutive checks of the clock.
func (m *Monitor) Interval() time.Duration {
	return m.interval
}

// Check queries the clock once and reports an unsynchronized clock whose gate has passed. A clock
// that cannot be queried is unknown rather than unsynchronized: nothing is alerted, and an open
// episode keeps its gate until the query succeeds again.
func (m *Monitor) Check(ctx context.Context, notifier notify.Notifier, now time.Time) {
	started := m.clock()
	status, err := m.query(ctx)
	if err != nil {
		m.recordUnknown(err)
		return
	}
	m.recordQueryable()

	now = m.advance(now, started)
	if status.Synchronized {
		m.closeEpisode(now)
		return
	}
	if m.since.IsZero() {
		m.openEpisode(now)
	}
	waiting := m.undelivered != nil
	if !waiting && (m.nextAlert.IsZero() || now.Before(m.nextAlert)) {
		return
	}
	m.report(ctx, notifier, status, now)
}

func (m *Monitor) advance(base, started time.Time) time.Time {
	if elapsed := m.clock().Sub(started); elapsed > 0 {
		return base.Add(elapsed)
	}
	return base
}

func (m *Monitor) recordUnknown(err error) {
	if m.unknown {
		return
	}
	m.unknown = true
	m.logger.Warn("clock synchronization cannot be queried, an unsynchronized clock goes unreported until the query succeeds", "error", err)
}

func (m *Monitor) recordQueryable() {
	if !m.unknown {
		return
	}
	m.unknown = false
	m.logger.Info("clock synchronization can be queried again")
}

func (m *Monitor) openEpisode(now time.Time) {
	m.since = now
	m.nextAlert = now.Add(m.grace)
	m.wait = m.cooldown
	m.reports = 0
	m.logger.Warn("system clock is not synchronized", "alert_after", m.grace)
}

func (m *Monitor) closeEpisode(now time.Time) {
	if m.since.IsZero() {
		return
	}
	m.logger.Info("system clock is synchronized again", "unsynchronized_for", now.Sub(m.since),
		"reports", m.reports, "undelivered", m.undelivered != nil)
	m.since = time.Time{}
	m.nextAlert = time.Time{}
	m.undelivered = nil
	m.wait = 0
	m.reports = 0
}

func (m *Monitor) report(ctx context.Context, notifier notify.Notifier, status Status, now time.Time) {
	started := m.clock()
	message := m.undelivered
	if message == nil {
		built := unsynchronizedMessage(m.server, status, m.since, now, m.reports+1)
		message = &built
	}
	if err := notifier.Send(ctx, *message); err != nil {
		m.undelivered = message
		m.logger.Error("the unsynchronized clock alert cannot be delivered, it is retried at the next check", "error", err)
		return
	}

	delivered := m.advance(now, started)
	m.undelivered = nil
	m.reports++
	m.logger.Warn("unsynchronized clock reported", "unsynchronized_for", delivered.Sub(m.since), "reports", m.reports)
	m.scheduleNextAlert(delivered)
}

func (m *Monitor) scheduleNextAlert(now time.Time) {
	if m.wait <= 0 {
		m.nextAlert = time.Time{}
		return
	}
	wait := min(m.wait, maxCooldown)
	m.nextAlert = now.Add(wait)
	if wait >= maxCooldown/2 {
		m.wait = maxCooldown
		return
	}
	m.wait = 2 * wait
}

func unsynchronizedMessage(server string, status Status, since, now time.Time, reports int) notify.Message {
	client := "enabled, not synchronized"
	if !status.NTPEnabled {
		client = "not enabled on this host"
	}

	var body strings.Builder
	fmt.Fprintf(&body, "Time: %s\nUnsynchronized Since: %s (%s)\nNTP Client: %s\nReports: %d",
		now.Format(time.DateTime), since.Format(time.DateTime), now.Sub(since).Round(time.Second), client, reports)
	return notify.Message{
		Category: notify.CategoryNTP,
		ID:       rand.Text(),
		Title:    "🕐 Clock Unsynchronized: " + server,
		Body:     body.String(),
	}
}
