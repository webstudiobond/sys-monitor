package ntp

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/notify"
)

type recordedNotifier struct {
	err    error
	onSend func()
	msgs   []notify.Message
	calls  int
}

func (n *recordedNotifier) Send(_ context.Context, message notify.Message) error {
	n.calls++
	if n.onSend != nil {
		n.onSend()
	}
	if n.err != nil {
		return n.err
	}
	n.msgs = append(n.msgs, message)
	return nil
}

type fakeQuery struct {
	err    error
	status Status
}

func (q *fakeQuery) read(context.Context) (Status, error) {
	return q.status, q.err
}

type fakeConnection struct {
	properties map[string]bool
	failures   map[string]error
	closeErr   error
	requested  []string
	closed     int
}

func (c *fakeConnection) BoolProperty(_, _, _, name string) (bool, error) {
	c.requested = append(c.requested, name)
	if err := c.failures[name]; err != nil {
		return false, err
	}
	return c.properties[name], nil
}

func (c *fakeConnection) Close() error {
	c.closed++
	return c.closeErr
}

func connectedTo(conn busConnection, err error) func(context.Context) (busConnection, error) {
	return func(context.Context) (busConnection, error) { return conn, err }
}

func newMonitor(t *testing.T, query func(context.Context) (Status, error), grace, cooldown time.Duration) (monitor *Monitor, notifier *recordedNotifier, logs *strings.Builder) {
	t.Helper()

	logs = &strings.Builder{}
	monitor = NewMonitor(Settings{
		ServerName:    "edge.example.org",
		CheckInterval: 5 * time.Minute,
		Grace:         grace,
		Cooldown:      cooldown,
	})
	monitor.logger = slog.New(slog.NewTextHandler(logs, nil))
	monitor.query = query
	monitor.clock = func() time.Time { return episodeStart }
	return monitor, &recordedNotifier{}, logs
}

func assertReports(t *testing.T, notifier *recordedNotifier, want int) {
	t.Helper()

	if len(notifier.msgs) != want {
		t.Fatalf("expected %d reports, got %d", want, len(notifier.msgs))
	}
}

func assertLogCount(t *testing.T, logs *strings.Builder, text string, want int) {
	t.Helper()

	if got := strings.Count(logs.String(), text); got != want {
		t.Fatalf("expected %d log lines with %q, got %d in\n%s", want, text, got, logs.String())
	}
}

var errNoRoute = errors.New("the fake channel has no route")
