package notify

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"
)

var errEmptyRoute = errors.New("notification route configures no channels")

type inflightEvent struct {
	at time.Time
	id uint64
}

type escalationState struct {
	committed []time.Time
	inflight  []inflightEvent
}

type escalationTracker struct {
	states map[Category]*escalationState
	mu     sync.Mutex
	nextID uint64
}

func escalationEnabled(esc *Escalation) bool {
	return esc != nil && esc.After >= 2 && esc.Window > 0 && len(esc.Channels) > 0
}

func (t *escalationTracker) acquire(category Category, esc *Escalation, now time.Time) (escalate bool, ticket uint64) {
	if !escalationEnabled(esc) {
		return false, 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()

	state := t.stateFor(category)
	anchor := latestTime(now, state.committed, state.inflight)
	state.committed = pruneTimes(state.committed, esc.Window, anchor)

	t.nextID++
	id := t.nextID
	state.inflight = append(state.inflight, inflightEvent{at: now, id: id})

	activeInflight := 0
	for _, item := range state.inflight {
		if anchor.Sub(item.at) < esc.Window {
			activeInflight++
		}
	}
	return len(state.committed)+activeInflight >= esc.After, id
}

func (t *escalationTracker) release(category Category, esc *Escalation, id uint64, delivered bool) {
	if id == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()

	state := t.states[category]
	idx := slices.IndexFunc(state.inflight, func(item inflightEvent) bool { return item.id == id })
	at := state.inflight[idx].at
	state.inflight = slices.Delete(state.inflight, idx, idx+1)
	if !delivered {
		return
	}
	anchor := latestTime(at, state.committed, state.inflight)
	active := pruneTimes(state.committed, esc.Window, anchor)
	if anchor.Sub(at) < esc.Window {
		active = append(active, at)
		slices.SortFunc(active, time.Time.Compare)
	}
	if len(active) > esc.After {
		active = slices.Clone(active[len(active)-esc.After:])
	}
	state.committed = active
}

func (t *escalationTracker) stateFor(category Category) *escalationState {
	if t.states == nil {
		t.states = make(map[Category]*escalationState)
	}
	state := t.states[category]
	if state == nil {
		state = &escalationState{}
		t.states[category] = state
	}
	return state
}

func latestTime(base time.Time, committed []time.Time, inflight []inflightEvent) time.Time {
	latest := base
	for _, ts := range committed {
		if ts.After(latest) {
			latest = ts
		}
	}
	for _, item := range inflight {
		if item.at.After(latest) {
			latest = item.at
		}
	}
	return latest
}

func pruneTimes(events []time.Time, window time.Duration, anchor time.Time) []time.Time {
	kept := events[:0]
	for _, ts := range events {
		if anchor.Sub(ts) < window {
			kept = append(kept, ts)
		}
	}
	return kept
}

// Send delivers the message according to configured routing, escalation, and fallback rules. A
// context with a deadline keeps half of the remaining time for the fallback channels, and once the
// context has ended no fallback is tried any more.
func (d *Dispatcher) Send(ctx context.Context, msg Message) error {
	if len(d.order) == 0 {
		return errNoSenders
	}
	msg = ensureMessageID(msg)

	route := d.resolveRoute(msg.Category)
	if route == nil {
		return d.deliverTargets(ctx, msg, d.order)
	}
	if len(route.Channels) == 0 && len(route.Fallback) == 0 {
		return errEmptyRoute
	}

	now := d.now()
	escalate, ticket := d.escalation.acquire(msg.Category, route.Escalate, now)
	committed := false
	defer func() {
		d.escalation.release(msg.Category, route.Escalate, ticket, committed)
	}()

	targets := slices.Clone(route.Channels)
	if escalate {
		targets = appendUniqueChannels(targets, route.Escalate.Channels)
	}

	delivered, failed := d.sendPrimary(ctx, msg, route, targets)
	if len(delivered) > 0 {
		committed = true
		d.handlePartialFailure(msg, delivered, failed)
		return nil
	}

	if len(route.Fallback) == 0 || ctx.Err() != nil {
		if len(failed) == 0 {
			return fmt.Errorf("notification delivery aborted: %w", ctx.Err())
		}
		return joinChannelErrors(failed)
	}

	if len(failed) > 0 {
		slog.Warn("primary notification channels failed, trying fallback",
			"category", msg.Category,
			"failed", channelErrorNames(failed),
			"fallback", route.Fallback,
		)
	}
	fbDelivered, fbFailed := d.sendBatch(ctx, msg, route.Fallback)
	if len(fbDelivered) > 0 {
		committed = true
		d.handlePartialFailure(msg, fbDelivered, fbFailed)
		return nil
	}
	return joinChannelErrors(slices.Concat(failed, fbFailed))
}

func (d *Dispatcher) sendPrimary(ctx context.Context, msg Message, route *Route, targets []string) (delivered []string, failed []ChannelError) {
	budget, ok := primaryBudget(ctx, len(route.Fallback) > 0)
	if !ok {
		return d.sendBatch(ctx, msg, targets)
	}
	primary, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	return d.sendBatch(primary, msg, targets)
}

func primaryBudget(ctx context.Context, fallback bool) (time.Duration, bool) {
	if !fallback {
		return 0, false
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return 0, false
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return 0, false
	}
	return min(sendTimeout, remaining/2), true
}

func (d *Dispatcher) deliverTargets(ctx context.Context, msg Message, targets []string) error {
	delivered, failed := d.sendBatch(ctx, msg, targets)
	if len(delivered) > 0 {
		d.handlePartialFailure(msg, delivered, failed)
		return nil
	}
	return joinChannelErrors(failed)
}

func (d *Dispatcher) handlePartialFailure(msg Message, delivered []string, failed []ChannelError) {
	if len(failed) == 0 {
		return
	}
	transient := make([]ChannelError, 0, len(failed))
	for _, item := range failed {
		if errors.Is(item.Err, errRetryable) {
			transient = append(transient, item)
		}
	}
	slog.Warn("notification partially delivered",
		"category", msg.Category,
		"delivered", delivered,
		"failed", channelErrorNames(failed),
		"retry", channelErrorNames(transient),
		"error", joinChannelErrors(failed),
	)
	if d.retries == nil {
		return
	}
	for _, item := range transient {
		d.retries.enqueue(item.Channel, msg)
	}
}

func (d *Dispatcher) resolveRoute(category Category) *Route {
	if route := d.routing.ByCategory[category]; route != nil {
		return route
	}
	return d.routing.Default
}

func appendUniqueChannels(base, extra []string) []string {
	for _, name := range extra {
		if !slices.Contains(base, name) {
			base = append(base, name)
		}
	}
	return base
}

func channelErrorNames(failed []ChannelError) []string {
	names := make([]string, len(failed))
	for i, item := range failed {
		names[i] = item.Channel
	}
	return names
}
