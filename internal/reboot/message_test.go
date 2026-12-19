package reboot

import (
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/notify"
)

func TestRebootMessage(t *testing.T) {
	t.Parallel()

	bootedAt := time.Date(2026, time.December, 19, 11, 58, 37, 0, time.UTC)
	stoppedAt := bootedAt.Add(-7 * time.Minute)
	later := bootedAt.Add(3*24*time.Hour + 7*time.Hour + 25*time.Minute)
	tests := []struct {
		name  string
		event change
		now   time.Time
		want  string
	}{
		{
			name: "clean stop",
			event: change{
				bootedAt: bootedAt, started: startedAt, heartbeat: stoppedAt, stoppedAt: &stoppedAt, id: runningBoot,
			},
			want: "Time: 2026-12-19 12:00:00\nBoot ID: aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee\n" +
				"Boot Time: 2026-12-19 11:58:37\nUptime: 1m23s\nDowntime: 8m23s\nLast Heartbeat: 2026-12-19 11:51:37\n" +
				"Shutdown: daemon stopped cleanly at 2026-12-19 11:51:37",
		},
		{
			name: "abrupt end",
			event: change{
				bootedAt: bootedAt, started: startedAt, heartbeat: stoppedAt, id: runningBoot,
			},
			want: "Time: 2026-12-19 12:00:00\nBoot ID: aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee\n" +
				"Boot Time: 2026-12-19 11:58:37\nUptime: 1m23s\nDowntime: 8m23s\nLast Heartbeat: 2026-12-19 11:51:37\n" +
				"Shutdown: no clean daemon stop was recorded",
		},
		{
			name: "unknown boot time",
			event: change{
				started: startedAt, heartbeat: stoppedAt, stoppedAt: &stoppedAt, id: runningBoot,
			},
			want: "Time: 2026-12-19 12:00:00\nBoot ID: aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee\n" +
				"Downtime: 8m23s\nLast Heartbeat: 2026-12-19 11:51:37\nShutdown: daemon stopped cleanly at 2026-12-19 11:51:37",
		},
		{
			name: "no heartbeat",
			event: change{
				bootedAt: bootedAt, started: startedAt, stoppedAt: &stoppedAt, id: runningBoot,
			},
			want: "Time: 2026-12-19 12:00:00\nBoot ID: aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee\n" +
				"Boot Time: 2026-12-19 11:58:37\nUptime: 1m23s\nShutdown: daemon stopped cleanly at 2026-12-19 11:51:37",
		},
		{
			name: "late report",
			event: change{
				bootedAt: bootedAt, started: startedAt, heartbeat: stoppedAt, id: runningBoot,
			},
			now: later,
			want: "Time: 2026-12-22 19:23:37\nBoot ID: aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee\n" +
				"Boot Time: 2026-12-19 11:58:37\nUptime: 3d7h\nDowntime: 8m23s\nLast Heartbeat: 2026-12-19 11:51:37\n" +
				"Shutdown: no clean daemon stop was recorded",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			now := tc.now
			if now.IsZero() {
				now = startedAt
			}
			message := rebootMessage(serverName, &tc.event, now)
			if message.Category != notify.CategoryReboot || message.ID != runningBoot || message.Body != tc.want {
				t.Fatalf("unexpected message %+v, want body:\n%s", message, tc.want)
			}
		})
	}
}

func TestRebootMessageTitlesTheEndOfThePreviousBoot(t *testing.T) {
	t.Parallel()

	bootedAt := time.Date(2026, time.December, 19, 11, 58, 37, 0, time.UTC)
	stoppedAt := bootedAt.Add(-7 * time.Minute)
	clean := change{bootedAt: bootedAt, started: startedAt, stoppedAt: &stoppedAt, id: runningBoot}
	if title := rebootMessage(serverName, &clean, startedAt).Title; title != "🔄 Reboot: srv" {
		t.Fatalf("expected a reboot after a clean stop to be titled plainly, got %q", title)
	}

	abrupt := change{bootedAt: bootedAt, started: startedAt, id: runningBoot}
	if title := rebootMessage(serverName, &abrupt, startedAt).Title; title != "🚨 Unexpected Reboot: srv" {
		t.Fatalf("expected a reboot without a clean stop to be titled unexpected, got %q", title)
	}
}

func TestFormatDuration(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		want    string
		elapsed time.Duration
	}{
		{name: "zero", want: "0s"},
		{name: "below a second", elapsed: 999 * time.Millisecond, want: "0s"},
		{name: "seconds", elapsed: 48*time.Second + 900*time.Millisecond, want: "48s"},
		{name: "minute and seconds", elapsed: 83 * time.Second, want: "1m23s"},
		{name: "whole minutes", elapsed: 2 * time.Minute, want: "2m0s"},
		{name: "hours and minutes", elapsed: 2*time.Hour + 5*time.Minute, want: "2h5m"},
		{name: "whole hours", elapsed: 2 * time.Hour, want: "2h0m"},
		{name: "days and hours", elapsed: 3*24*time.Hour + 7*time.Hour + 59*time.Minute, want: "3d7h"},
		{name: "whole days", elapsed: 400 * 24 * time.Hour, want: "400d0h"},
		{name: "negative clock jump", elapsed: -time.Hour, want: "0s"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := formatDuration(tc.elapsed); got != tc.want {
				t.Fatalf("formatDuration(%s) = %q, want %q", tc.elapsed, got, tc.want)
			}
		})
	}
}
