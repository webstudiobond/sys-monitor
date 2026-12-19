package reboot

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/state"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(m.Run())
}

const (
	serverName   = "srv"
	previousBoot = "11111111-2222-4333-8444-555555555555"
	runningBoot  = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	bootUptime   = 83 * time.Second
)

var (
	startedAt      = time.Date(2026, time.December, 19, 12, 0, 0, 0, time.UTC)
	errChannelDown = errors.New("notification channel is down")
)

type fakeSender struct {
	held     chan struct{}
	sent     []notify.Message
	mu       sync.Mutex
	failures int
	calls    int
}

func (s *fakeSender) Send(ctx context.Context, message notify.Message) error {
	if s.held != nil {
		select {
		case s.held <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return ctx.Err()
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.calls++
	if s.failures > 0 {
		s.failures--
		return errChannelDown
	}
	s.sent = append(s.sent, message)
	return nil
}

func (s *fakeSender) messages() []notify.Message {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]notify.Message(nil), s.sent...)
}

func (s *fakeSender) attempts() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.calls
}

func (s *fakeSender) fail(times int) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.failures += times
}

func (s *fakeSender) recover() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.failures = 0
}

func (s *fakeSender) await(t *testing.T) notify.Message {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for {
		if messages := s.messages(); len(messages) > 0 {
			return messages[0]
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for the reboot report")
		}
		time.Sleep(time.Millisecond)
	}
}

func (s *fakeSender) expectSilence(t *testing.T) {
	t.Helper()

	time.Sleep(20 * time.Millisecond)
	if messages := s.messages(); len(messages) > 0 {
		t.Fatalf("expected no report, got %+v", messages[0])
	}
}

func (s *fakeSender) expectNoMore(t *testing.T) {
	t.Helper()

	before := len(s.messages())
	time.Sleep(20 * time.Millisecond)
	if messages := s.messages(); len(messages) != before {
		t.Fatalf("expected no further report, got %+v", messages[before:])
	}
}

type procReadCloser struct {
	reader   io.Reader
	closeErr error
}

func (r *procReadCloser) Read(p []byte) (int, error) {
	return r.reader.Read(p)
}

func (r *procReadCloser) Close() error {
	return r.closeErr
}

type failingReader struct {
	err error
}

func (r failingReader) Read([]byte) (int, error) {
	return 0, r.err
}

type syncedBuffer struct {
	buf bytes.Buffer
	mu  sync.Mutex
}

func (b *syncedBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(data)
}

func (b *syncedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

func capturingLogger(logs *syncedBuffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(logs, nil))
}

func assertLogged(t *testing.T, logs *syncedBuffer, want string) {
	t.Helper()

	if got := logs.String(); !strings.Contains(got, want) {
		t.Fatalf("expected the log to mention %q, got %q", want, got)
	}
}

func awaitLogged(t *testing.T, logs *syncedBuffer, want string) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(logs.String(), want) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	assertLogged(t, logs, want)
}

type rig struct {
	monitor *Monitor
	sender  *fakeSender
	path    string
	running boot
	ticks   atomic.Int64
}

func newRig(t *testing.T) *rig {
	t.Helper()

	current := &rig{
		sender:  &fakeSender{},
		path:    filepath.Join(t.TempDir(), "state.json"),
		running: boot{id: runningBoot, uptime: bootUptime, hasUptime: true},
	}
	current.ticks.Store(startedAt.UnixNano())
	current.monitor = current.newMonitor()
	return current
}

func (r *rig) newMonitor() *Monitor {
	monitor := NewMonitor(r.sender, Settings{ServerName: serverName, StatePath: r.path})
	monitor.clock = func() time.Time { return time.Unix(0, r.ticks.Load()).UTC() }
	monitor.read = func() (boot, error) { return r.running, nil }
	monitor.retryBase = time.Millisecond
	monitor.stateWait = time.Millisecond
	return monitor
}

func (r *rig) setClock(at time.Time) {
	r.ticks.Store(at.UnixNano())
}

func (r *rig) seed(t *testing.T, saved *state.State) {
	t.Helper()

	if err := state.Save(r.path, saved); err != nil {
		t.Fatalf("seed state: %v", err)
	}
}

func (r *rig) load(t *testing.T) state.State {
	t.Helper()

	saved, err := state.Load(r.path)
	if err != nil {
		t.Fatalf("load state: %v", err)
	}
	return saved
}

func (r *rig) start(t *testing.T) func(*testing.T) {
	t.Helper()

	return startLoop(t, "reboot monitor", func(ctx context.Context) {
		r.monitor.Run(ctx)
	})
}

func (r *rig) awaitBoot(t *testing.T) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for {
		if saved, err := state.Load(r.path); err == nil && saved.BootID == runningBoot {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for boot %q to be recorded, got %+v", runningBoot, r.load(t))
		}
		time.Sleep(time.Millisecond)
	}
}

func (r *rig) awaitAttempts(t *testing.T, want int) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for r.sender.attempts() < want {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %d delivery attempts, got %d", want, r.sender.attempts())
		}
		time.Sleep(time.Millisecond)
	}
}

func unwritableStatePath(t *testing.T) string {
	t.Helper()

	return filepath.Join(t.TempDir(), "absent", "state.json")
}

func assertNothingWritten(t *testing.T, path string) {
	t.Helper()

	if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected nothing to be written under %q, got %v", filepath.Dir(path), err)
	}
}

func startLoop(t *testing.T, name string, run func(context.Context)) func(*testing.T) {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		run(ctx)
		close(done)
	}()
	t.Cleanup(cancel)
	return func(t *testing.T) {
		t.Helper()

		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for the %s to stop", name)
		}
	}
}

func writeProcFile(t *testing.T, dir, name, content string) {
	t.Helper()

	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("create %q: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %q: %v", path, err)
	}
}
