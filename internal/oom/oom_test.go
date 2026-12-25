package oom

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/notify"
)

func TestNewSinkStartsIdle(t *testing.T) {
	t.Parallel()

	sink := NewSink(&fakeSender{}, Settings{ServerName: "edge", Window: 15 * time.Minute})
	if sink.server != "edge" || sink.base != 15*time.Minute || sink.nextSize != 15*time.Minute || sink.retryBase != sendRetryBase {
		t.Fatalf("unexpected sink settings: %+v", sink)
	}
	if sink.Pending() {
		t.Fatal("expected an idle sink to hold nothing back")
	}
}

func TestObserveReportsTheFirstKillAtOnce(t *testing.T) {
	t.Parallel()

	r := newRig(15*time.Minute, 0)
	r.observe(t, memcgEvent(alertBase)...)

	messages := r.sender.messages()
	if len(messages) != 1 || messages[0].Category != "oom" || !strings.Contains(messages[0].Body, "Victim: worker (pid 501") {
		t.Fatalf("expected one detailed alert, got %+v", messages)
	}
	if r.sink.Pending() || r.sink.window == nil || !r.sink.window.deadline.Equal(alertBase.Add(15*time.Minute)) {
		t.Fatalf("expected a reported kill to release the cursor and open a window: %+v", r.sink.window)
	}
}

func TestObserveIgnoresRecordsWithoutAKill(t *testing.T) {
	t.Parallel()

	r := newRig(15*time.Minute, 0)
	r.observe(t,
		recordAt("k1", alertBase, "cache-node"+invokerSuffix),
		recordAt("k2", alertBase, "Memory cgroup stats for "+scopeA+":"),
		recordAt("k3", alertBase, summaryText(memcg, scopeA, scopeA, "worker", 501, 1000)),
	)

	if got := r.sender.messages(); len(got) != 0 || r.sender.calls != 0 || r.sink.missed != nil || r.sink.window != nil || !r.sink.outbox.empty() {
		t.Fatalf("expected silence until a kill line arrives, got %+v", got)
	}
}

func TestObserveCondensesKillsWithinTheWindow(t *testing.T) {
	t.Parallel()

	r := newRig(15*time.Minute, 0)
	r.observe(t, killRecord("k1", alertBase, "worker", 501))
	r.now = alertBase.Add(time.Minute)
	r.observe(t,
		killRecord("k2", r.now, "worker", 502),
		killRecord("k3", r.now.Add(time.Minute), "cache-node", 503),
	)
	if got := r.sender.messages(); len(got) != 1 || !r.sink.Pending() {
		t.Fatalf("expected the following kills to wait for the window, got %+v", got)
	}

	r.sink.Tick(t.Context(), alertBase.Add(15*time.Minute))

	messages := r.sender.messages()
	if len(messages) != 2 || !strings.Contains(messages[1].Body, "Period: 2026-12-19 12:01:00 - 2026-12-19 12:02:00\nOOM kills: 2\n") {
		t.Fatalf("expected one summary when the window closes, got %+v", messages)
	}
	if r.sink.Pending() || r.sink.window != nil || r.sink.nextSize != 30*time.Minute {
		t.Fatalf("expected a closed window and a doubled next window: %+v, next %s", r.sink.window, r.sink.nextSize)
	}
}

func TestKillAfterAnEmptyWindowDeadlineStartsAFreshWindow(t *testing.T) {
	t.Parallel()

	r := newRig(15*time.Minute, 0)
	r.observe(t, killRecord("k1", alertBase, "worker", 501))
	r.now = alertBase.Add(16 * time.Minute)
	r.observe(t, killRecord("k2", r.now, "browser", 502))

	messages := r.sender.messages()
	if len(messages) != 2 || !strings.Contains(messages[1].Body, "Victim: browser (pid 502") {
		t.Fatalf("expected a kill after the deadline to be reported at once, got %+v", messages)
	}
	if r.sink.nextSize != 15*time.Minute || r.sink.window == nil || !r.sink.window.deadline.Equal(alertBase.Add(31*time.Minute)) {
		t.Fatalf("expected the expired quiet window not to double the next one: %+v, next %s", r.sink.window, r.sink.nextSize)
	}
}

func TestKillAfterABusyWindowDeadlineClosesTheOldWindowFirst(t *testing.T) {
	t.Parallel()

	r := newRig(15*time.Minute, 0)
	r.observe(t, killRecord("k1", alertBase, "worker", 501))
	r.now = alertBase.Add(time.Minute)
	r.observe(t, killRecord("k2", r.now, "worker", 502))
	r.now = alertBase.Add(16 * time.Minute)
	r.observe(t, killRecord("k3", r.now, "browser", 503))

	messages := r.sender.messages()
	if len(messages) != 3 || !strings.Contains(messages[1].Body, "OOM kills: 1\n") || !strings.Contains(messages[2].Body, "Victim: browser (pid 503") {
		t.Fatalf("expected the expired window to be summarized before the new kill, got %+v", messages)
	}
	if r.sink.nextSize != 30*time.Minute || r.sink.window == nil || !r.sink.window.deadline.Equal(alertBase.Add(46*time.Minute)) {
		t.Fatalf("expected the busy expired window to double the next one: %+v, next %s", r.sink.window, r.sink.nextSize)
	}
}

func TestWindowDoublesPerBusyWindowUpToAnHour(t *testing.T) {
	t.Parallel()

	r := newRig(15*time.Minute, 0)
	r.sink.nextSize = 45 * time.Minute
	r.observe(t, killRecord("k1", alertBase, "worker", 501))
	if !r.sink.window.deadline.Equal(alertBase.Add(45 * time.Minute)) {
		t.Fatalf("expected the window to use the doubled size, got deadline %s", r.sink.window.deadline)
	}

	r.now = alertBase.Add(time.Minute)
	r.observe(t, killRecord("k2", r.now, "worker", 502))
	r.sink.Tick(t.Context(), alertBase.Add(46*time.Minute))
	if r.sink.nextSize != time.Hour {
		t.Fatalf("expected the window to cap at an hour, got %s", r.sink.nextSize)
	}

	r.now = alertBase.Add(47 * time.Minute)
	r.observe(t, killRecord("k3", r.now, "worker", 503))
	r.now = alertBase.Add(48 * time.Minute)
	r.observe(t, killRecord("k4", r.now, "worker", 504))
	r.sink.Tick(t.Context(), alertBase.Add(48*time.Minute).Add(time.Hour))
	if r.sink.nextSize != time.Hour {
		t.Fatalf("expected the window to stay at an hour, got %s", r.sink.nextSize)
	}
}

func TestEmptyWindowResetsItsSize(t *testing.T) {
	t.Parallel()

	r := newRig(15*time.Minute, 0)
	r.sink.nextSize = time.Hour
	r.observe(t, killRecord("k1", alertBase, "worker", 501))
	r.sink.Tick(t.Context(), alertBase.Add(time.Hour))

	if got := r.sender.messages(); len(got) != 1 || r.sink.window != nil || r.sink.nextSize != 15*time.Minute || r.sink.Pending() {
		t.Fatalf("expected a quiet window to close silently and reset, got %+v, next %s", got, r.sink.nextSize)
	}
}

func TestTickBeforeTheDeadlineKeepsTheWindowOpen(t *testing.T) {
	t.Parallel()

	r := newRig(15*time.Minute, 0)
	r.observe(t, killRecord("k1", alertBase, "worker", 501))
	r.observe(t, killRecord("k2", alertBase.Add(time.Minute), "worker", 502))
	r.sink.Tick(t.Context(), alertBase.Add(14*time.Minute))

	if !r.sink.Pending() || r.sink.window == nil || len(r.sender.messages()) != 1 {
		t.Fatalf("expected the window to stay open before its deadline: %+v", r.sink.window)
	}
}

func TestZeroWindowReportsEveryKill(t *testing.T) {
	t.Parallel()

	r := newRig(0, 0)
	names := []string{"browser", "cache", "site"}
	for index, name := range names {
		r.observe(t, killRecord("k", alertBase.Add(time.Duration(index)*time.Second), name, 501+index))
	}
	r.sink.Tick(t.Context(), alertBase.Add(time.Hour))

	messages := r.sender.messages()
	if len(messages) != len(names) || r.sink.window != nil || r.sink.Pending() {
		t.Fatalf("expected every kill on its own, got %+v", messages)
	}
	for index, name := range names {
		if !strings.Contains(messages[index].Body, "Victim: "+name+" ") {
			t.Fatalf("expected kill %d to report %q, got %q", index, name, messages[index].Body)
		}
	}
}

func TestMissedKillsAreReportedOnSettle(t *testing.T) {
	t.Parallel()

	r := newRig(15*time.Minute, 0)
	replayMissedKills(t, r.sink)
	if got := r.sender.messages(); len(got) != 0 || !r.sink.Pending() {
		t.Fatalf("expected missed kills to wait for the settle, got %+v", got)
	}

	r.sink.Settle(t.Context(), 2*time.Hour, alertBase)

	messages := r.sender.messages()
	if len(messages) != 2 || !strings.Contains(messages[0].Body, "Victim: worker (pid 501") {
		t.Fatalf("expected a detailed alert and a summary, got %+v", messages)
	}
	if !strings.Contains(messages[1].Body, "Downtime: 2h0m0s\n") || !strings.Contains(messages[1].Body, "OOM kills: 1\n") {
		t.Fatalf("unexpected summary body:\n%s", messages[1].Body)
	}
	if r.sink.Pending() || r.sink.missed != nil || r.sink.window != nil {
		t.Fatal("expected the replay to leave no open state")
	}
}

func TestSettleWithoutMissedKillsDoesNothing(t *testing.T) {
	t.Parallel()

	r := newRig(15*time.Minute, 0)
	r.sink.Settle(t.Context(), time.Hour, alertBase)
	if r.sender.calls != 0 || r.sink.Pending() {
		t.Fatal("expected a settle without replayed kills to stay silent")
	}
}

func TestFlushTellsASpentSliceFromAFailure(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		cutAt    int
		sent     int
		attempts int
	}{
		{name: "slice spent after a delivery", cutAt: 2, sent: 1},
		{name: "slice spent on the first delivery", cutAt: 1, attempts: 1},
		{name: "slice already spent"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			calls := 0
			var sent []notify.Message
			sender := &contextSender{onSend: func(turn context.Context, message notify.Message) error {
				calls++
				if calls == tc.cutAt {
					cancel()
					return turn.Err()
				}
				sent = append(sent, message)
				return nil
			}}
			sink := NewSink(sender, Settings{ServerName: "replay.example.net", Window: 15 * time.Minute})
			sink.clock = func() time.Time { return alertBase }
			replayMissedKills(t, sink)
			if tc.cutAt == 0 {
				cancel()
			}

			sink.Settle(ctx, 2*time.Hour, alertBase)

			if len(sent) != tc.sent || calls != tc.cutAt {
				t.Fatalf("expected %d of %d sends to deliver, got %d of %d", tc.sent, tc.cutAt, len(sent), calls)
			}
			wantRetry := time.Time{}
			if tc.attempts > 0 {
				wantRetry = alertBase.Add(sendRetryBase)
			}
			if sink.outbox.attempts != tc.attempts || !sink.outbox.retryAt.Equal(wantRetry) || !sink.Pending() {
				t.Fatalf("expected %d attempts and the rest still owed, got %+v", tc.attempts, sink.outbox)
			}

			sink.Tick(t.Context(), alertBase.Add(sendRetryBase))

			if len(sent) != 2 || sink.Pending() {
				t.Fatalf("expected the next tick to deliver the rest without a penalty, got %+v", sent)
			}
		})
	}
}

func TestSingleMissedKillIsReportedInDetailOnly(t *testing.T) {
	t.Parallel()

	r := newRig(15*time.Minute, 0)
	only := killRecord("k1", alertBase.Add(-time.Hour), "worker", 501)
	only.Missed = true
	r.observe(t, only)
	r.sink.Settle(t.Context(), time.Hour, alertBase)

	messages := r.sender.messages()
	if len(messages) != 1 || !strings.Contains(messages[0].Body, "Victim: worker (pid 501") || r.sink.Pending() {
		t.Fatalf("expected a single detailed alert, got %+v", messages)
	}
}

func TestPendingHoldsTheCursorBetweenSummaryAndKill(t *testing.T) {
	t.Parallel()

	r := newRig(15*time.Minute, 0)
	r.observe(t, recordAt("k1", alertBase, summaryText(memcg, scopeA, scopeA, "worker", 501, 1000)))
	if !r.sink.Pending() {
		t.Fatal("expected the cursor to wait for the kill line")
	}
	r.observe(t, killRecord("k2", alertBase, "worker", 501))
	if r.sink.Pending() {
		t.Fatal("expected the cursor to move once the kill line is reported")
	}
}

func TestPendingIgnoresAClockThatSteppedBackwards(t *testing.T) {
	t.Parallel()

	r := newRig(15*time.Minute, 0)
	r.observe(t, recordAt("k1", alertBase, summaryText(memcg, scopeA, scopeA, "worker", 501, 1000)))
	r.now = alertBase.Add(-time.Hour)
	if r.sink.Pending() {
		t.Fatal("expected a clock that stepped back not to freeze the cursor")
	}
}

func TestStopReportsTheKillsThatWaitForTheWindow(t *testing.T) {
	t.Parallel()

	r := newRig(15*time.Minute, 0)
	r.observe(t, killRecord("k1", alertBase, "worker", 501))
	r.now = alertBase.Add(time.Minute)
	r.observe(t, killRecord("k2", r.now, "cache-node", 502))
	if !r.sink.Pending() {
		t.Fatal("expected the condensed kill to hold the cursor")
	}

	r.sink.Stop(t.Context(), r.now)

	messages := r.sender.messages()
	if len(messages) != 2 || !strings.Contains(messages[1].Body, "OOM kills: 1\n") {
		t.Fatalf("expected a stop to deliver the summary of the condensed kills, got %+v", messages)
	}
	if r.sink.Pending() || r.sink.window != nil {
		t.Fatalf("expected the stopped sink to hold nothing back: %+v", r.sink.window)
	}
}

func TestStopWithoutCondensedKillsSendsNothing(t *testing.T) {
	t.Parallel()

	r := newRig(15*time.Minute, 0)
	r.observe(t, killRecord("k1", alertBase, "worker", 501))

	r.sink.Stop(t.Context(), alertBase)

	if r.sender.calls != 1 || r.sink.window != nil || r.sink.Pending() {
		t.Fatalf("expected a stop without condensed kills to stay silent, got %d attempts and window %+v", r.sender.calls, r.sink.window)
	}
}

func TestStopOnAnIdleSinkSendsNothing(t *testing.T) {
	t.Parallel()

	r := newRig(15*time.Minute, 0)
	r.sink.Stop(t.Context(), alertBase)
	if r.sender.calls != 0 || r.sink.Pending() {
		t.Fatalf("expected a stop on an idle sink to change nothing, got %d attempts", r.sender.calls)
	}
}

func TestStopDoesNotBypassTheRetryBackoff(t *testing.T) {
	t.Parallel()

	r := newRig(15*time.Minute, 0)
	r.sender.fail()
	r.observe(t, killRecord("k1", alertBase, "worker", 501))

	r.now = alertBase.Add(time.Second)
	r.sink.Stop(t.Context(), r.now)

	if r.sender.calls != 1 || !r.sink.Pending() {
		t.Fatalf("expected a stop to respect the retry backoff, got %d attempts", r.sender.calls)
	}
}

func TestStopDeliversOnceTheBackoffHasPassed(t *testing.T) {
	t.Parallel()

	r := newRig(15*time.Minute, 0)
	r.sender.fail()
	r.observe(t, killRecord("k1", alertBase, "worker", 501))

	r.now = alertBase.Add(sendRetryBase)
	r.sink.Stop(t.Context(), r.now)

	messages := r.sender.messages()
	if len(messages) != 1 || r.sender.calls != 2 || r.sink.Pending() {
		t.Fatalf("expected a stop to deliver an alert whose backoff passed, got %d attempts and %+v", r.sender.calls, messages)
	}
}

func TestFailedDeliveryRetriesWithBackoff(t *testing.T) {
	t.Parallel()

	r := newRig(15*time.Minute, 2)
	r.observe(t, killRecord("k1", alertBase, "worker", 501))
	if got := r.sender.messages(); len(got) != 0 || !r.sink.Pending() || r.sink.outbox.attempts != 1 {
		t.Fatalf("expected the failed alert to stay pending, got %+v", got)
	}

	r.sink.Tick(t.Context(), alertBase.Add(sendRetryBase-time.Second))
	if r.sender.calls != 1 {
		t.Fatalf("expected no retry before the backoff elapsed, got %d calls", r.sender.calls)
	}

	r.sink.Tick(t.Context(), alertBase.Add(sendRetryBase))
	if r.sink.outbox.attempts != 2 || !r.sink.outbox.retryAt.Equal(alertBase.Add(sendRetryBase+2*sendRetryBase)) {
		t.Fatalf("expected the backoff to double after the second failure, got %+v", r.sink.outbox)
	}

	r.sink.Tick(t.Context(), alertBase.Add(3*sendRetryBase))
	if got := r.sender.messages(); len(got) != 1 || r.sink.Pending() || r.sink.outbox.attempts != 0 {
		t.Fatalf("expected the alert to be delivered on the third attempt, got %+v", got)
	}
}

func TestDigestKeepsItsIDAcrossRetries(t *testing.T) {
	t.Parallel()

	r := newRig(15*time.Minute, 0)
	r.observe(t, killRecord("k1", alertBase, "worker", 501))
	r.now = alertBase.Add(time.Minute)
	r.observe(t, killRecord("k2", r.now, "worker", 502))
	r.sender.fail()
	r.sink.Tick(t.Context(), alertBase.Add(15*time.Minute))
	digestID := r.sink.outbox.digest.id

	r.sink.Tick(t.Context(), alertBase.Add(15*time.Minute+sendRetryBase))
	messages := r.sender.messages()
	if len(messages) != 2 || messages[1].ID != digestID+"_1" || digestID == "" {
		t.Fatalf("expected the retried summary to keep its ID %q, got %+v", digestID, messages)
	}
}

func TestReportsQueueUpWhileDeliveryIsDown(t *testing.T) {
	t.Parallel()

	r := newRig(15*time.Minute, 2)
	r.observe(t, killRecord("k1", alertBase, "worker", 501))
	r.observe(t, killRecord("k2", alertBase, "worker", 502))
	r.sink.Tick(t.Context(), alertBase.Add(15*time.Minute))
	r.now = alertBase.Add(15 * time.Minute)
	r.observe(t, killRecord("k3", r.now, "browser", 503))
	if got := r.sender.messages(); len(got) != 0 || !r.sink.Pending() {
		t.Fatalf("expected every report to wait for delivery, got %+v", got)
	}

	r.sink.Tick(t.Context(), alertBase.Add(15*time.Minute+2*sendRetryBase))
	messages := r.sender.messages()
	if len(messages) != 2 || !strings.Contains(messages[0].Body, "Victim: worker (pid 501") {
		t.Fatalf("expected the detailed alert before one merged summary, got %+v", messages)
	}
	if !strings.Contains(messages[1].Body, "OOM kills: 2\n") || strings.Contains(messages[1].Body, "worker (pid 501)") {
		t.Fatalf("expected the two waiting kills in the summary, got %q", messages[1].Body)
	}
	if r.sink.Pending() || !r.sink.outbox.empty() {
		t.Fatal("expected the queue to drain")
	}
}

func TestKillAfterTheDeadlineJoinsTheSummaryWhileDeliveryIsDown(t *testing.T) {
	t.Parallel()

	r := newRig(15*time.Minute, 0)
	r.observe(t, killRecord("k1", alertBase, "worker", 501))
	r.now = alertBase.Add(time.Minute)
	r.observe(t, killRecord("k2", r.now, "worker", 502))
	r.sender.fail()
	r.now = alertBase.Add(16 * time.Minute)
	r.observe(t, killRecord("k3", r.now, "browser", 503))
	if got := r.sender.messages(); len(got) != 1 || r.sink.outbox.digest == nil || r.sink.outbox.digest.total != 2 {
		t.Fatalf("expected the late kill to join the undelivered summary, got %+v", got)
	}

	r.sink.Tick(t.Context(), alertBase.Add(16*time.Minute+sendRetryBase))
	messages := r.sender.messages()
	if len(messages) != 2 || !strings.Contains(messages[1].Body, "OOM kills: 2\n") || r.sink.Pending() {
		t.Fatalf("expected one summary for both kills once delivery recovers, got %+v", messages)
	}
}

func TestStormMemoryStaysBounded(t *testing.T) {
	t.Parallel()

	r := newRig(15*time.Minute, 0)
	for index := range 1000 {
		r.observe(t, killRecord("k", alertBase.Add(time.Duration(index)*time.Millisecond), "worker", 501+index))
	}
	if got := r.sink.window.batch.total; got != 999 {
		t.Fatalf("expected every later kill to be counted, got %d", got)
	}
	if got := len(r.sink.window.batch.latest); got != digestListSize {
		t.Fatalf("expected at most %d examples to be kept, got %d", digestListSize, got)
	}
}
