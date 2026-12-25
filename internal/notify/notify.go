// Package notify delivers alert messages to the configured notification channels.
package notify

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"
)

// SendSlice is how long a caller that has to keep its own loop responsive may let one delivery
// take. A context bounded by it keeps the loop inside the watchdog budget of the daemon, and the
// dispatcher leaves the fallback channels their share of that time.
const SendSlice = 45 * time.Second

const sendTimeout = 60 * time.Second

var (
	errNoSenders = errors.New("no notification channels are configured")
	marshalJSON  = json.Marshal
)

// Category classifies an alert so routing rules can select channels per event kind.
type Category string

// Alert categories used to select routing rules per event kind.
const (
	CategoryAudit       Category = "audit"
	CategoryLoad        Category = "load"
	CategoryDisk        Category = "disk"
	CategoryUnits       Category = "units"
	CategoryOOM         Category = "oom"
	CategoryStorage     Category = "storage"
	CategoryReboot      Category = "reboot"
	CategoryNTP         Category = "ntp"
	CategoryHealthcheck Category = "healthcheck"
)

// Message is an alert built from a category, optional correlation ID, short title, and plain text body.
type Message struct {
	Category Category
	ID       string
	Title    string
	Body     string
}

// ChannelError associates a delivery failure with the channel that returned it.
type ChannelError struct {
	Err     error
	Channel string
}

// Error formats the failing channel name together with its underlying cause.
func (e ChannelError) Error() string {
	return e.Channel + ": " + e.Err.Error()
}

// Unwrap exposes the underlying channel error for errors.Is and errors.As.
func (e ChannelError) Unwrap() error {
	return e.Err
}

// Escalation defines additional channels added when alerts repeat within a time window.
type Escalation struct {
	Channels []string
	Window   time.Duration
	After    int
}

// Route configures primary, escalated, and fallback channels for an alert category.
type Route struct {
	Escalate *Escalation
	Channels []string
	Fallback []string
}

// Routing defines default and per-category message delivery policies.
type Routing struct {
	Default    *Route
	ByCategory map[Category]*Route
}

// Notifier delivers a message to the outside world; callers that only need delivery stay decoupled
// from the number and kind of channels behind it.
type Notifier interface {
	Send(ctx context.Context, msg Message) error
}

// Sender delivers a message through one notification channel and names it in error reports.
type Sender interface {
	Notifier
	Name() string
}

// Dispatcher routes messages across configured channels with optional escalation, fallback, and
// non-blocking per-channel retries of the transient failures of a partial delivery.
type Dispatcher struct {
	senders    map[string]Sender
	now        func() time.Time
	retries    *retryPool
	routing    Routing
	escalation escalationTracker
	order      []string
}

// NewDispatcher returns a dispatcher for the given routing rules and senders, dropping nil entries.
func NewDispatcher(routing Routing, senders ...Sender) *Dispatcher {
	byName := make(map[string]Sender, len(senders))
	order := make([]string, 0, len(senders))
	for _, sender := range senders {
		if sender == nil {
			continue
		}
		name := sender.Name()
		if _, exists := byName[name]; !exists {
			order = append(order, name)
		}
		byName[name] = sender
	}
	return &Dispatcher{
		senders: byName,
		now:     time.Now,
		routing: cloneRouting(routing),
		order:   order,
	}
}

// Names lists the channels the dispatcher delivers to in registration order.
func (d *Dispatcher) Names() []string {
	return slices.Clone(d.order)
}

// EnableRetries activates per-channel background retries for the transient failures of a partial
// delivery. A queued message is retried with backoff until the channel recovers, and dropped once
// it is an hour old or the channel rejects it for good.
func (d *Dispatcher) EnableRetries() {
	if len(d.order) == 0 || d.retries != nil {
		return
	}
	d.retries = newRetryPool(d.senders, d.order, d.currentTime)
}

func (d *Dispatcher) currentTime() time.Time {
	return d.now()
}

// RunRetries processes queued per-channel retries until ctx is canceled and all workers exit.
func (d *Dispatcher) RunRetries(ctx context.Context) {
	if d.retries == nil {
		return
	}
	d.retries.run(ctx)
}

// SendAll delivers the message synchronously to every configured channel and returns joined errors
// if any channel fails.
func (d *Dispatcher) SendAll(ctx context.Context, msg Message) error {
	if len(d.order) == 0 {
		return errNoSenders
	}
	msg = ensureMessageID(msg)
	_, failed := d.sendBatch(ctx, msg, d.order)
	return joinChannelErrors(failed)
}

func ensureMessageID(msg Message) Message {
	if msg.ID == "" {
		msg.ID = rand.Text()
	}
	return msg
}

func (d *Dispatcher) sendBatch(ctx context.Context, msg Message, targets []string) (delivered []string, failed []ChannelError) {
	outcomes := make([]ChannelError, len(targets))
	var wg sync.WaitGroup
	for i, name := range targets {
		wg.Go(func() {
			sender, ok := d.senders[name]
			if !ok {
				outcomes[i] = ChannelError{Channel: name, Err: fmt.Errorf("unknown channel %q", name)}
				return
			}
			sendCtx, cancel := context.WithTimeout(ctx, sendTimeout)
			defer cancel()

			if err := sender.Send(sendCtx, msg); err != nil {
				outcomes[i] = ChannelError{Channel: name, Err: err}
			}
		})
	}
	wg.Wait()

	for i, name := range targets {
		if outcomes[i].Err != nil {
			failed = append(failed, outcomes[i])
			continue
		}
		delivered = append(delivered, name)
	}
	return delivered, failed
}

func joinChannelErrors(failed []ChannelError) error {
	if len(failed) == 0 {
		return nil
	}
	errs := make([]error, len(failed))
	for i, item := range failed {
		errs[i] = item
	}
	return errors.Join(errs...)
}

func cloneRouting(src Routing) Routing {
	var out Routing
	if src.Default != nil {
		out.Default = cloneRoute(src.Default)
	}
	if len(src.ByCategory) > 0 {
		out.ByCategory = make(map[Category]*Route, len(src.ByCategory))
		for category, route := range maps.All(src.ByCategory) {
			if route != nil {
				out.ByCategory[category] = cloneRoute(route)
			}
		}
	}
	return out
}

func cloneRoute(src *Route) *Route {
	out := &Route{
		Channels: slices.Clone(src.Channels),
		Fallback: slices.Clone(src.Fallback),
	}
	if src.Escalate != nil {
		out.Escalate = &Escalation{
			Channels: slices.Clone(src.Escalate.Channels),
			Window:   src.Escalate.Window,
			After:    src.Escalate.After,
		}
	}
	return out
}
