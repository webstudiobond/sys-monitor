package ntp

import (
	"context"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/notify"
)

var episodeStart = time.Date(2026, time.December, 20, 10, 0, 0, 0, time.UTC)

func TestNewMonitorKeepsTheSettingsAndStartsAtRest(t *testing.T) {
	t.Parallel()

	monitor := NewMonitor(Settings{ServerName: "gw.example.net", CheckInterval: 5 * time.Minute, Grace: 10 * time.Minute, Cooldown: time.Hour})

	if monitor.Interval() != 5*time.Minute || monitor.server != "gw.example.net" || monitor.grace != 10*time.Minute || monitor.cooldown != time.Hour {
		t.Fatalf("expected the settings to be kept, got %+v", monitor)
	}
	if monitor.query == nil || monitor.logger == nil || monitor.clock == nil {
		t.Fatal("expected the system bus query, clock, and default logger to be wired")
	}
	if !monitor.since.IsZero() || !monitor.nextAlert.IsZero() || monitor.wait != 0 || monitor.reports != 0 || monitor.undelivered != nil || monitor.unknown {
		t.Fatalf("expected the monitor to start without an episode, got %+v", monitor)
	}
}

func TestCheckStaysQuietWhileTheClockIsSynchronized(t *testing.T) {
	t.Parallel()

	query := &fakeQuery{status: Status{Synchronized: true}}
	monitor, notifier, logs := newMonitor(t, query.read, 0, 0)

	for range 3 {
		monitor.Check(t.Context(), notifier, episodeStart)
	}

	assertReports(t, notifier, 0)
	if logs.Len() != 0 {
		t.Fatalf("expected a synchronized clock to leave no trace, got\n%s", logs.String())
	}
}

func TestCheckAlertsAfterTheGracePeriodAndTheDoublingCooldown(t *testing.T) {
	t.Parallel()

	monitor, notifier, _ := newMonitor(t, (&fakeQuery{status: Status{NTPEnabled: true}}).read, 10*time.Minute, time.Hour)

	steps := []struct {
		at   time.Duration
		want int
	}{
		{at: 0},
		{at: 10*time.Minute - time.Second},
		{at: 10 * time.Minute, want: 1},
		{at: 70*time.Minute - time.Second, want: 1},
		{at: 70 * time.Minute, want: 2},
		{at: 190 * time.Minute, want: 3},
		{at: 430 * time.Minute, want: 4},
		{at: 910 * time.Minute, want: 5},
		{at: 1870*time.Minute - time.Second, want: 5},
		{at: 1870 * time.Minute, want: 6},
		{at: 3310*time.Minute - time.Second, want: 6},
		{at: 3310 * time.Minute, want: 7},
	}
	for _, step := range steps {
		monitor.Check(t.Context(), notifier, episodeStart.Add(step.at))
		assertReports(t, notifier, step.want)
	}

	for index, message := range notifier.msgs {
		want := "Reports: " + strconv.Itoa(index+1)
		if message.Category != notify.CategoryNTP || !hasLine(message.Body, want) {
			t.Fatalf("expected report %d of the category %q in\n%s", index+1, notify.CategoryNTP, message.Body)
		}
	}
}

func hasLine(body, want string) bool {
	return slices.Contains(strings.Split(body, "\n"), want)
}

func TestCheckReportsOncePerEpisodeWithoutCooldown(t *testing.T) {
	t.Parallel()

	monitor, notifier, _ := newMonitor(t, (&fakeQuery{status: Status{}}).read, 10*time.Minute, 0)

	for _, step := range []struct {
		at   time.Duration
		want int
	}{
		{at: 0},
		{at: 10*time.Minute - time.Second},
		{at: 10 * time.Minute, want: 1},
		{at: time.Hour, want: 1},
		{at: 24 * time.Hour, want: 1},
	} {
		monitor.Check(t.Context(), notifier, episodeStart.Add(step.at))
		assertReports(t, notifier, step.want)
	}
}

func TestCheckAlertsAtOnceWithoutGrace(t *testing.T) {
	t.Parallel()

	monitor, notifier, _ := newMonitor(t, (&fakeQuery{status: Status{NTPEnabled: true}}).read, 0, time.Hour)
	monitor.Check(t.Context(), notifier, episodeStart)

	assertReports(t, notifier, 1)
	if body := notifier.msgs[0].Body; !hasLine(body, "Unsynchronized Since: 2026-12-20 10:00:00 (0s)") {
		t.Fatalf("expected the episode to be reported from its first second, got\n%s", body)
	}
	if !monitor.nextAlert.Equal(episodeStart.Add(time.Hour)) {
		t.Fatalf("expected the next alert after the cooldown, got %v", monitor.nextAlert)
	}
}

func TestCheckStartsAFreshEpisodeAfterResynchronization(t *testing.T) {
	t.Parallel()

	query := &fakeQuery{status: Status{NTPEnabled: true}}
	monitor, notifier, logs := newMonitor(t, query.read, 10*time.Minute, 0)

	monitor.Check(t.Context(), notifier, episodeStart)
	monitor.Check(t.Context(), notifier, episodeStart.Add(10*time.Minute))
	assertReports(t, notifier, 1)

	query.status = Status{Synchronized: true}
	monitor.Check(t.Context(), notifier, episodeStart.Add(15*time.Minute))
	assertLogCount(t, logs, "system clock is synchronized again", 1)

	query.status = Status{NTPEnabled: true}
	monitor.Check(t.Context(), notifier, episodeStart.Add(20*time.Minute))
	monitor.Check(t.Context(), notifier, episodeStart.Add(25*time.Minute))
	assertReports(t, notifier, 1)

	monitor.Check(t.Context(), notifier, episodeStart.Add(30*time.Minute))
	assertReports(t, notifier, 2)
	want := "Unsynchronized Since: 2026-12-20 10:20:00 (10m0s)"
	if body := notifier.msgs[1].Body; !hasLine(body, want) || !hasLine(body, "Reports: 1") {
		t.Fatalf("expected the second episode to start from scratch with %q, got\n%s", want, body)
	}
}

func TestCheckTreatsAFailingQueryAsUnknown(t *testing.T) {
	t.Parallel()

	query := &fakeQuery{status: Status{NTPEnabled: true}}
	monitor, notifier, logs := newMonitor(t, query.read, 10*time.Minute, 0)

	monitor.Check(t.Context(), notifier, episodeStart)
	query.err = errors.New("the fake bus is down")
	for _, at := range []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute} {
		monitor.Check(t.Context(), notifier, episodeStart.Add(at))
	}
	assertReports(t, notifier, 0)
	assertLogCount(t, logs, "clock synchronization cannot be queried", 1)

	query.err = nil
	monitor.Check(t.Context(), notifier, episodeStart.Add(30*time.Minute))
	assertReports(t, notifier, 1)
	assertLogCount(t, logs, "clock synchronization can be queried again", 1)
	if body := notifier.msgs[0].Body; !hasLine(body, "Unsynchronized Since: 2026-12-20 10:00:00 (30m0s)") {
		t.Fatalf("expected the frozen episode to be reported once it can be queried, got\n%s", body)
	}

	query.err = errors.New("the fake bus is down again")
	monitor.Check(t.Context(), notifier, episodeStart.Add(35*time.Minute))
	monitor.Check(t.Context(), notifier, episodeStart.Add(40*time.Minute))
	assertLogCount(t, logs, "clock synchronization cannot be queried", 2)
	assertReports(t, notifier, 1)
}

func TestCheckRetriesAnUndeliveredAlertWithTheSameIdentity(t *testing.T) {
	t.Parallel()

	query := &fakeQuery{status: Status{NTPEnabled: true}}
	monitor, notifier, logs := newMonitor(t, query.read, 0, time.Hour)
	notifier.err = errNoRoute

	monitor.Check(t.Context(), notifier, episodeStart)
	assertReports(t, notifier, 0)
	if notifier.calls != 1 || monitor.reports != 0 || monitor.undelivered == nil {
		t.Fatalf("expected the failed alert to wait for the retry, got %+v", monitor)
	}
	assertLogCount(t, logs, "cannot be delivered", 1)
	first := *monitor.undelivered

	query.status = Status{}
	notifier.err = nil
	monitor.Check(t.Context(), notifier, episodeStart.Add(5*time.Minute))

	assertReports(t, notifier, 1)
	if notifier.msgs[0].ID != first.ID || notifier.msgs[0].Body != first.Body {
		t.Fatalf("expected the retry to carry the identity and the text of the first attempt\nfirst: %s\nretry: %s", first.Body, notifier.msgs[0].Body)
	}
	want := "Time: 2026-12-20 10:00:00\nUnsynchronized Since: 2026-12-20 10:00:00 (0s)\nNTP Client: enabled, not synchronized\nReports: 1"
	if got := notifier.msgs[0].Body; got != want {
		t.Fatalf("expected\n%s\ngot\n%s", want, got)
	}
	if monitor.undelivered != nil || monitor.reports != 1 || !monitor.nextAlert.Equal(episodeStart.Add(65*time.Minute)) {
		t.Fatalf("expected the delivered alert to schedule the next one, got %+v", monitor)
	}
}

func TestCheckRetriesAnUndeliveredAlertBeforeTheCooldown(t *testing.T) {
	t.Parallel()

	query := &fakeQuery{status: Status{NTPEnabled: true}}
	monitor, notifier, _ := newMonitor(t, query.read, 0, time.Hour)
	monitor.Check(t.Context(), notifier, episodeStart)
	assertReports(t, notifier, 1)

	notifier.err = errNoRoute
	monitor.Check(t.Context(), notifier, episodeStart.Add(time.Hour))
	monitor.Check(t.Context(), notifier, episodeStart.Add(2*time.Hour))
	assertReports(t, notifier, 1)

	notifier.err = nil
	monitor.Check(t.Context(), notifier, episodeStart.Add(2*time.Hour+5*time.Minute))
	assertReports(t, notifier, 2)
	if notifier.calls != 4 || !hasLine(notifier.msgs[1].Body, "Reports: 2") {
		t.Fatalf("expected the second alert to be retried at every check until delivered, got %d calls and\n%s", notifier.calls, notifier.msgs[1].Body)
	}
}

func TestCheckDropsAnUndeliveredAlertOnceSynchronized(t *testing.T) {
	t.Parallel()

	query := &fakeQuery{status: Status{}}
	monitor, notifier, logs := newMonitor(t, query.read, 0, 0)
	notifier.err = errNoRoute
	monitor.Check(t.Context(), notifier, episodeStart)

	query.status = Status{Synchronized: true}
	monitor.Check(t.Context(), notifier, episodeStart.Add(5*time.Minute))
	if monitor.undelivered != nil {
		t.Fatal("expected the alert of the ended episode to be dropped")
	}
	assertLogCount(t, logs, "undelivered=true", 1)

	query.status = Status{}
	notifier.err = nil
	monitor.Check(t.Context(), notifier, episodeStart.Add(10*time.Minute))
	assertReports(t, notifier, 1)
	if !hasLine(notifier.msgs[0].Body, "Reports: 1") {
		t.Fatalf("expected the new episode to count its own reports, got\n%s", notifier.msgs[0].Body)
	}
}

func TestUnsynchronizedMessageDescribesTheEpisode(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		wantClient string
		status     Status
	}{
		{name: "with an NTP client", status: Status{NTPEnabled: true}, wantClient: "enabled, not synchronized"},
		{name: "without an NTP client", wantClient: "not enabled on this host"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			since := time.Date(2026, time.December, 20, 10, 0, 0, 0, time.UTC)
			first := unsynchronizedMessage("core.example.net", tc.status, since, since.Add(10*time.Minute+400*time.Millisecond), 2)
			second := unsynchronizedMessage("core.example.net", tc.status, since, since.Add(10*time.Minute), 2)

			want := "Time: 2026-12-20 10:10:00\nUnsynchronized Since: 2026-12-20 10:00:00 (10m0s)\nNTP Client: " + tc.wantClient + "\nReports: 2"
			if first.Body != want || first.Title != "🕐 Clock Unsynchronized: core.example.net" || first.Category != notify.CategoryNTP {
				t.Fatalf("expected\n%s\ngot\n%s with title %q and category %q", want, first.Body, first.Title, first.Category)
			}
			if first.ID == "" || first.ID == second.ID {
				t.Fatalf("expected every alert to carry its own identity, got %q and %q", first.ID, second.ID)
			}
		})
	}
}

func TestCheckSchedulesCooldownFromDeliveryCompletion(t *testing.T) {
	t.Parallel()

	current := episodeStart
	query := func(context.Context) (Status, error) {
		current = current.Add(15 * time.Second)
		return Status{NTPEnabled: true}, nil
	}
	monitor, notifier, _ := newMonitor(t, query, 0, time.Minute)
	monitor.clock = func() time.Time { return current }
	notifier.onSend = func() {
		current = current.Add(90 * time.Second)
	}

	monitor.Check(t.Context(), notifier, episodeStart)
	assertReports(t, notifier, 1)
	wantNext := episodeStart.Add(2*time.Minute + 45*time.Second)
	if !monitor.nextAlert.Equal(wantNext) {
		t.Fatalf("expected next alert at %s, got %s", wantNext, monitor.nextAlert)
	}

	monitor.query = (&fakeQuery{status: Status{NTPEnabled: true}}).read
	notifier.onSend = nil
	monitor.Check(t.Context(), notifier, episodeStart.Add(time.Minute+45*time.Second))
	assertReports(t, notifier, 1)

	monitor.Check(t.Context(), notifier, wantNext)
	assertReports(t, notifier, 2)
}

func TestScheduleNextAlertClampsHugeCooldownWithoutOverflow(t *testing.T) {
	t.Parallel()

	monitor, notifier, _ := newMonitor(t, (&fakeQuery{status: Status{NTPEnabled: true}}).read, 0, time.Duration(math.MaxInt64))
	monitor.Check(t.Context(), notifier, episodeStart)

	assertReports(t, notifier, 1)
	if !monitor.nextAlert.Equal(episodeStart.Add(maxCooldown)) || monitor.wait != maxCooldown {
		t.Fatalf("expected huge cooldown clamped to %s, got next=%s wait=%s", maxCooldown, monitor.nextAlert, monitor.wait)
	}
}
