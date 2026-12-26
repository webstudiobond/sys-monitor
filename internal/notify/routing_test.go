package notify

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type toggleSender struct {
	err  error
	name string
	got  []Message
	mu   sync.Mutex
}

func (s *toggleSender) Name() string {
	return s.name
}

func (s *toggleSender) Send(_ context.Context, msg Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.err != nil {
		return s.err
	}
	s.got = append(s.got, msg)
	return nil
}

func (s *toggleSender) setError(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.err = err
}

func (s *toggleSender) messages() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]Message(nil), s.got...)
}

func TestDispatcherRoutesByCategoryAndDefault(t *testing.T) {
	t.Parallel()

	ntfySSH := &toggleSender{name: "ntfy-ssh"}
	ntfyLoad := &toggleSender{name: "ntfy-load"}
	tg := &toggleSender{name: "tg"}

	routing := Routing{
		Default: &Route{Channels: []string{"ntfy-load"}},
		ByCategory: map[Category]*Route{
			CategoryAudit: {Channels: []string{"ntfy-ssh"}},
		},
	}
	d := NewDispatcher(routing, ntfySSH, ntfyLoad, tg)

	if err := d.Send(t.Context(), Message{Category: CategoryAudit, Title: "ssh"}); err != nil {
		t.Fatalf("send audit: %v", err)
	}
	if err := d.Send(t.Context(), Message{Category: CategoryLoad, Title: "load"}); err != nil {
		t.Fatalf("send load: %v", err)
	}
	if err := d.Send(t.Context(), Message{Category: CategoryHealthcheck, Title: "hc"}); err != nil {
		t.Fatalf("send healthcheck via default: %v", err)
	}

	if len(ntfySSH.messages()) != 1 || len(ntfyLoad.messages()) != 2 || len(tg.messages()) != 0 {
		t.Fatalf("unexpected routed counts ssh=%d load=%d tg=%d", len(ntfySSH.messages()), len(ntfyLoad.messages()), len(tg.messages()))
	}
}

func TestDispatcherEscalatesAfterWindowThreshold(t *testing.T) {
	t.Parallel()

	primary := &toggleSender{name: "primary"}
	escalate := &toggleSender{name: "escalate"}
	now := time.Date(2026, time.March, 4, 12, 0, 0, 0, time.UTC)

	routing := Routing{
		Default: &Route{
			Channels: []string{"primary"},
			Escalate: &Escalation{After: 2, Window: 10 * time.Minute, Channels: []string{"escalate"}},
		},
	}
	d := NewDispatcher(routing, primary, escalate)
	d.now = func() time.Time { return now }

	primary.setError(errSenderDown)
	if err := d.Send(t.Context(), Message{Category: CategoryLoad, Title: "failed"}); !errors.Is(err, errSenderDown) {
		t.Fatalf("expected failed first delivery error, got %v", err)
	}

	primary.setError(nil)
	if err := d.Send(t.Context(), Message{Category: CategoryLoad, Title: "alert-one"}); err != nil {
		t.Fatalf("unexpected error on first real delivery: %v", err)
	}
	if len(escalate.messages()) != 0 {
		t.Fatalf("expected failed attempts not to trigger escalation on first success, got %d", len(escalate.messages()))
	}

	now = now.Add(2 * time.Minute)
	if err := d.Send(t.Context(), Message{Category: CategoryLoad, Title: "alert-two"}); err != nil {
		t.Fatalf("unexpected error on escalated delivery: %v", err)
	}
	if len(primary.messages()) != 2 || len(escalate.messages()) != 1 || escalate.messages()[0].Title != "alert-two" {
		t.Fatalf("expected second alert in window to escalate, primary=%d escalate=%d", len(primary.messages()), len(escalate.messages()))
	}

	now = now.Add(11 * time.Minute)
	if err := d.Send(t.Context(), Message{Category: CategoryLoad, Title: "after-window"}); err != nil {
		t.Fatalf("unexpected error after window: %v", err)
	}
	if len(primary.messages()) != 3 || len(escalate.messages()) != 1 {
		t.Fatalf("expected escalation to reset after window, primary=%d escalate=%d", len(primary.messages()), len(escalate.messages()))
	}
}

func TestDispatcherFallbackTriggersOnlyWhenAllPrimaryFail(t *testing.T) {
	t.Parallel()

	p1 := &toggleSender{name: "p1"}
	p2 := &toggleSender{name: "p2"}
	fb := &toggleSender{name: "fb"}

	routing := Routing{
		Default: &Route{
			Channels: []string{"p1", "p2"},
			Fallback: []string{"fb"},
		},
	}
	d := NewDispatcher(routing, p1, p2, fb)

	p2.setError(errSenderDown)
	if err := d.Send(t.Context(), Message{Category: CategoryAudit, Title: "partial"}); err != nil {
		t.Fatalf("expected partial success not to return error, got %v", err)
	}
	if len(p1.messages()) != 1 || len(fb.messages()) != 0 {
		t.Fatalf("expected fallback to stay silent on partial primary delivery, p1=%d fb=%d", len(p1.messages()), len(fb.messages()))
	}

	p1.setError(errSenderDown)
	if err := d.Send(t.Context(), Message{Category: CategoryAudit, Title: "fallback"}); err != nil {
		t.Fatalf("expected fallback to succeed when all primaries fail, got %v", err)
	}
	if len(fb.messages()) != 1 || fb.messages()[0].Title != "fallback" {
		t.Fatalf("expected fallback channel to deliver message, got %+v", fb.messages())
	}

	fb.setError(errors.New("telegram blocked"))
	err := d.Send(t.Context(), Message{Category: CategoryAudit, Title: "total-outage"})
	if err == nil || !strings.Contains(err.Error(), "p1:") || !strings.Contains(err.Error(), "fb:") {
		t.Fatalf("expected primary and fallback errors when all fail, got %v", err)
	}
}

func TestPrimaryBudgetKeepsHalfOfADeadlineForTheFallback(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		want     time.Duration
		ahead    time.Duration
		fallback bool
		budgeted bool
	}{
		{
			name:     "fallback keeps half of the deadline",
			want:     50 * time.Second,
			ahead:    100 * time.Second,
			fallback: true,
			budgeted: true,
		},
		{
			name:     "fallback budget is capped by the send timeout",
			want:     sendTimeout,
			ahead:    10 * time.Minute,
			fallback: true,
			budgeted: true,
		},
		{name: "fallback without a deadline", fallback: true},
		{name: "fallback after the deadline passed", ahead: -time.Second, fallback: true},
		{name: "no fallback under a deadline", ahead: 3 * time.Minute},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			if tc.ahead != 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithDeadline(t.Context(), time.Now().Add(tc.ahead))
				t.Cleanup(cancel)
			}

			budget, ok := primaryBudget(ctx, tc.fallback)
			if ok != tc.budgeted {
				t.Fatalf("expected a budget to exist=%t, got %t (%v)", tc.budgeted, ok, budget)
			}
			if !ok {
				return
			}
			if budget > tc.want || budget < tc.want-time.Second {
				t.Fatalf("expected a budget of about %v, got %v", tc.want, budget)
			}
		})
	}
}

func TestDispatcherLeavesTheFallbackItsShareOfADeadline(t *testing.T) {
	t.Parallel()

	remaining := make(chan time.Duration, 1)
	stalled := &contextSender{name: "stalled", onSend: func(ctx context.Context) error {
		remaining <- deadlineIn(ctx)
		<-ctx.Done()
		return ctx.Err()
	}}
	spare := &contextSender{name: "spare", onSend: func(ctx context.Context) error {
		return ctx.Err()
	}}
	routing := Routing{Default: &Route{Channels: []string{"stalled"}, Fallback: []string{"spare"}}}
	d := NewDispatcher(routing, stalled, spare)

	ctx, cancel := context.WithTimeout(t.Context(), 400*time.Millisecond)
	defer cancel()
	if err := d.Send(ctx, Message{Category: CategoryAudit, Title: "blackholed"}); err != nil {
		t.Fatalf("expected the fallback to deliver inside the deadline, got %v", err)
	}
	if got := <-remaining; got > 200*time.Millisecond || got < 100*time.Millisecond {
		t.Fatalf("expected the stalled primary to be cut off at half of the deadline, got %v left", got)
	}
}

func TestDispatcherSkipsTheFallbackForAnAlreadyEndedContext(t *testing.T) {
	t.Parallel()

	direct := &toggleSender{name: "direct", err: errSenderDown}
	relief := &toggleSender{name: "relief"}
	routing := Routing{Default: &Route{Channels: []string{"direct"}, Fallback: []string{"relief"}}}
	d := NewDispatcher(routing, direct, relief)

	err := d.Send(canceledContext(t), Message{Category: CategoryAudit, Title: "ended"})
	if !errors.Is(err, errSenderDown) || !strings.Contains(err.Error(), "direct:") {
		t.Fatalf("expected the primary failure to be reported, got %v", err)
	}
	if len(relief.messages()) != 0 {
		t.Fatalf("expected no fallback attempt for an ended context, got %+v", relief.messages())
	}
}

func TestDispatcherSkipsTheFallbackWhenTheCallerContextEndsMidSend(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	hung := &contextSender{name: "hung", onSend: func(sendCtx context.Context) error {
		cancel()
		<-sendCtx.Done()
		return sendCtx.Err()
	}}
	backup := &toggleSender{name: "backup"}
	routing := Routing{Default: &Route{Channels: []string{"hung"}, Fallback: []string{"backup"}}}
	d := NewDispatcher(routing, hung, backup)

	err := d.Send(ctx, Message{Category: CategoryAudit, Title: "shutdown"})
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "hung:") {
		t.Fatalf("expected the stalled primary to be reported, got %v", err)
	}
	if len(backup.messages()) != 0 {
		t.Fatalf("expected no fallback attempt once the caller context ended, got %+v", backup.messages())
	}
}

func TestDispatcherRejectsUnknownConfiguredTarget(t *testing.T) {
	t.Parallel()

	alive := &fakeSender{name: "alive"}
	d := NewDispatcher(Routing{Default: &Route{Channels: []string{"ghost"}}}, alive)

	err := d.Send(t.Context(), Message{Category: CategoryAudit, Title: "t"})
	if err == nil || !strings.Contains(err.Error(), `unknown channel "ghost"`) {
		t.Fatalf("expected unknown channel error, got %v", err)
	}
}

func TestDispatcherSendReportsFailureWithoutRouting(t *testing.T) {
	t.Parallel()

	unrouted := &fakeSender{name: "unrouted", err: errSenderDown}
	err := NewDispatcher(Routing{}, unrouted).Send(t.Context(), Message{Title: "T", Body: "b"})
	if err == nil || !strings.Contains(err.Error(), "unrouted") || !errors.Is(err, errSenderDown) {
		t.Fatalf("expected the failing channel to be named, got %v", err)
	}
}

func TestDispatcherQueuesOnlyTransientFailures(t *testing.T) {
	t.Parallel()

	flakyURL := &url.Error{Op: "Put", URL: "https://telegram.example.org/bot" + fakeBotToken + "/sendMessage", Err: errConnectionReset}
	tests := []struct {
		err    error
		name   string
		queued bool
	}{
		{name: "server error", err: retryable(&statusError{code: http.StatusServiceUnavailable}), queued: true},
		{name: "network failure", err: retryable(errConnectionReset), queued: true},
		{name: "redacted network failure", err: redact(fakeBotToken, retryable(flakyURL)), queued: true},
		{name: "expired send budget", err: retryCanceled(expiredContext(t)), queued: true},
		{name: "client error", err: &statusError{code: http.StatusBadRequest}},
		{name: "rejected message", err: fmt.Errorf("telegram api rejected message: %s", "Bad Request: chat not found")},
		{name: "undecodable reply", err: fmt.Errorf("decode telegram response: %w", errors.New("unexpected end of JSON input"))},
		{name: "canceled send", err: retryCanceled(canceledContext(t))},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			healthy := &toggleSender{name: "delivering"}
			failing := &fakeSender{name: "failing", err: tc.err}
			d := NewDispatcher(Routing{}, healthy, failing)
			d.EnableRetries()

			if err := d.Send(t.Context(), Message{Category: CategoryAudit, Title: "queued-or-not"}); err != nil {
				t.Fatalf("expected the healthy peer to deliver, got %v", err)
			}
			if _, queued := d.retries.workers["failing"].peek(); queued != tc.queued {
				t.Fatalf("expected queued=%t for %v, got %t", tc.queued, tc.err, queued)
			}
		})
	}
}

func TestDispatcherKeepsShutdownCancellationsOutOfTheQueue(t *testing.T) {
	t.Parallel()

	healthy := &toggleSender{name: "up"}
	aborting := &failingTransport{err: context.Canceled}
	tg := newTelegram(&http.Client{Transport: aborting}, "tg", "https://telegram.example.org", fakeBotToken, "-100123")
	d := NewDispatcher(Routing{}, healthy, tg)
	d.EnableRetries()

	if err := d.Send(canceledContext(t), Message{Category: CategoryAudit, Title: "shutdown"}); err != nil {
		t.Fatalf("expected the healthy peer to deliver, got %v", err)
	}
	if aborting.calls != 1 {
		t.Fatalf("expected one aborted request, got %d", aborting.calls)
	}
	if _, queued := d.retries.workers["tg"].peek(); queued {
		t.Fatal("expected a canceled send to stay out of the retry queue")
	}
}

func TestEscalationTrackerKeepsTheLatestDeliveries(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, time.March, 4, 12, 0, 0, 0, time.UTC)
	esc := &Escalation{After: 2, Window: 10 * time.Minute, Channels: []string{"on-call"}}
	tracker := &escalationTracker{}

	for offset := range 4 {
		_, ticket := tracker.acquire(CategoryLoad, esc, base.Add(time.Duration(offset)*time.Minute))
		tracker.release(CategoryLoad, esc, ticket, true)
	}

	events := tracker.states[CategoryLoad].committed
	if len(events) != esc.After || !events[0].Equal(base.Add(2*time.Minute)) || !events[1].Equal(base.Add(3*time.Minute)) {
		t.Fatalf("expected only the latest %d deliveries to be remembered, got %v", esc.After, events)
	}
}

func TestDispatcherEscalatesConcurrentAlertsAndOutOfOrderCompletion(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, time.March, 4, 12, 0, 0, 0, time.UTC)
	esc := &Escalation{After: 2, Window: 10 * time.Minute, Channels: []string{"on-call"}}
	tracker := &escalationTracker{}

	staleEsc, staleTicket := tracker.acquire(CategoryStorage, esc, base.Add(-15*time.Minute))
	if staleEsc {
		t.Fatal("expected stale first event not to escalate")
	}
	firstEsc, firstTicket := tracker.acquire(CategoryStorage, esc, base)
	if firstEsc {
		t.Fatal("expected first active event not to escalate alongside stale inflight event")
	}
	secondEsc, secondTicket := tracker.acquire(CategoryStorage, esc, base.Add(time.Second))
	if !secondEsc {
		t.Fatal("expected second concurrent active event to escalate while first is in flight")
	}

	tracker.release(CategoryStorage, esc, firstTicket, true)
	tracker.release(CategoryStorage, esc, secondTicket, false)

	lateStaleEsc, lateStaleTicket := tracker.acquire(CategoryStorage, esc, base.Add(-12*time.Minute))
	if lateStaleEsc {
		t.Fatal("expected stale event not to escalate against a single active delivery")
	}
	tracker.release(CategoryStorage, esc, lateStaleTicket, false)

	thirdEsc, thirdTicket := tracker.acquire(CategoryStorage, esc, base.Add(2*time.Second))
	if !thirdEsc {
		t.Fatal("expected third active event to escalate against committed active delivery")
	}
	tracker.release(CategoryStorage, esc, thirdTicket, true)

	middleEsc, middleTicket := tracker.acquire(CategoryStorage, esc, base.Add(time.Second))
	if !middleEsc {
		t.Fatal("expected out-of-order active event inside window to escalate")
	}
	tracker.release(CategoryStorage, esc, middleTicket, true)
	tracker.release(CategoryStorage, esc, staleTicket, true)

	committed := tracker.states[CategoryStorage].committed
	if len(committed) != 2 || !committed[0].Equal(base.Add(time.Second)) || !committed[1].Equal(base.Add(2*time.Second)) {
		t.Fatalf("expected out-of-order completion to keep the latest two active timestamps sorted, got %v", committed)
	}
}

func TestDispatcherHandlesEmptyAndFallbackOnlyRoutes(t *testing.T) {
	t.Parallel()

	fb := &toggleSender{name: "fb"}
	empty := NewDispatcher(Routing{Default: &Route{}}, fb)
	if err := empty.Send(t.Context(), Message{Category: CategoryAudit, Title: "empty"}); !errors.Is(err, errEmptyRoute) {
		t.Fatalf("expected errEmptyRoute for empty route, got %v", err)
	}

	fallbackOnly := NewDispatcher(Routing{Default: &Route{Fallback: []string{"fb"}}}, fb)
	if err := fallbackOnly.Send(canceledContext(t), Message{Category: CategoryAudit, Title: "ended"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled for fallback-only route with canceled context, got %v", err)
	}
	if err := fallbackOnly.Send(t.Context(), Message{Category: CategoryAudit, Title: "recovered"}); err != nil {
		t.Fatalf("expected fallback-only route to deliver, got %v", err)
	}
	if got := fb.messages(); len(got) != 1 || got[0].Title != "recovered" {
		t.Fatalf("expected fallback delivery, got %+v", got)
	}
}
