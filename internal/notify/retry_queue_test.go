package notify

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDispatcherRetriesFailedPeerWithoutDuplicatingHealthyChannel(t *testing.T) {
	t.Parallel()

	healthy := &toggleSender{name: "healthy"}
	flaky := &toggleSender{name: "flaky", err: retryable(errSenderDown)}

	d := NewDispatcher(Routing{}, healthy, flaky)
	d.EnableRetries()
	d.retries.workers["flaky"].baseDelay = time.Millisecond

	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	wg.Go(func() {
		d.RunRetries(ctx)
	})
	t.Cleanup(func() {
		cancel()
		wg.Wait()
	})

	if err := d.Send(ctx, Message{Category: CategoryAudit, Title: "login-1"}); err != nil {
		t.Fatalf("expected partial failure to succeed via healthy peer, got %v", err)
	}
	if len(healthy.messages()) != 1 || len(flaky.messages()) != 0 {
		t.Fatalf("unexpected immediate deliveries healthy=%d flaky=%d", len(healthy.messages()), len(flaky.messages()))
	}

	flaky.setError(nil)
	deadline := time.Now().Add(2 * time.Second)
	for len(flaky.messages()) == 0 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}

	if got := flaky.messages(); len(got) != 1 || got[0].Title != "login-1" {
		t.Fatalf("expected flaky peer to receive queued login-1 once recovered, got %+v", got)
	}
	if len(healthy.messages()) != 1 {
		t.Fatalf("expected healthy peer never to receive duplicate, got %d", len(healthy.messages()))
	}
}

func TestChannelRetryWorkerBoundsQueueAndStopsOnCancel(t *testing.T) {
	t.Parallel()

	sender := &toggleSender{name: "bounded", err: errSenderDown}
	worker := newRetryWorker(sender, nil)
	worker.baseDelay = time.Hour

	for index := range channelQueueLimit + 10 {
		worker.enqueue(Message{Title: "msg-" + string(rune('a'+index%26)), Body: string(rune('0' + index))})
	}
	worker.mu.Lock()
	gotLen := len(worker.queue)
	firstSeq := worker.queue[0].seq
	worker.mu.Unlock()
	if gotLen != channelQueueLimit || firstSeq != 11 {
		t.Fatalf("expected queue capped at %d starting at seq 11, got len=%d firstSeq=%d", channelQueueLimit, gotLen, firstSeq)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		worker.run(ctx)
		close(done)
	}()
	cancel()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for retry worker to exit on context cancel")
	}
}

func TestDispatcherRetryPreservesMatrixTxnID(t *testing.T) {
	t.Parallel()

	healthy := &toggleSender{name: "healthy-peer"}
	recorder := newRecorder(
		http.StatusServiceUnavailable,
		http.StatusServiceUnavailable,
		http.StatusServiceUnavailable,
		http.StatusOK,
	)
	matrix := NewMatrix(recorder.client(), "mx-bg", "https://matrix-queue.example.net", "!queue:matrix-queue.example.net", fakeMatrixToken)

	d := NewDispatcher(Routing{}, healthy, matrix)
	d.EnableRetries()
	d.retries.workers["mx-bg"].baseDelay = time.Millisecond

	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	wg.Go(func() {
		d.RunRetries(ctx)
	})
	t.Cleanup(func() {
		cancel()
		wg.Wait()
	})

	if err := d.Send(ctx, Message{Category: CategoryAudit, Title: "login-bg", Body: "body"}); err != nil {
		t.Fatalf("expected partial outage to succeed via healthy peer, got %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for len(recorder.recorded()) < 4 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}

	requests := recorder.recorded()
	if len(requests) != 4 {
		t.Fatalf("expected 3 initial attempts plus 1 background retry, got %d", len(requests))
	}
	prefix := "/_matrix/client/v3/rooms/%21queue:matrix-queue.example.net/send/m.room.message/mx-bg_"
	if !strings.HasPrefix(requests[0].path, prefix) || len(requests[0].path) == len(prefix) {
		t.Fatalf("expected mx-bg scoped txnId path, got %q", requests[0].path)
	}
	for i := 1; i < len(requests); i++ {
		if requests[i].path != requests[0].path {
			t.Fatalf("expected background retry %d to preserve txnId path %q, got %q", i, requests[0].path, requests[i].path)
		}
	}
}

func TestSlicesCloneOrNil(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		items []string
		want  []string
	}{
		{name: "nil list", items: nil, want: nil},
		{name: "empty list", items: []string{}, want: nil},
		{name: "ordered copy", items: []string{"later", "sooner"}, want: []string{"later", "sooner"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := slicesCloneOrNil(tc.items)
			if (got == nil) != (tc.want == nil) || !slices.Equal(got, tc.want) {
				t.Fatalf("slicesCloneOrNil(%q) = %q, want %q", tc.items, got, tc.want)
			}
			if got == nil {
				return
			}
			got[0] = "changed"
			if tc.items[0] == "changed" {
				t.Fatal("expected an independent copy of the order")
			}
		})
	}
}

func TestRetryPoolEnqueueIgnoresUnknownChannels(t *testing.T) {
	t.Parallel()

	sender := &fakeSender{name: "queued"}
	pool := newRetryPool(map[string]Sender{sender.name: sender}, []string{sender.name}, nil)

	pool.enqueue("unregistered", Message{Title: "dropped"})
	if _, ok := pool.workers[sender.name].peek(); ok {
		t.Fatal("expected a retry for an unregistered channel to be dropped")
	}

	pool.enqueue(sender.name, Message{Title: "kept"})
	if item, ok := pool.workers[sender.name].peek(); !ok || item.msg.Title != "kept" {
		t.Fatalf("expected the queued notification to be kept, got %+v, %v", item, ok)
	}
}

func TestChannelRetryWorkerRecordsFailedAttempts(t *testing.T) {
	t.Parallel()

	calls := make(chan struct{}, 1)
	sender := &attemptSender{name: "attempting", onSend: func() {
		select {
		case calls <- struct{}{}:
		default:
		}
	}}
	worker, cancel, done := startRetryWorker(t, sender)
	worker.enqueue(Message{Title: "retry-me"})

	for range 2 {
		select {
		case <-calls:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for the retry attempts")
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the retry worker to stop")
	}

	if attempts := worker.attempts; attempts < 1 {
		t.Fatalf("expected failed sends to be counted, got %d attempts", attempts)
	}
}

func TestChannelRetryWorkerStopsWhenCanceledDuringFailedSend(t *testing.T) {
	t.Parallel()

	sender := &attemptSender{name: "canceling"}
	worker, cancel, done := startRetryWorker(t, sender)
	sender.onSend = cancel
	worker.enqueue(Message{Title: "cancel-me"})

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the retry worker to stop")
	}
	if attempts := worker.attempts; attempts != 0 {
		t.Fatalf("expected a canceled context to skip counting the failed attempt, got %d attempts", attempts)
	}
}

func TestChannelRetryWorkerTracksFailedAttempts(t *testing.T) {
	t.Parallel()

	worker := &channelRetryWorker{}
	if got := []int{worker.markFailed(), worker.markFailed(), worker.markFailed()}; !slices.Equal(got, []int{1, 2, 3}) {
		t.Fatalf("expected consecutive attempt numbers, got %v", got)
	}
}

func TestTakeRemovesOnlyTheSettledHead(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		queue []queuedNotification
		want  []uint64
		seq   uint64
	}{
		{name: "empty queue", seq: 1},
		{name: "settled notification was evicted meanwhile", queue: []queuedNotification{{seq: 7}, {seq: 8}}, want: []uint64{7, 8}, seq: 6},
		{name: "settled head leaves the rest in place", queue: []queuedNotification{{seq: 7}, {seq: 8}}, want: []uint64{8}, seq: 7},
		{name: "last notification frees the queue", queue: []queuedNotification{{seq: 7}}, seq: 7},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			worker := &channelRetryWorker{queue: tc.queue}
			worker.take(tc.seq)

			got := make([]uint64, 0, len(worker.queue))
			for _, item := range worker.queue {
				got = append(got, item.seq)
			}
			if !slices.Equal(got, tc.want) || (len(tc.want) == 0 && worker.queue != nil) {
				t.Fatalf("expected the queue to hold %v and to be released once empty, got %v, queue %v", tc.want, got, worker.queue)
			}
		})
	}
}

func TestChannelRetryWorkerRetryDelay(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		base     time.Duration
		attempts int
		want     time.Duration
	}{
		{name: "disabled backoff", base: 0, want: 0},
		{name: "negative backoff", base: -time.Second, want: 0},
		{name: "before the first failure", base: channelRetryBase, want: channelRetryBase},
		{name: "after the first failure", base: channelRetryBase, attempts: 1, want: 2 * channelRetryBase},
		{name: "doubles with every failure", base: channelRetryBase, attempts: 4, want: 16 * channelRetryBase},
		{name: "capped at the maximum", base: channelRetryBase, attempts: channelRetryMaxShift, want: channelRetryMax},
		{name: "stays capped beyond the shift limit", base: channelRetryBase, attempts: channelRetryMaxShift + 3, want: channelRetryMax},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			worker := &channelRetryWorker{baseDelay: tc.base, attempts: tc.attempts}
			if got := worker.retryDelay(); got != tc.want {
				t.Fatalf("retryDelay() = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestWaitRetryContextSkipsWaitingWithoutDelay(t *testing.T) {
	t.Parallel()

	if !waitRetryContext(t.Context(), 0) {
		t.Fatal("expected a live context to proceed without a delay")
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if waitRetryContext(ctx, 0) || waitRetryContext(ctx, -time.Second) {
		t.Fatal("expected a canceled context to stop without a delay")
	}
}

func TestChannelRetryWorkerSendsTheCurrentHeadAfterTheSleep(t *testing.T) {
	t.Parallel()

	sender := &scriptedSender{calls: make(chan error, 1), name: "sleepy"}
	worker := newRetryWorker(sender, nil)
	worker.baseDelay = 400 * time.Millisecond
	launchRetryWorker(t, worker)

	worker.enqueue(Message{Title: "evicted-oldest"})
	time.Sleep(50 * time.Millisecond)
	for index := range channelQueueLimit + 5 {
		worker.enqueue(Message{Title: fmt.Sprintf("new-%d", index)})
	}

	if err := sender.awaitCall(t); err != nil {
		t.Fatalf("expected the current queue head to be delivered, got %v", err)
	}
	if got := sender.titles(); len(got) == 0 || got[0] != "new-5" {
		t.Fatalf("expected the head after the overflow to be sent first, got %q", got)
	}
}

func TestChannelRetryWorkerDropsExpiredNotifications(t *testing.T) {
	t.Parallel()

	sender := &scriptedSender{calls: make(chan error, 2), name: "expiring"}
	clock := &manualClock{}
	worker := newRetryWorker(sender, clock.now)
	worker.baseDelay = time.Millisecond
	worker.attempts = 6
	clock.set(retryBaseTime())
	worker.enqueue(Message{Title: "msg-0"})
	clock.set(retryBaseTime().Add(30 * time.Minute))
	worker.enqueue(Message{Title: "msg-1"})
	clock.set(retryBaseTime().Add(45 * time.Minute))
	worker.enqueue(Message{Title: "msg-2"})
	clock.set(retryBaseTime().Add(channelRetryLifetime + time.Minute))
	launchRetryWorker(t, worker)

	for range 2 {
		if err := sender.awaitCall(t); err != nil {
			t.Fatalf("expected the fresh notifications to be delivered, got %v", err)
		}
	}
	awaitIdleWorker(t, worker)
	if got := sender.titles(); !slices.Equal(got, []string{"msg-1", "msg-2"}) {
		t.Fatalf("expected only the fresh notifications to be delivered, got %q", got)
	}
}

func TestChannelRetryWorkerExpiresNotificationsAtTheLifetimeBoundary(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		age      time.Duration
		wantSent int
	}{
		{name: "one nanosecond before the lifetime", age: channelRetryLifetime - time.Nanosecond, wantSent: 1},
		{name: "at the lifetime", age: channelRetryLifetime},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			sender := &scriptedSender{calls: make(chan error, 1), name: "boundary"}
			clock := &manualClock{}
			worker := newRetryWorker(sender, clock.now)
			worker.baseDelay = time.Millisecond
			clock.set(retryBaseTime())
			worker.enqueue(Message{Title: "boundary"})
			clock.set(retryBaseTime().Add(tc.age))
			launchRetryWorker(t, worker)

			if tc.wantSent == 1 {
				if err := sender.awaitCall(t); err != nil {
					t.Fatalf("expected the notification to be delivered, got %v", err)
				}
			}
			awaitIdleWorker(t, worker)
			if got := len(sender.titles()); got != tc.wantSent {
				t.Fatalf("expected %d deliveries, got %q", tc.wantSent, sender.titles())
			}
		})
	}
}

func TestChannelRetryWorkerResetsBackoffWhenTheQueueExpires(t *testing.T) {
	t.Parallel()

	sender := &scriptedSender{name: "expired"}
	clock := &manualClock{}
	worker := newRetryWorker(sender, clock.now)
	worker.baseDelay = time.Millisecond
	clock.set(retryBaseTime())
	worker.enqueue(Message{Title: "stale"})
	worker.attempts = 6
	clock.set(retryBaseTime().Add(channelRetryLifetime + time.Second))
	launchRetryWorker(t, worker)
	awaitIdleWorker(t, worker)

	worker.mu.Lock()
	queue := worker.queue
	worker.mu.Unlock()
	if queue != nil || worker.retryDelay() != worker.baseDelay {
		t.Fatalf("expected an expired queue to reset its backoff, got queue %v and delay %s", queue, worker.retryDelay())
	}
	if got := sender.titles(); len(got) != 0 {
		t.Fatalf("expected the expired notification to be dropped without a send, got %q", got)
	}
}

func TestChannelRetryWorkerDropsANotificationRejectedOnRetry(t *testing.T) {
	t.Parallel()

	sender := &scriptedSender{
		calls: make(chan error, 3),
		errs:  []error{retryable(&statusError{code: http.StatusServiceUnavailable}), &statusError{code: http.StatusBadRequest}},
		name:  "rejecting",
	}
	worker := newRetryWorker(sender, nil)
	worker.baseDelay = time.Millisecond
	poison := "poison"
	worker.enqueue(Message{Title: poison})
	worker.enqueue(Message{Title: "next"})
	launchRetryWorker(t, worker)

	first := sender.awaitCall(t)
	second := sender.awaitCall(t)
	if !errors.Is(first, errRetryable) || errors.Is(second, errRetryable) {
		t.Fatalf("expected a transient failure followed by a rejection, got %v then %v", first, second)
	}
	if err := sender.awaitCall(t); err != nil {
		t.Fatalf("expected the next notification to be delivered, got %v", err)
	}
	awaitIdleWorker(t, worker)
	if got := sender.titles(); !slices.Equal(got, []string{poison, poison, "next"}) {
		t.Fatalf("expected the rejected notification to be dropped and the next one delivered, got %q", got)
	}
}

func TestChannelRetryWorkerResetsBackoffAfterARejection(t *testing.T) {
	t.Parallel()

	sender := &scriptedSender{
		calls: make(chan error, 2),
		errs:  []error{retryable(&statusError{code: http.StatusServiceUnavailable}), &statusError{code: http.StatusForbidden}},
		name:  "blocking",
	}
	worker := newRetryWorker(sender, nil)
	worker.baseDelay = time.Millisecond
	worker.enqueue(Message{Title: "blocker"})
	launchRetryWorker(t, worker)

	if first, second := sender.awaitCall(t), sender.awaitCall(t); !errors.Is(first, errRetryable) || errors.Is(second, errRetryable) {
		t.Fatalf("expected a transient failure followed by a rejection, got %v then %v", first, second)
	}
	awaitIdleWorker(t, worker)
	if got := worker.retryDelay(); got != worker.baseDelay {
		t.Fatalf("expected the backoff to reset after a rejection, got %s", got)
	}
}

func TestDispatcherWorkersFollowTheDispatcherClock(t *testing.T) {
	t.Parallel()

	healthy := &toggleSender{name: "clocked-peer"}
	clocked := &fakeSender{name: "clocked", err: retryable(errSenderDown)}
	d := NewDispatcher(Routing{}, healthy, clocked)
	d.EnableRetries()
	clock := &manualClock{}
	clock.set(retryBaseTime())
	d.now = clock.now

	if err := d.Send(t.Context(), Message{Category: CategoryAudit, Title: "stamped"}); err != nil {
		t.Fatalf("expected the healthy peer to deliver, got %v", err)
	}
	item, ok := d.retries.workers["clocked"].peek()
	if !ok || !item.queuedAt.Equal(retryBaseTime()) {
		t.Fatalf("expected the queued notification to carry the dispatcher's time, got %v, %v", item.queuedAt, ok)
	}
}
