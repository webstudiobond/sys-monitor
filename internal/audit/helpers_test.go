package audit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/cmdexec"
	"github.com/webstudiobond/sys-monitor/internal/config"
	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/state"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(m.Run())
}

const (
	serverName      = "srv"
	officeAddress   = "192.0.2.10"
	backupAddress   = "198.51.100.7"
	strangerAddress = "203.0.113.9"
	linesFlag       = "--lines=0"
	afterCursorFlag = "--after-cursor="
)

var errChannelDown = errors.New("notification channel is down")

func fakeFingerprint(seed string) string {
	sum := sha256.Sum256([]byte(seed))
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

func sinceFlag(at time.Time) string {
	return "--since=@" + strconv.FormatInt(at.Unix(), 10)
}

func keyLogin(user, host, seed string) string {
	return "Accepted publickey for " + user + " from " + host + " port 40000 ssh2: ED25519 " + fakeFingerprint(seed)
}

func passwordLogin(user, host string) string {
	return "Accepted password for " + user + " from " + host + " port 40000 ssh2"
}

func certificateLogin(user, keyType, caType, keyID, serial string) string {
	return "Accepted publickey for " + user + " from " + strangerAddress + " port 40000 ssh2: " + keyType + " " +
		fakeFingerprint(user) + " ID " + keyID + " (serial " + serial + ") CA " + caType + " " + fakeFingerprint("authority")
}

func cursorAt(index int) string {
	return "s=fixture;i=" + strconv.Itoa(index)
}

func journalLine(t *testing.T, cursor string, at time.Time, message string) string {
	t.Helper()

	return `{"__CURSOR":` + strconv.Quote(cursor) + `,"__REALTIME_TIMESTAMP":"` + strconv.FormatInt(at.UnixMicro(), 10) + `","MESSAGE":` + strconv.Quote(message) + `}`
}

func whitelistRule(user string, networks, fingerprints []string) config.WhitelistRule {
	prefixes := make([]netip.Prefix, 0, len(networks))
	for _, network := range networks {
		if prefix, err := netip.ParsePrefix(network); err == nil {
			prefixes = append(prefixes, prefix)
			continue
		}
		prefixes = append(prefixes, netip.MustParsePrefix(network+"/32"))
	}
	return config.WhitelistRule{User: user, Prefixes: prefixes, Fingerprints: fingerprints}
}

type journalEpisode struct {
	fail      error
	lines     []string
	lineDelay time.Duration
}

type fakeJournal struct {
	episodes []journalEpisode
	specs    []*cmdexec.Spec
	mu       sync.Mutex
}

func (j *fakeJournal) Run(ctx context.Context, spec *cmdexec.Spec) error {
	j.mu.Lock()
	index := len(j.specs)
	j.specs = append(j.specs, spec)
	var episode journalEpisode
	if index < len(j.episodes) {
		episode = j.episodes[index]
	} else if len(j.episodes) > 0 {
		episode = j.episodes[len(j.episodes)-1]
	}
	j.mu.Unlock()

	for _, line := range episode.lines {
		if episode.lineDelay > 0 {
			timer := time.NewTimer(episode.lineDelay)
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
	if episode.fail != nil {
		return episode.fail
	}
	<-ctx.Done()
	return ctx.Err()
}

func (j *fakeJournal) Output(context.Context, *cmdexec.Spec) ([]byte, error) {
	return nil, errors.New("the audit monitor never captures journal output")
}

func (j *fakeJournal) invocations() []string {
	j.mu.Lock()
	defer j.mu.Unlock()

	invocations := make([]string, 0, len(j.specs))
	for _, spec := range j.specs {
		invocations = append(invocations, strings.Join(spec.Args, " "))
	}
	return invocations
}

type fakeSender struct {
	sent     chan notify.Message
	failures int
	blocked  atomic.Bool
	slow     atomic.Bool
	calls    atomic.Int32
}

func newFakeSender(failures int) *fakeSender {
	return &fakeSender{failures: failures, sent: make(chan notify.Message, queueLimit+64)}
}

func (s *fakeSender) Name() string {
	return "fake"
}

func (s *fakeSender) Send(ctx context.Context, message notify.Message) error {
	s.calls.Add(1)
	if s.failures > 0 {
		s.failures--
		return errChannelDown
	}
	if s.slow.Load() {
		<-ctx.Done()
	}
	if s.blocked.Load() {
		return errChannelDown
	}
	s.sent <- message
	return nil
}

func awaitCalls(t *testing.T, sender *fakeSender, want int32) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for sender.calls.Load() < want && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if got := sender.calls.Load(); got < want {
		t.Fatalf("timed out waiting for %d sends, got %d", want, got)
	}
}

type contextSender struct {
	onSend func(context.Context, notify.Message) error
	calls  atomic.Int32
}

func (*contextSender) Name() string {
	return "context"
}

func (s *contextSender) Send(ctx context.Context, message notify.Message) error {
	s.calls.Add(1)
	return s.onSend(ctx, message)
}

func deadlineIn(ctx context.Context) (time.Duration, bool) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return 0, false
	}
	return time.Until(deadline), true
}

type harness struct {
	journal  *fakeJournal
	sender   *fakeSender
	monitor  *Monitor
	done     chan struct{}
	cancel   context.CancelFunc
	path     string
	progress atomic.Int32
}

func newHarness(t *testing.T, settings Settings, sender *fakeSender) *harness {
	t.Helper()

	path := filepath.Join(t.TempDir(), "state.json")
	settings.StatePath = path
	current := &harness{
		journal: &fakeJournal{},
		sender:  sender,
		done:    make(chan struct{}),
		path:    path,
	}
	current.monitor = NewMonitor(current.journal, sender, settings)
	current.monitor.tick = 5 * time.Millisecond
	current.monitor.heartbeat = 30 * time.Millisecond
	current.monitor.grace = 500 * time.Millisecond
	current.monitor.retryBase = 5 * time.Millisecond
	current.monitor.streamBase = 2 * time.Millisecond
	return current
}

func (h *harness) seed(t *testing.T, cursor string, savedAgo time.Duration) {
	t.Helper()

	h.seedAt(t, cursor, time.Now().Add(-savedAgo))
}

func (h *harness) seedAt(t *testing.T, cursor string, savedAt time.Time) {
	t.Helper()

	if err := state.Save(h.path, &state.State{Cursor: cursor, SavedAt: savedAt}); err != nil {
		t.Fatalf("seed state: %v", err)
	}
}

func (h *harness) start(t *testing.T, episodes ...journalEpisode) {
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

	select {
	case message := <-h.sender.sent:
		return message
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for a notification")
		return notify.Message{}
	}
}

func (h *harness) expectSilence(t *testing.T) {
	t.Helper()

	select {
	case message := <-h.sender.sent:
		t.Fatalf("expected no notification, got %q", message.Title)
	case <-time.After(150 * time.Millisecond):
	}
}

func (h *harness) awaitState(t *testing.T, ready func(state.State) bool) state.State {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		current, err := state.Load(h.path)
		if err == nil && ready(current) {
			return current
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for the saved state")
	return state.State{}
}

func (h *harness) awaitCursor(t *testing.T, want string) {
	t.Helper()

	h.awaitState(t, func(current state.State) bool { return current.Cursor == want })
}

func (h *harness) seedState(t *testing.T, saved *state.State) {
	t.Helper()

	if err := state.Save(h.path, saved); err != nil {
		t.Fatalf("seed state: %v", err)
	}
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

func (h *harness) assertMatchesRootOnly(t *testing.T) {
	t.Helper()

	h.assertInvocation(t, 0, sshUnitMatch, sshdUnitMatch, rootMatch)
	invocation := h.journal.invocations()[0]
	for _, clientField := range []string{"_COMM=", "SYSLOG_IDENTIFIER=", "_EXE="} {
		if strings.Contains(invocation, clientField) {
			t.Fatalf("expected no client-controlled field to filter the journal, got %q", invocation)
		}
	}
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

func capturingLogger(logs *syncedBuffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(logs, nil))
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

func sentMessages(sender *fakeSender) []notify.Message {
	var messages []notify.Message
	for {
		select {
		case message := <-sender.sent:
			messages = append(messages, message)
		default:
			return messages
		}
	}
}

func takeKeyLogin(p *pipeline, user, host string, at, now time.Time) {
	current, _ := parseLogin(keyLogin(user, host, user))
	p.takeLogin(&current, at, now)
}

func deferKeyLogin(p *pipeline, user, host string, at time.Time) {
	current, _ := parseLogin(keyLogin(user, host, user))
	p.deferLogin(&missedLogin{current: &current, at: at, identity: current.identity()}, time.Now())
}

func resetPipeline() (*pipeline, time.Time) {
	base := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	p := newPipeline(serverName, "c-bad", time.Time{}, 0)
	p.observe("c1", base)
	takeKeyLogin(p, "delta", officeAddress, base, base)
	p.observe("c2", base.Add(time.Second))
	deferKeyLogin(p, "omega", backupAddress, base.Add(time.Second))
	p.observe("c3", base.Add(2*time.Second))
	p.skip()
	p.resetCursor(base.Add(time.Minute))
	return p, base
}

func containsAll(text string, fragments ...string) bool {
	for _, fragment := range fragments {
		if !strings.Contains(text, fragment) {
			return false
		}
	}
	return true
}
