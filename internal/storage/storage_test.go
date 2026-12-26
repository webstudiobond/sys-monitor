package storage

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/kernel"
)

func TestNewSinkKeepsItsSettings(t *testing.T) {
	t.Parallel()

	sink := NewSink(nil, Settings{ServerName: serverName, Burst: testBurst, Cooldown: testCooldown})
	if sink.notifier != nil || sink.logger == nil || sink.clock == nil || sink.server != serverName || sink.namesDir != sysDir ||
		sink.nameCache == nil {
		t.Fatalf("unexpected sink wiring: %+v", sink)
	}
	if sink.wait != testBurst || sink.gap != testCooldown || sink.retryBase != sendRetryBase {
		t.Fatalf("unexpected sink timings: %+v", sink)
	}
}

func TestNewSinkStartsIdle(t *testing.T) {
	t.Parallel()

	sink := NewSink(nil, Settings{})
	if len(sink.faults) != 0 || len(sink.nameCache) != 0 || sink.burst != nil || len(sink.queue) != 0 || !sink.retryAt.IsZero() ||
		sink.attempts != 0 || sink.replaying || sink.nameFailureReported || sink.Pending() {
		t.Fatalf("expected a sink that starts idle: %+v", sink)
	}
}

func TestObserveReportsTheFirstBurstWhenItsWindowCloses(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.live(t.Context(), blockErrorAt(1, 1))
	if !r.sink.Pending() {
		t.Fatal("expected the open burst window to hold the cursor")
	}

	r.advance(10 * time.Second)
	r.tick(t.Context())
	r.sender.expectSilence(t)

	r.advance(testBurst - 10*time.Second)
	r.tick(t.Context())
	messages := r.sender.messages()
	if len(messages) != 1 {
		t.Fatalf("expected one report when the window closes, got %+v", messages)
	}
	assertMessage(t, messages[0], errorTitle+serverName,
		"Time: 2026-12-19 23:40:28\n\nBlock I/O — sdb: 1 message, 23:39:58 - 23:39:58\n  "+blockErrorAt(1, 1))
	if r.sink.Pending() {
		t.Fatal("expected a delivered report to release the cursor")
	}

	r.tick(t.Context())
	if got := len(r.sender.messages()); got != 1 {
		t.Fatalf("expected no second report for the same burst, got %d", got)
	}
}

func TestObserveCondensesABurstPerDeviceAndClass(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	ctx := t.Context()
	writeMapperName(t, r.sink.namesDir, mapperDeviceAt(7), mapperNameAt(7))
	r.live(ctx, journalAbortAt(7))
	r.advance(time.Second)
	r.live(ctx, fsErrorAt(7, 7))
	r.advance(time.Second)
	r.live(ctx, blockErrorAt(1, 1))
	r.advance(time.Second)
	r.live(ctx, blockErrorAt(1, 2))
	r.advance(time.Second)
	r.live(ctx, snapshotInvalidated())

	messages := r.reportBurst(ctx)
	if len(messages) != 1 {
		t.Fatalf("expected one report for the whole burst, got %+v", messages)
	}
	want := "Time: 2026-12-19 23:40:32\n\n" +
		"Block I/O — sdb: 2 messages, 23:40:00 - 23:40:01\n  " + blockErrorAt(1, 1) + "\n\n" +
		"Filesystem — dm-7 (vg7-lv7): 1 message, 23:39:59 - 23:39:59\n  " + fsErrorAt(7, 7) + "\n\n" +
		"Journal — dm-7 (vg7-lv7): 1 message, 23:39:58 - 23:39:58\n  " + journalAbortAt(7) + "\n\n" +
		"Device mapper: 1 message, 23:40:02 - 23:40:02\n  " + snapshotInvalidated()
	assertMessage(t, messages[0], errorTitle+serverName, want)
}

func TestObserveReportsTheFirstErrorAtOnceWithoutABurst(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.sink.wait = 0
	ctx := t.Context()
	r.live(ctx, blockErrorAt(1, 1))

	messages := r.sender.messages()
	if len(messages) != 1 || r.sink.Pending() {
		t.Fatalf("expected the first error to be reported at once, got %+v", messages)
	}
	assertMessage(t, messages[0], errorTitle+serverName,
		"Time: 2026-12-19 23:39:58\n\nBlock I/O — sdb: 1 message, 23:39:58 - 23:39:58\n  "+blockErrorAt(1, 1))

	r.live(ctx, blockErrorAt(1, 2))
	if got := len(r.sender.messages()); got != 1 || r.sink.Pending() {
		t.Fatalf("expected an error under cooldown to stay unreported, got %d reports", got)
	}
}

func TestStopReportsTheErrorsThatWaitForTheBurst(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.live(t.Context(), blockErrorAt(1, 1))
	if !r.sink.Pending() {
		t.Fatal("expected the open burst window to hold the cursor")
	}

	r.sink.Stop(t.Context(), r.now())

	messages := r.sender.messages()
	if len(messages) != 1 || r.sink.burst != nil || r.sink.Pending() {
		t.Fatalf("expected a stop to report the open burst and release the cursor, got %+v", messages)
	}
	assertMessage(t, messages[0], errorTitle+serverName,
		"Time: 2026-12-19 23:39:58\n\nBlock I/O — sdb: 1 message, 23:39:58 - 23:39:58\n  "+blockErrorAt(1, 1))
}

func TestStopDeliversOnlyReportsWhoseBackoffPassed(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.sink.wait = 0
	ctx := t.Context()
	r.sender.fail(1)
	r.live(ctx, blockErrorAt(1, 5))

	r.sink.Stop(ctx, r.now())
	if got := r.sender.attempts(); got != 1 || !r.sink.Pending() {
		t.Fatalf("expected a stop to respect the retry backoff, got %d attempts", got)
	}

	r.advance(time.Second)
	r.sink.Stop(ctx, r.now())
	messages := r.sender.messages()
	if len(messages) != 1 || r.sender.attempts() != 2 || r.sink.Pending() {
		t.Fatalf("expected a stop to deliver a report whose backoff passed, got %+v", messages)
	}
}

func TestStopOnAnIdleSinkSendsNothing(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.sink.Stop(t.Context(), r.now())
	if got := r.sender.attempts(); got != 0 || r.sink.Pending() {
		t.Fatalf("expected a stop on an idle sink to change nothing, got %d attempts", got)
	}
}

func TestObserveHoldsFurtherErrorsUntilTheCooldownExpires(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	ctx := t.Context()
	r.live(ctx, blockErrorAt(1, 1))
	r.reportBurst(ctx)

	r.advance(10 * time.Minute)
	r.live(ctx, blockErrorAt(1, 2))
	if r.sink.Pending() {
		t.Fatal("expected an error under cooldown to leave the cursor alone")
	}

	r.advance(50*time.Minute - time.Second)
	r.tick(ctx)
	if got := len(r.sender.messages()); got != 1 {
		t.Fatalf("expected the cooldown to hold the error back, got %d reports", got)
	}

	r.advance(time.Second)
	r.tick(ctx)
	messages := r.sender.messages()
	if len(messages) != 2 {
		t.Fatalf("expected a summary once the cooldown expired, got %+v", messages)
	}
	assertMessage(t, messages[1], errorsTitle+serverName,
		"Time: 2026-12-20 00:40:28\n\nBlock I/O — sdb: 1 message since the last report, 2 in total, the last one at 2026-12-19 23:50:28\n  "+blockErrorAt(1, 2))
	if r.sink.Pending() {
		t.Fatal("expected a delivered summary to release the cursor")
	}
}

func TestTickDoublesTheCooldownAfterEverySummary(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	ctx := t.Context()
	r.live(ctx, blockErrorAt(1, 1))
	r.reportBurst(ctx)
	r.advance(time.Minute)
	r.live(ctx, blockErrorAt(1, 2))
	r.advance(testCooldown - time.Second)
	r.tick(ctx)
	if got := len(r.sender.messages()); got != 2 {
		t.Fatalf("expected the first summary after an hour, got %d reports", got)
	}

	r.live(ctx, blockErrorAt(1, 3))
	r.advance(30 * time.Minute)
	r.tick(ctx)
	if got := len(r.sender.messages()); got != 2 {
		t.Fatalf("expected the doubled cooldown to hold the errors back, got %d reports", got)
	}

	r.live(ctx, blockErrorAt(1, 4))
	r.advance(45 * time.Minute)
	r.tick(ctx)
	if got := len(r.sender.messages()); got != 2 {
		t.Fatalf("expected the doubled cooldown to hold the errors back, got %d reports", got)
	}

	r.live(ctx, blockErrorAt(1, 5))
	r.advance(45*time.Minute - time.Second)
	r.tick(ctx)
	if got := len(r.sender.messages()); got != 2 {
		t.Fatalf("expected the doubled cooldown to hold the errors back, got %d reports", got)
	}

	r.advance(time.Second)
	r.tick(ctx)
	messages := r.sender.messages()
	if len(messages) != 3 {
		t.Fatalf("expected the second summary after two hours, got %+v", messages)
	}
	assertMessage(t, messages[2], errorsTitle+serverName,
		"Time: 2026-12-20 02:41:27\n\nBlock I/O — sdb: 3 messages since the last report, 5 in total, the last one at 01:56:27\n  "+blockErrorAt(1, 5))
}

func TestTickKeepsAGrownCooldownWithinADay(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.sink.wait = 0
	r.sink.gap = maxCooldown
	ctx := t.Context()
	r.live(ctx, blockErrorAt(1, 1))
	r.live(ctx, blockErrorAt(1, 2))

	r.advance(12 * time.Hour)
	r.live(ctx, blockErrorAt(1, 3))
	r.advance(12 * time.Hour)
	r.tick(ctx)
	if got := len(r.sender.messages()); got != 2 {
		t.Fatalf("expected a summary after the longest cooldown, got %d reports", got)
	}
	if got := r.sink.faults[faultKey{device: "sdb", class: classBlock}].wait; got != maxCooldown {
		t.Fatalf("expected the cooldown to stop at a day, got %s", got)
	}
}

func TestTickClosesAQuietEpisodeWithUnreportedErrors(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	ctx := t.Context()
	r.live(ctx, blockErrorAt(1, 1))
	r.reportBurst(ctx)
	r.advance(10 * time.Minute)
	r.live(ctx, blockErrorAt(1, 2))
	r.advance(50 * time.Minute)
	r.tick(ctx)

	r.advance(5 * time.Minute)
	r.live(ctx, blockErrorAt(1, 3))
	r.advance(testCooldown)
	r.tick(ctx)
	messages := r.sender.messages()
	if len(messages) != 3 {
		t.Fatalf("expected a closing summary once the errors stopped, got %+v", messages)
	}
	assertMessage(t, messages[2], errorsTitle+serverName,
		"Time: 2026-12-20 01:45:28\n\nBlock I/O — sdb: 1 message since the last report, 3 in total, the last one at 00:45:28, then quiet\n  "+blockErrorAt(1, 3))
	if len(r.sink.faults) != 0 || r.sink.Pending() {
		t.Fatalf("expected the closed episode to leave nothing behind, got %+v", r.sink)
	}
}

func TestTickEndsAQuietEpisodeWithoutUnreportedErrorsSilently(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	ctx := t.Context()
	r.live(ctx, blockErrorAt(1, 1))
	r.reportBurst(ctx)

	r.advance(testCooldown)
	r.tick(ctx)
	if got := len(r.sender.messages()); got != 1 || len(r.sink.faults) != 0 {
		t.Fatalf("expected the episode to end without a report, got %d reports and %+v", got, r.sink.faults)
	}

	r.live(ctx, blockErrorAt(1, 4))
	if !r.sink.Pending() {
		t.Fatal("expected an error after a quiet episode to open a new one")
	}
	messages := r.reportBurst(ctx)
	if len(messages) != 2 {
		t.Fatalf("expected the new episode to be reported, got %+v", messages)
	}
	assertMessage(t, messages[1], errorTitle+serverName,
		"Time: 2026-12-20 00:40:58\n\nBlock I/O — sdb: 1 message, 00:40:28 - 00:40:28\n  "+blockErrorAt(1, 4))
}

func TestObserveClosesADueWindowBeforeCollectingANewError(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	ctx := t.Context()
	r.live(ctx, blockErrorAt(1, 1))
	r.advance(testBurst + time.Second)
	r.live(ctx, fsErrorAt(8, 8))

	messages := r.sender.messages()
	if len(messages) != 1 || !r.sink.Pending() {
		t.Fatalf("expected the expired window to close and a new one to open, got %+v", messages)
	}
	assertMessage(t, messages[0], errorTitle+serverName,
		"Time: 2026-12-19 23:40:29\n\nBlock I/O — sdb: 1 message, 23:39:58 - 23:39:58\n  "+blockErrorAt(1, 1))

	messages = r.reportBurst(ctx)
	if len(messages) != 2 {
		t.Fatalf("expected the new error to be reported on its own, got %+v", messages)
	}
	assertMessage(t, messages[1], errorTitle+serverName,
		"Time: 2026-12-19 23:40:59\n\nFilesystem — dm-8: 1 message, 23:40:29 - 23:40:29\n  "+fsErrorAt(8, 8))
}

func TestSettleReportsTheErrorsOfTheDowntimeTogether(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	ctx := t.Context()
	down := startedAt.Add(-2 * time.Hour)
	r.missed(ctx, blockErrorAt(1, 1), down)
	r.missed(ctx, blockErrorAt(1, 2), down.Add(time.Second))
	r.missed(ctx, fsErrorAt(9, 9), down.Add(2*time.Second))
	if !r.sink.Pending() {
		t.Fatal("expected replayed errors to hold the cursor until they are settled")
	}

	r.tick(ctx)
	r.sender.expectSilence(t)

	r.sink.Settle(ctx, 2*time.Hour, r.now())
	messages := r.sender.messages()
	if len(messages) != 1 || r.sink.Pending() {
		t.Fatalf("expected one report for the replay, got %+v", messages)
	}
	assertMessage(t, messages[0], errorTitle+serverName,
		"Time: 2026-12-19 23:39:58\nDowntime: 2h0m0s\n\nBlock I/O — sdb: 2 messages, 21:39:58 - 21:39:59\n  "+blockErrorAt(1, 1)+
			"\n\nFilesystem — dm-9: 1 message, 21:40:00 - 21:40:00\n  "+fsErrorAt(9, 9))

	r.live(ctx, blockErrorAt(1, 3))
	if got := len(r.sender.messages()); got != 1 || r.sink.Pending() {
		t.Fatalf("expected a replayed fault to start under cooldown, got %d reports", got)
	}
}

func TestObserveKeepsErrorsUnderCooldownOutOfTheBurstOfANewDevice(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	ctx := t.Context()
	r.live(ctx, blockErrorAt(1, 1))
	r.reportBurst(ctx)

	r.advance(time.Minute)
	r.live(ctx, blockErrorAt(1, 2))
	r.live(ctx, fsErrorAt(17, 17))

	messages := r.reportBurst(ctx)
	if len(messages) != 2 {
		t.Fatalf("expected the burst of the new device to be reported, got %+v", messages)
	}
	assertMessage(t, messages[1], errorTitle+serverName,
		"Time: 2026-12-19 23:41:58\n\nFilesystem — dm-17: 1 message, 23:41:28 - 23:41:28\n  "+fsErrorAt(17, 17))

	r.advance(58*time.Minute + 30*time.Second)
	r.tick(ctx)
	messages = r.sender.messages()
	if len(messages) != 3 {
		t.Fatalf("expected the device under cooldown to be summarised once it expired, got %+v", messages)
	}
	assertMessage(t, messages[2], errorsTitle+serverName,
		"Time: 2026-12-20 00:40:28\n\nBlock I/O — sdb: 1 message since the last report, 2 in total, the last one at 2026-12-19 23:41:28\n  "+blockErrorAt(1, 2))
}

func TestSettleWithoutReplayedErrorsDoesNothing(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.sink.Settle(t.Context(), time.Hour, r.now())

	r.sender.expectSilence(t)
	if r.sink.Pending() {
		t.Fatal("expected a settle without replayed errors to leave the cursor alone")
	}
}

func TestObserveCountsDevicesBeyondTheLimitTogether(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	ctx := t.Context()
	for index := range maxFaults + 10 {
		r.live(ctx, fmt.Sprintf("Buffer I/O error on dev vd%c%c, logical block %d, async page read", 'a'+index/10, 'a'+index%10, index))
	}

	messages := r.reportBurst(ctx)
	if len(messages) != 1 || len(r.sink.faults) != maxFaults {
		t.Fatalf("expected one report over %d tracked faults, got %d reports and %d faults",
			maxFaults, len(messages), len(r.sink.faults))
	}
	if got := strings.Count(messages[0].Body, "Block I/O — vd"); got != maxFaults-1 {
		t.Fatalf("expected %d faults on their own, got %d", maxFaults-1, got)
	}
	if !strings.HasSuffix(messages[0].Body, "\n\nOther: 11 messages, 23:39:58 - 23:39:58") {
		t.Fatalf("expected the devices beyond the limit to be counted together, got:\n%s", messages[0].Body)
	}
}

func TestObserveIgnoresRoutineKernelMessages(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	ctx := t.Context()
	r.live(ctx, snapshotMountedReadOnly())
	r.live(ctx, containerLinkEvent())

	r.sender.expectSilence(t)
	if r.sink.Pending() || len(r.sink.faults) != 0 {
		t.Fatalf("expected routine kernel messages to leave the sink idle, got %+v", r.sink)
	}
}

func TestObserveReportsErrorsWithoutADevice(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	ctx := t.Context()
	r.live(ctx, unnamedBlockError())
	r.live(ctx, ioctlTableError())

	messages := r.reportBurst(ctx)
	if len(messages) != 1 {
		t.Fatalf("expected one report for the burst, got %+v", messages)
	}
	assertMessage(t, messages[0], errorTitle+serverName,
		"Time: 2026-12-19 23:40:28\n\nBlock I/O — unknown device: 1 message, 23:39:58 - 23:39:58\n  "+unnamedBlockError()+
			"\n\nDevice mapper: 1 message, 23:39:58 - 23:39:58\n  "+ioctlTableError())
}

func TestEventTime(t *testing.T) {
	t.Parallel()

	tests := []struct {
		at   time.Time
		want time.Time
		name string
	}{
		{name: "missing stamp", at: time.Time{}, want: startedAt},
		{name: "stamp from the future", at: startedAt.Add(time.Second), want: startedAt},
		{name: "stamp of the record", at: startedAt.Add(-time.Second), want: startedAt.Add(-time.Second)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := eventTime(tc.at, startedAt); !got.Equal(tc.want) {
				t.Fatalf("expected %s, got %s", tc.want, got)
			}
		})
	}
}

func TestObserveStaleRecordTimestampDoesNotExpireActiveEpisode(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	ctx := t.Context()
	r.live(ctx, blockErrorAt(1, 1))
	r.reportBurst(ctx)

	r.advance(10 * time.Minute)
	staleAt := r.now().Add(-2 * testCooldown)
	r.sink.Observe(ctx, kernel.Record{At: staleAt, Message: blockErrorAt(1, 2)})

	r.advance(20 * time.Minute)
	r.tick(ctx)
	if len(r.sender.messages()) != 1 || len(r.sink.faults) != 1 {
		t.Fatalf("expected stale record timestamp to keep episode open, got %d reports and %+v", len(r.sender.messages()), r.sink.faults)
	}

	r.advance(30 * time.Minute)
	r.tick(ctx)
	messages := r.sender.messages()
	if len(messages) != 2 || len(r.sink.faults) != 1 {
		t.Fatalf("expected scheduled summary instead of premature close, got %d reports and %+v", len(messages), r.sink.faults)
	}
	assertMessage(t, messages[1], errorsTitle+serverName,
		"Time: 2026-12-20 00:40:28\n\nBlock I/O — sdb: 1 message since the last report, 2 in total, the last one at 2026-12-19 21:50:28\n  "+blockErrorAt(1, 2))

	r.advance(10 * time.Minute)
	r.tick(ctx)
	if len(r.sender.messages()) != 2 || len(r.sink.faults) != 0 {
		t.Fatalf("expected episode to close silently after quiet time, got %d reports and %+v", len(r.sender.messages()), r.sink.faults)
	}
}
