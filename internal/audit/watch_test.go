package audit

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/config"
	"github.com/webstudiobond/sys-monitor/internal/journal"
	"github.com/webstudiobond/sys-monitor/internal/state"
)

func unitMonitor(t *testing.T, sender *fakeSender, now time.Time) *Monitor {
	t.Helper()

	monitor := NewMonitor(nil, sender, Settings{ServerName: serverName, StatePath: filepath.Join(t.TempDir(), "state.json")})
	monitor.clock = func() time.Time { return now }
	return monitor
}

func TestRetryWaitIsBounded(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	tests := []struct {
		name  string
		retry time.Duration
		want  time.Duration
	}{
		{name: "retry inside the bound", retry: time.Minute, want: time.Minute},
		{name: "retry behind a clock that stepped backwards", retry: 48 * time.Hour, want: maxSendDelay},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := retryWait(now, now.Add(tc.retry)); got != tc.want {
				t.Fatalf("expected %v, got %v", tc.want, got)
			}
		})
	}
}

func TestMonitorDispatchHonoursTheDeliveryBackoff(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	sender := newFakeSender(1)
	monitor := unitMonitor(t, sender, now)
	monitor.retryBase = time.Hour
	tracker := newPipeline(serverName, "c0", time.Time{}, 0)
	tracker.observe("c1", now)
	takeKeyLogin(tracker, "root", strangerAddress, now, now)

	if retry := monitor.dispatch(t.Context(), tracker); retry == nil {
		t.Fatal("expected the failed delivery to be retried later")
	}
	if !tracker.retryAt.Equal(now.Add(maxSendDelay)) {
		t.Fatalf("expected the retry at the delivery ceiling, got %v", tracker.retryAt)
	}
	if retry := monitor.dispatch(t.Context(), tracker); retry == nil {
		t.Fatal("expected the pending retry to be kept")
	}
	if got := sender.calls.Load(); got != 1 {
		t.Fatalf("expected no second attempt before the backoff passed, got %d attempts", got)
	}

	monitor.clock = func() time.Time { return now.Add(2 * time.Hour) }
	if retry := monitor.dispatch(t.Context(), tracker); retry != nil {
		t.Fatal("expected the retry to deliver once the backoff passed")
	}
	if got := sender.calls.Load(); got != 2 || !tracker.retryAt.IsZero() || len(sentMessages(sender)) != 1 {
		t.Fatalf("expected one delivered retry, got %d attempts and %+v", got, tracker)
	}
}

func TestMonitorDispatchDelaysARetryScheduledFarAhead(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	sender := newFakeSender(0)
	monitor := unitMonitor(t, sender, now)
	tracker := newPipeline(serverName, "c0", time.Time{}, 0)
	tracker.retryAt = now.Add(48 * time.Hour)
	tracker.observe("c1", now)
	takeKeyLogin(tracker, "root", strangerAddress, now, now)

	retry := monitor.dispatch(t.Context(), tracker)
	select {
	case <-retry:
		t.Fatal("expected the retry to stay pending")
	default:
	}
	if got := sender.calls.Load(); got != 0 {
		t.Fatalf("expected no attempt before the retry time, got %d", got)
	}
}

func TestMonitorDispatchPersistsOnlyAConfirmedChange(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	monitor := unitMonitor(t, newFakeSender(0), now)
	tracker := newPipeline(serverName, "c0", time.Time{}, 0)
	if retry := monitor.dispatch(t.Context(), tracker); retry != nil {
		t.Fatal("expected an idle pipeline to need no retry")
	}
	if _, err := os.Stat(monitor.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected nothing to be saved while the position did not change, got %v", err)
	}

	tracker.observe("c1", now)
	takeKeyLogin(tracker, "root", strangerAddress, now, now)
	if retry := monitor.dispatch(t.Context(), tracker); retry != nil {
		t.Fatal("expected the delivery to succeed")
	}
	saved, err := state.Load(monitor.path)
	if err != nil || saved.Cursor != "c1" || saved.AuditResumeAt != nil || !saved.SavedAt.Equal(now) {
		t.Fatalf("expected the confirmed position to be saved, got %+v, %v", saved, err)
	}
}

func TestMonitorPersistSavesTheResumeTimeAndTheHeartbeat(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	since := now.Add(-time.Hour)
	monitor := unitMonitor(t, newFakeSender(0), now)
	tracker := newPipeline(serverName, "", since, 0)
	tracker.observe("c1", now)

	monitor.confirm(tracker, now)

	saved, err := state.Load(monitor.path)
	if err != nil || saved.Cursor != "" || saved.AuditResumeAt == nil || !saved.AuditResumeAt.Equal(since) || !saved.SavedAt.Equal(now) {
		t.Fatalf("expected the heartbeat to keep the resume time, got %+v, %v", saved, err)
	}
	if tracker.persisted != tracker.acked {
		t.Fatalf("expected the saved position to be recorded as persisted, got %q and %q", tracker.persisted, tracker.acked)
	}
}

func TestMonitorPersistReportsAFailure(t *testing.T) {
	t.Parallel()

	var logs syncedBuffer
	now := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	monitor := unitMonitor(t, newFakeSender(0), now)
	monitor.path = filepath.Join(t.TempDir(), "absent", "state.json")
	monitor.logger = capturingLogger(&logs)
	tracker := newPipeline(serverName, "", time.Time{}, 0)
	tracker.observe("c1", now)

	monitor.confirm(tracker, now)

	assertLogged(t, &logs, "audit state cannot be saved")
	if tracker.persisted != "" {
		t.Fatalf("expected a failed save to leave the persisted position alone, got %q", tracker.persisted)
	}
}

func TestMonitorPersistWithoutAStatePathSavesNothing(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	monitor := unitMonitor(t, newFakeSender(0), now)
	monitor.path = ""
	tracker := newPipeline(serverName, "", time.Time{}, 0)
	tracker.observe("c1", now)
	tracker.skip()

	if !monitor.persist(tracker, now) {
		t.Fatal("expected a monitor without a state path to report the position as saved")
	}
}

func TestMonitorHandleSortsEntries(t *testing.T) {
	t.Parallel()

	started := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	tests := []struct {
		name    string
		message string
		acked   string
		queued  int
		missed  bool
	}{
		{name: "login outside the whitelist", message: keyLogin("root", strangerAddress, "laptop"), queued: 1, acked: "c0"},
		{name: "entry that is no login", message: "Failed password for root from 203.0.113.9 port 1 ssh2", acked: "c1"},
		{
			name:    "whitelisted login",
			message: "Accepted publickey for deploy from 192.0.2.10 port 40000 ssh2: ED25519 " + fakeFingerprint("laptop"),
			acked:   "c1",
		},
		{name: "missed login waits for the replay to end", message: passwordLogin("root", strangerAddress), missed: true, queued: 1, acked: "c0"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			monitor := unitMonitor(t, newFakeSender(0), started)
			monitor.whitelist = []config.WhitelistRule{whitelistRule("deploy", []string{officeAddress}, nil)}
			tracker := newPipeline(serverName, "c0", time.Time{}, 0)
			missed := &journal.Backlog{}
			if tc.missed {
				missed = journal.NewBacklog(time.Minute, true, time.Hour)
			}
			monitor.handle(tracker, missed, journal.Entry{Cursor: "c1", At: started.Add(-time.Minute), Message: tc.message}, started, nil)

			if tracker.seen != "c1" || len(tracker.queue) != tc.queued || tracker.acked != tc.acked {
				t.Fatalf("expected %d queued reports and the confirmed position %q, got %+v", tc.queued, tc.acked, tracker)
			}
			if tc.missed && (!missed.Collecting() || len(tracker.queue) != 1 || tracker.queue[0].backlog == nil) {
				t.Fatalf("expected the missed login to wait in the backlog, got %+v, collecting %v", tracker.queue, missed.Collecting())
			}
		})
	}
}

func TestMonitorSettleReportsTheDowntimeOfTheReplay(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	monitor := unitMonitor(t, newFakeSender(0), now)
	tracker := newPipeline(serverName, "c0", time.Time{}, 0)
	missed := journal.NewBacklog(3*time.Hour, true, time.Hour)
	tracker.observe("c1", now)
	deferKeyLogin(tracker, "root", strangerAddress, now)

	monitor.settle(tracker, missed)

	if missed.Collecting() || len(tracker.queue) != 1 || tracker.queue[0].message == nil || tracker.queue[0].backlog != nil {
		t.Fatalf("expected the replayed login to become a summary once the replay ended, got %+v", tracker.queue)
	}
	if got := tracker.queue[0].message.Body; !containsAll(got, "Downtime: 3h0m0s", "Alert Time: 2026-03-04 05:06:07") {
		t.Fatalf("expected the summary to quote the downtime and the monitor time, got %q", got)
	}
}

func TestMonitorHandleEndsAReplayPastItsLimit(t *testing.T) {
	t.Parallel()

	started := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	monitor := unitMonitor(t, newFakeSender(0), started)
	tracker := newPipeline(serverName, "c0", time.Time{}, 0)
	missed := journal.NewBacklog(time.Minute, true, 10*time.Millisecond)
	missed.Extend(time.Hour)
	time.Sleep(20 * time.Millisecond)

	monitor.handle(tracker, missed, journal.Entry{Cursor: "c1", At: started.Add(-time.Minute), Message: keyLogin("root", strangerAddress, "laptop")}, started, nil)

	if missed.Collecting() || len(tracker.queue) != 1 || tracker.queue[0].message == nil || tracker.queue[0].backlog != nil {
		t.Fatalf("expected the login after the limit to be reported as live, got %+v, collecting %v", tracker.queue, missed.Collecting())
	}
}

func TestMonitorSelfAlertReportsTheStreamFailure(t *testing.T) {
	t.Parallel()

	var logs syncedBuffer
	now := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	sender := newFakeSender(0)
	monitor := unitMonitor(t, sender, now)
	monitor.server = "watched.example.net"

	monitor.selfAlert(t.Context(), 5, errors.New("journal is sealed"))

	if got := <-sender.sent; got.Title != "⚠ SSH Monitor: watched.example.net" || !containsAll(got.Body, "failed 5 times in a row", "Last error: journal is sealed", "Alert Time: 2026-03-04 05:06:07") {
		t.Fatalf("unexpected stream alert %q:\n%s", got.Title, got.Body)
	}

	failing := unitMonitor(t, newFakeSender(1), now)
	failing.logger = capturingLogger(&logs)
	failing.selfAlert(t.Context(), 5, nil)
	assertLogged(t, &logs, "journal stream alert cannot be delivered")
}
