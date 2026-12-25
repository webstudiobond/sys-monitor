package kernel

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/cmdexec"
	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/state"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(m.Run())
}

const (
	serverName    = "srv"
	linesFlag     = "--lines=0"
	afterCursor   = "--after-cursor="
	sincePrefix   = "--since=@"
	savedCursor   = "k=saved;i=7"
	sshCursor     = "s=ssh;i=1"
	kernelAlert   = "⚠ Kernel Monitor: srv"
	persistError  = "kernel state cannot be saved"
	unreadableLog = "kernel state is unreadable"
)

var errChannelDown = errors.New("notification channel is down")

type scriptedSink struct {
	observe func(record Record) bool
	tick    func(now time.Time) bool
	settle  func(downtime time.Duration) bool
	stop    func(now time.Time) bool
	records []Record
	ticks   []time.Time
	settles []time.Duration
	events  []string
	mu      sync.Mutex
	pending bool
}

func newSink() *scriptedSink {
	return &scriptedSink{}
}

func (s *scriptedSink) Observe(_ context.Context, record Record) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.records = append(s.records, record)
	s.events = append(s.events, "observe "+record.Cursor)
	if s.observe != nil {
		s.pending = s.observe(record)
	}
}

func (s *scriptedSink) Settle(_ context.Context, downtime time.Duration, _ time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.settles = append(s.settles, downtime)
	s.events = append(s.events, "settle")
	if s.settle != nil {
		s.pending = s.settle(downtime)
	}
}

func (s *scriptedSink) Tick(_ context.Context, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.ticks = append(s.ticks, now)
	if s.tick != nil {
		s.pending = s.tick(now)
	}
}

func (s *scriptedSink) Stop(_ context.Context, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.events = append(s.events, "stop")
	if s.stop != nil {
		s.pending = s.stop(now)
	}
}

func (s *scriptedSink) Pending() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.pending
}

func (s *scriptedSink) awaitRecords(t *testing.T, want int) []Record {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		got := len(s.records)
		s.mu.Unlock()
		if got >= want {
			break
		}
		time.Sleep(time.Millisecond)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.records) < want {
		t.Fatalf("timed out waiting for %d records, got %+v", want, s.records)
	}
	return append([]Record(nil), s.records...)
}

func (s *scriptedSink) awaitSettle(t *testing.T) []time.Duration {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		got := len(s.settles)
		s.mu.Unlock()
		if got > 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.settles) == 0 {
		t.Fatalf("timed out waiting for a settle, got %+v", s.settles)
	}
	return append([]time.Duration(nil), s.settles...)
}

func (s *scriptedSink) awaitTicks(t *testing.T, want int) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		got := len(s.ticks)
		s.mu.Unlock()
		if got >= want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d ticks", want)
}

func (s *scriptedSink) settleCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return len(s.settles)
}

func (s *scriptedSink) eventOrder() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]string(nil), s.events...)
}

type episode struct {
	fail      error
	lines     []string
	lineDelay time.Duration
}

type fakeJournal struct {
	episodes []episode
	specs    []*cmdexec.Spec
	mu       sync.Mutex
}

func (j *fakeJournal) Run(ctx context.Context, spec *cmdexec.Spec) error {
	j.mu.Lock()
	index := len(j.specs)
	j.specs = append(j.specs, spec)
	var current episode
	if index < len(j.episodes) {
		current = j.episodes[index]
	} else if len(j.episodes) > 0 {
		current = j.episodes[len(j.episodes)-1]
	}
	j.mu.Unlock()

	for _, line := range current.lines {
		if current.lineDelay > 0 {
			timer := time.NewTimer(current.lineDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
		if _, err := fmt.Fprintln(spec.Stdout, line); err != nil {
			return err
		}
	}
	if current.fail != nil {
		return current.fail
	}
	<-ctx.Done()
	return ctx.Err()
}

func (j *fakeJournal) Output(context.Context, *cmdexec.Spec) ([]byte, error) {
	return nil, errors.New("the kernel monitor never captures journal output")
}

func (j *fakeJournal) invocations() []string {
	j.mu.Lock()
	defer j.mu.Unlock()

	found := make([]string, 0, len(j.specs))
	for _, spec := range j.specs {
		found = append(found, strings.Join(spec.Args, " "))
	}
	return found
}

type fakeSender struct {
	sent     []notify.Message
	mu       sync.Mutex
	failures int
}

func newFakeSender(failures int) *fakeSender {
	return &fakeSender{failures: failures}
}

func (s *fakeSender) Send(_ context.Context, message notify.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()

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

type contextSink struct {
	onCall func(context.Context, string)
}

func (s *contextSink) Observe(ctx context.Context, _ Record) {
	s.onCall(ctx, "observe")
}

func (s *contextSink) Settle(ctx context.Context, _ time.Duration, _ time.Time) {
	s.onCall(ctx, "settle")
}

func (s *contextSink) Tick(ctx context.Context, _ time.Time) {
	s.onCall(ctx, "tick")
}

func (*contextSink) Stop(context.Context, time.Time) {}

func (*contextSink) Pending() bool {
	return false
}

type contextSender struct {
	onSend func(context.Context, notify.Message) error
}

func (s *contextSender) Send(ctx context.Context, message notify.Message) error {
	return s.onSend(ctx, message)
}

func deadlineIn(ctx context.Context) (time.Duration, bool) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return 0, false
	}
	return time.Until(deadline), true
}

func awaitProgress(t *testing.T, progress *atomic.Int32, want int32) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for progress.Load() < want && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if got := progress.Load(); got < want {
		t.Fatalf("timed out waiting for %d progress reports, got %d", want, got)
	}
}

type harness struct {
	journal  *fakeJournal
	sender   *fakeSender
	sink     *scriptedSink
	monitor  *Monitor
	done     chan struct{}
	cancel   context.CancelFunc
	path     string
	progress atomic.Int32
}

func newHarness(t *testing.T, sender *fakeSender, sinks ...Sink) *harness {
	t.Helper()

	path := filepath.Join(t.TempDir(), "state.json")
	current := &harness{journal: &fakeJournal{}, sender: sender, done: make(chan struct{}), path: path}
	if len(sinks) == 0 {
		current.sink = newSink()
		sinks = []Sink{current.sink}
	}
	current.monitor = NewMonitor(current.journal, sender, Settings{ServerName: serverName, StatePath: path}, sinks...)
	current.monitor.tick = 5 * time.Millisecond
	current.monitor.heartbeat = 30 * time.Millisecond
	current.monitor.grace = 500 * time.Millisecond
	current.monitor.streamBase = 2 * time.Millisecond
	return current
}

func (h *harness) trackStart() func() time.Time {
	var started atomic.Int64
	h.monitor.clock = func() time.Time {
		now := time.Now()
		started.CompareAndSwap(0, now.UnixNano())
		return now
	}
	return func() time.Time { return time.Unix(0, started.Load()) }
}

func (h *harness) seed(t *testing.T, kernelCursor string, savedAt time.Time) {
	t.Helper()

	if err := state.Save(h.path, &state.State{Cursor: sshCursor, KernelCursor: kernelCursor, SavedAt: savedAt}); err != nil {
		t.Fatalf("seed state: %v", err)
	}
}

func (h *harness) loadState(t *testing.T) state.State {
	t.Helper()

	current, err := state.Load(h.path)
	if err != nil {
		t.Fatalf("load state: %v", err)
	}
	return current
}

func stateInode(t *testing.T, path string) os.FileInfo {
	t.Helper()

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat state: %v", err)
	}
	return info
}

func (h *harness) start(t *testing.T, episodes ...episode) {
	t.Helper()

	h.journal.mu.Lock()
	h.journal.episodes = episodes
	h.journal.mu.Unlock()

	ctx, cancel := context.WithCancel(t.Context())
	h.cancel = cancel
	go func() {
		h.monitor.Run(ctx, func() { h.progress.Add(1) })
		close(h.done)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-h.done:
		case <-time.After(5 * time.Second):
			t.Error("timed out waiting for the monitor to stop")
		}
	})
}

func (h *harness) stop(t *testing.T) {
	t.Helper()

	h.cancel()
	select {
	case <-h.done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the monitor to stop")
	}
}

func (h *harness) await(t *testing.T) notify.Message {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if messages := h.sender.messages(); len(messages) > 0 {
			return messages[0]
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("timed out waiting for a notification")
	return notify.Message{}
}

func (h *harness) expectSilence(t *testing.T, want int) {
	t.Helper()

	time.Sleep(150 * time.Millisecond)
	if messages := h.sender.messages(); len(messages) != want {
		t.Fatalf("expected %d notifications, got %+v", want, messages)
	}
}

func (h *harness) awaitCursor(t *testing.T, want string) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if current, err := state.Load(h.path); err == nil && current.KernelCursor == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for the kernel cursor %q", want)
}

func (h *harness) awaitSessions(t *testing.T, want int) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(h.journal.invocations()) >= want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d journal sessions, got %v", want, h.journal.invocations())
}

func (h *harness) assertInvocation(t *testing.T, index int, want ...string) {
	t.Helper()

	invocations := h.journal.invocations()
	if index >= len(invocations) {
		t.Fatalf("expected at least %d journal sessions, got %v", index+1, invocations)
	}
	for _, fragment := range want {
		if !strings.Contains(invocations[index], fragment) {
			t.Fatalf("expected session %d to contain %q, got %q", index, fragment, invocations[index])
		}
	}
}

func cursorAt(index int) string {
	return "s=fixture;i=" + strconv.Itoa(index)
}

func kernelLine(t *testing.T, cursor string, at time.Time, message string) string {
	t.Helper()

	return `{"__CURSOR":` + strconv.Quote(cursor) + `,"__REALTIME_TIMESTAMP":"` + strconv.FormatInt(at.UnixMicro(), 10) + `","MESSAGE":` + strconv.Quote(message) + `}`
}

func liveLine(t *testing.T, index int, message string) string {
	t.Helper()

	return kernelLine(t, cursorAt(index), time.Now().Add(time.Hour), message)
}

func sinceFlag(at time.Time) string {
	return sincePrefix + strconv.FormatInt(at.Unix(), 10)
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

func awaitLogged(t *testing.T, logs *syncedBuffer, want string) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(logs.String(), want) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := logs.String(); !strings.Contains(got, want) {
		t.Fatalf("expected the log to mention %q, got %q", want, got)
	}
}
