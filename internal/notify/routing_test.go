package notify

import (
	"context"
	"errors"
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

func TestEscalationTrackerKeepsTheLatestDeliveries(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, time.March, 4, 12, 0, 0, 0, time.UTC)
	esc := &Escalation{After: 2, Window: 10 * time.Minute, Channels: []string{"on-call"}}
	tracker := &escalationTracker{}

	for offset := range 4 {
		tracker.recordDelivered(CategoryLoad, esc, base.Add(time.Duration(offset)*time.Minute))
	}

	events := tracker.events[CategoryLoad]
	if len(events) != esc.After || !events[0].Equal(base.Add(2*time.Minute)) || !events[1].Equal(base.Add(3*time.Minute)) {
		t.Fatalf("expected only the latest %d deliveries to be remembered, got %v", esc.After, events)
	}
}
