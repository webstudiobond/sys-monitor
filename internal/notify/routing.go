package notify

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"
)

type escalationTracker struct {
	events map[Category][]time.Time
	mu     sync.Mutex
}

func (t *escalationTracker) shouldEscalate(category Category, esc *Escalation, now time.Time) bool {
	if esc == nil || esc.After < 2 || esc.Window <= 0 || len(esc.Channels) == 0 {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()

	active := pruneWindow(t.events[category], esc.Window, now)
	if t.events != nil {
		t.events[category] = active
	}
	return len(active)+1 >= esc.After
}

func (t *escalationTracker) recordDelivered(category Category, esc *Escalation, now time.Time) {
	if esc == nil || esc.After < 2 || esc.Window <= 0 || len(esc.Channels) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.events == nil {
		t.events = make(map[Category][]time.Time)
	}
	active := pruneWindow(t.events[category], esc.Window, now)
	active = append(active, now)
	if len(active) > esc.After {
		active = slices.Clone(active[len(active)-esc.After:])
	}
	t.events[category] = active
}

func pruneWindow(events []time.Time, window time.Duration, now time.Time) []time.Time {
	kept := events[:0]
	for _, ts := range events {
		elapsed := now.Sub(ts)
		if elapsed >= 0 && elapsed < window {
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

	targets := slices.Clone(route.Channels)
	if d.escalation.shouldEscalate(msg.Category, route.Escalate, d.now()) {
		targets = appendUniqueChannels(targets, route.Escalate.Channels)
	}

	delivered, failed := d.sendPrimary(ctx, msg, route, targets)
	if len(delivered) > 0 {
		d.escalation.recordDelivered(msg.Category, route.Escalate, d.now())
		d.handlePartialFailure(msg, delivered, failed)
		return nil
	}

	if len(route.Fallback) == 0 || ctx.Err() != nil {
		return joinChannelErrors(failed)
	}

	slog.Warn("primary notification channels failed, trying fallback",
		"category", msg.Category,
		"failed", channelErrorNames(failed),
		"fallback", route.Fallback,
	)
	fbDelivered, fbFailed := d.sendBatch(ctx, msg, route.Fallback)
	if len(fbDelivered) > 0 {
		d.escalation.recordDelivered(msg.Category, route.Escalate, d.now())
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
