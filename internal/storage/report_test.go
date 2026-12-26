package storage

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/notify"
)

func TestDeliverTellsASpentSliceFromAFailure(t *testing.T) {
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

			r := newRig(t)
			r.sink.queue = []notify.Message{{Title: "first"}, {Title: "second"}}
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			var sent []notify.Message
			calls := 0
			sender := &contextSender{onSend: func(turn context.Context, message notify.Message) error {
				calls++
				if calls == tc.cutAt {
					cancel()
					return turn.Err()
				}
				sent = append(sent, message)
				return nil
			}}
			r.sink.notifier = sender
			if tc.cutAt == 0 {
				cancel()
			}

			r.sink.deliver(ctx, r.now())

			if len(sent) != tc.sent || len(r.sink.queue) != 2-tc.sent {
				t.Fatalf("expected %d reports delivered and the rest kept, got %+v and %+v", tc.sent, sent, r.sink.queue)
			}
			wantRetry := time.Time{}
			if tc.attempts > 0 {
				wantRetry = r.now().Add(time.Second)
			}
			if r.sink.attempts != tc.attempts || !r.sink.retryAt.Equal(wantRetry) || !r.sink.Pending() {
				t.Fatalf("expected %d attempts and the rest still owed, got %d attempts and a retry at %v",
					tc.attempts, r.sink.attempts, r.sink.retryAt)
			}

			r.advance(time.Second)
			r.tick(t.Context())

			if len(sent) != 2 || r.sink.Pending() {
				t.Fatalf("expected the next tick to deliver the rest without a penalty, got %+v", sent)
			}
		})
	}
}

func TestTickRetriesAnUndeliveredReportWithBackoff(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.sink.wait = 0
	var logs syncedBuffer
	r.sink.logger = capturingLogger(&logs)
	ctx := t.Context()
	r.sender.fail(1)
	r.live(ctx, blockErrorAt(1, 5))

	assertLogged(t, &logs, "storage error report is queued")
	assertLogged(t, &logs, "storage error report cannot be delivered, retrying")
	queued := r.sink.queue[0].ID
	if queued == "" || !r.sink.Pending() || r.sender.attempts() != 1 {
		t.Fatalf("expected the undelivered report to be kept and owed, got %+v", r.sink.queue)
	}

	r.tick(ctx)
	if got := r.sender.attempts(); got != 1 {
		t.Fatalf("expected no retry before the backoff passed, got %d attempts", got)
	}

	r.advance(time.Second)
	r.tick(ctx)
	messages := r.sender.messages()
	if len(messages) != 1 || r.sender.attempts() != 2 || r.sink.Pending() {
		t.Fatalf("expected the retried report to be delivered, got %+v", messages)
	}
	if messages[0].ID != queued {
		t.Fatalf("expected the retried report to keep its ID %q, got %q", queued, messages[0].ID)
	}
}

func TestTickSendsReportsInChronologicalOrder(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	ctx := t.Context()
	r.live(ctx, blockErrorAt(1, 1))
	messages := r.reportBurst(ctx)
	if len(messages) != 1 {
		t.Fatalf("expected the first burst to be reported, got %+v", messages)
	}
	assertMessage(t, messages[0], errorTitle+serverName,
		"Time: 2026-12-19 23:40:28\n\nBlock I/O — sdb: 1 message, 23:39:58 - 23:39:58\n  "+blockErrorAt(1, 1))

	r.advance(9 * time.Minute)
	r.live(ctx, fsErrorAt(12, 12))
	messages = r.reportBurst(ctx)
	if len(messages) != 2 {
		t.Fatalf("expected the second burst to be reported, got %+v", messages)
	}
	assertMessage(t, messages[1], errorTitle+serverName,
		"Time: 2026-12-19 23:49:58\n\nFilesystem — dm-12: 1 message, 23:49:28 - 23:49:28\n  "+fsErrorAt(12, 12))

	r.advance(30 * time.Second)
	r.live(ctx, blockErrorAt(1, 2))
	r.advance(10 * time.Minute)
	r.live(ctx, fsErrorAt(12, 13))
	r.advance(40 * time.Minute)
	r.tick(ctx)
	messages = r.sender.messages()
	if len(messages) != 3 {
		t.Fatalf("expected a summary of the errors under cooldown, got %+v", messages)
	}
	assertMessage(t, messages[2], errorsTitle+serverName,
		"Time: 2026-12-20 00:40:28\n\nBlock I/O — sdb: 1 message since the last report, 2 in total, the last one at 2026-12-19 23:50:28\n  "+blockErrorAt(1, 2))

	r.advance(9*time.Minute + 30*time.Second)
	r.tick(ctx)
	messages = r.sender.messages()
	if len(messages) != 4 {
		t.Fatalf("expected a summary of the second device, got %+v", messages)
	}
	assertMessage(t, messages[3], errorsTitle+serverName,
		"Time: 2026-12-20 00:49:58\n\nFilesystem — dm-12: 1 message since the last report, 2 in total, the last one at 00:00:28\n  "+fsErrorAt(12, 13))

	r.advance(5 * time.Minute)
	r.live(ctx, fsErrorAt(12, 14))
	r.advance(testCooldown)
	r.tick(ctx)
	messages = r.sender.messages()
	if len(messages) != 5 {
		t.Fatalf("expected a closing summary of the episode that went quiet, got %+v", messages)
	}
	assertMessage(t, messages[4], errorsTitle+serverName,
		"Time: 2026-12-20 01:54:58\n\nFilesystem — dm-12: 1 message since the last report, 3 in total, the last one at 00:54:58, then quiet\n  "+fsErrorAt(12, 14))
	if len(r.sink.faults) != 0 || r.sink.Pending() {
		t.Fatalf("expected nothing to be left once every episode ended, got %+v", r.sink)
	}
}

func TestTickDrainsEveryQueuedReportOnceTheChannelReturns(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	ctx := t.Context()
	r.live(ctx, blockErrorAt(1, 1))
	r.reportBurst(ctx)
	r.advance(10 * time.Minute)
	r.live(ctx, blockErrorAt(1, 2))
	r.advance(50 * time.Minute)
	r.tick(ctx)
	r.live(ctx, fsErrorAt(15, 15))
	messages := r.reportBurst(ctx)
	if len(messages) != 3 {
		t.Fatalf("expected three reports so far, got %d", len(messages))
	}

	r.advance(30 * time.Second)
	r.live(ctx, blockErrorAt(1, 3))
	r.advance(48*time.Minute + 32*time.Second)
	r.live(ctx, fsErrorAt(15, 16))
	r.sender.fail(1)
	r.advance(11*time.Minute + 28*time.Second)
	r.tick(ctx)
	if got := r.sender.attempts(); got != 4 {
		t.Fatalf("expected one failed attempt of the queued reports, got %d attempts", got)
	}
	if got := len(r.sender.messages()); got != 3 || !r.sink.Pending() || len(r.sink.queue) != 2 {
		t.Fatalf("expected two reports to wait for the channel, got %d reports and %+v", got, r.sink.queue)
	}

	r.tick(ctx)
	if got := r.sender.attempts(); got != 4 {
		t.Fatalf("expected no retry before the backoff passed, got %d attempts", got)
	}

	r.advance(time.Second)
	r.tick(ctx)
	messages = r.sender.messages()
	if len(messages) != 5 || r.sink.Pending() {
		t.Fatalf("expected both queued reports to be delivered, got %+v", messages)
	}
	assertMessage(t, messages[3], errorsTitle+serverName,
		"Time: 2026-12-20 01:41:28\n\nBlock I/O — sdb: 1 message since the last report, 3 in total, the last one at 00:41:28, then quiet\n  "+blockErrorAt(1, 3))
	assertMessage(t, messages[4], errorsTitle+serverName,
		"Time: 2026-12-20 01:41:28\n\nFilesystem — dm-15: 1 message since the last report, 2 in total, the last one at 01:30:00\n  "+fsErrorAt(15, 16))
}

func TestUndeliveredReportsNeverOutgrowTheQueue(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.sink.wait = 0
	r.sink.gap = time.Second
	var logs syncedBuffer
	r.sink.logger = capturingLogger(&logs)
	r.sender.fail(math.MaxInt32)
	ctx := t.Context()
	for range maxQueuedReports + 2 {
		r.advance(2 * time.Second)
		r.live(ctx, blockErrorAt(1, 1))
	}

	if got := len(r.sink.queue); got != maxQueuedReports {
		t.Fatalf("expected the queue to hold at most %d reports, got %d", maxQueuedReports, got)
	}
	assertLogged(t, &logs, "the newest one replaces the previous tail")

	r.sender.recover()
	r.advance(time.Hour)
	r.tick(ctx)
	messages := r.sender.messages()
	if len(messages) != maxQueuedReports {
		t.Fatalf("expected the %d kept reports to be delivered, got %d", maxQueuedReports, len(messages))
	}
	if r.sink.queue != nil || cap(r.sink.queue) != 0 {
		t.Fatalf("expected drained queue backing array to be released, got len=%d cap=%d", len(r.sink.queue), cap(r.sink.queue))
	}
	if !strings.Contains(messages[0].Body, "1 message, 23:40:00 - 23:40:00") {
		t.Fatalf("expected the first report of the outage to be kept, got %q", messages[0].Body)
	}
	if !strings.Contains(messages[maxQueuedReports-2].Body, "1 message, 23:42:04 - 23:42:04") ||
		!strings.Contains(messages[maxQueuedReports-1].Body, "1 message, 23:42:10 - 23:42:10") {
		t.Fatalf("expected the tail to hold the latest reports, got %q and %q",
			messages[maxQueuedReports-2].Body, messages[maxQueuedReports-1].Body)
	}
}

func TestObserveKeepsTheReportWhenDeliveryIsCutShort(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.sink.wait = 0
	r.sender.held = make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.live(ctx, blockErrorAt(1, 1))
	}()
	select {
	case <-r.sender.held:
	case <-time.After(5 * time.Second):
		t.Fatal("expected the report to wait inside the channel")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the cut-short delivery to return")
	}
	if len(r.sender.messages()) != 0 || !r.sink.Pending() {
		t.Fatalf("expected the cut-short report to stay owed, got %+v", r.sender.messages())
	}

	r.sender.mu.Lock()
	r.sender.held = nil
	r.sender.mu.Unlock()
	r.advance(time.Second)
	r.tick(t.Context())
	messages := r.sender.messages()
	if len(messages) != 1 || r.sink.Pending() {
		t.Fatalf("expected the kept report to be delivered by the next tick, got %+v", messages)
	}
	assertMessage(t, messages[0], errorTitle+serverName,
		"Time: 2026-12-19 23:39:58\n\nBlock I/O — sdb: 1 message, 23:39:58 - 23:39:58\n  "+blockErrorAt(1, 1))
}
