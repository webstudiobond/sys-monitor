package notify

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDispatcherSendAllDeliversToEveryChannel(t *testing.T) {
	t.Parallel()

	first := &fakeSender{name: "ch-one"}
	second := &fakeSender{name: "ch-two"}

	if err := NewDispatcher(Routing{}, first, second).SendAll(t.Context(), Message{Title: "T", Body: "b"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	for _, sender := range []*fakeSender{first, second} {
		got := sender.messages()
		if len(got) != 1 || got[0].Title != "T" || got[0].Body != "b" {
			t.Fatalf("expected %s to receive the message once, got %+v", sender.name, got)
		}
	}
}

func TestDispatcherSendAllReportsAnyChannelFailure(t *testing.T) {
	t.Parallel()

	broken := &fakeSender{name: "broken", err: errSenderDown}
	alive := &fakeSender{name: "alive"}

	err := NewDispatcher(Routing{}, alive, broken).SendAll(t.Context(), Message{Title: "T", Body: "b"})
	if err == nil || !strings.Contains(err.Error(), "broken") || !errors.Is(err, errSenderDown) {
		t.Fatalf("expected the failing channel to be named, got %v", err)
	}
	if got := len(alive.messages()); got != 1 {
		t.Fatalf("expected the healthy channel to receive the message, got %d", got)
	}
}

func TestDispatcherRejectsMissingSenders(t *testing.T) {
	t.Parallel()

	if err := NewDispatcher(Routing{}).Send(t.Context(), Message{Title: "T", Body: "b"}); !errors.Is(err, errNoSenders) {
		t.Fatalf("expected errNoSenders from Send, got %v", err)
	}
	if err := NewDispatcher(Routing{}).SendAll(t.Context(), Message{Title: "T", Body: "b"}); !errors.Is(err, errNoSenders) {
		t.Fatalf("expected errNoSenders from SendAll, got %v", err)
	}
}

func TestNewDispatcherDropsNilSendersAndDeduplicatesNames(t *testing.T) {
	t.Parallel()

	first := &fakeSender{name: "alpha"}
	second := &fakeSender{name: "omega"}

	if got := NewDispatcher(Routing{}, nil, first, nil, second, nil).Names(); !slices.Equal(got, []string{"alpha", "omega"}) {
		t.Fatalf("expected the real channels only, got %q", got)
	}
}

func TestDispatcherEnableRetriesSkipsEmptyAndRepeatedCalls(t *testing.T) {
	t.Parallel()

	empty := NewDispatcher(Routing{})
	empty.EnableRetries()
	if empty.retries != nil {
		t.Fatal("expected no retry pool for a dispatcher without channels")
	}

	dispatcher := NewDispatcher(Routing{}, &fakeSender{name: "ch-retries"})
	dispatcher.EnableRetries()
	pool := dispatcher.retries
	dispatcher.EnableRetries()
	if pool == nil || dispatcher.retries != pool {
		t.Fatal("expected repeated EnableRetries to keep the existing pool")
	}
}

func TestDispatcherRunRetriesReturnsAtOnceWithoutPool(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	NewDispatcher(Routing{}, &fakeSender{name: "ch-plain"}).RunRetries(ctx)
	if ctx.Err() != nil {
		t.Fatalf("expected RunRetries to return at once without a retry pool, got %v", ctx.Err())
	}
}
