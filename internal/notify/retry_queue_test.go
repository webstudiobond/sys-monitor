package notify

import (
	"context"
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
	flaky := &toggleSender{name: "flaky", err: errSenderDown}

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
	worker := &channelRetryWorker{
		sender:    sender,
		wake:      make(chan struct{}, 1),
		baseDelay: time.Hour,
	}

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
	pool := newRetryPool(map[string]Sender{sender.name: sender}, []string{sender.name})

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
