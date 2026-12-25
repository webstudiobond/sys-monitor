package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/kernel"
	"github.com/webstudiobond/sys-monitor/internal/notify"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(m.Run())
}

const (
	serverName   = "srv"
	testBurst    = 30 * time.Second
	testCooldown = time.Hour
)

var (
	startedAt      = time.Date(2026, time.December, 19, 23, 39, 58, 0, time.Local)
	errChannelDown = errors.New("notification channel is down")
	errMapperName  = errors.New("mapper name is unavailable")
)

type fakeFile struct {
	reader   io.Reader
	closeErr error
}

func (f *fakeFile) Read(p []byte) (int, error) {
	return f.reader.Read(p)
}

func (f *fakeFile) Close() error {
	return f.closeErr
}

type failingReader struct {
	err error
}

func (r failingReader) Read([]byte) (int, error) {
	return 0, r.err
}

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

type contextSender struct {
	onSend func(context.Context, notify.Message) error
}

func (s *contextSender) Send(ctx context.Context, message notify.Message) error {
	return s.onSend(ctx, message)
}

func (s *fakeSender) expectSilence(t *testing.T) {
	t.Helper()

	if messages := s.messages(); len(messages) > 0 {
		t.Fatalf("expected no report, got %+v", messages[0])
	}
}

type rig struct {
	sink   *Sink
	sender *fakeSender
	ticks  atomic.Int64
}

func newRig(t *testing.T) *rig {
	t.Helper()

	current := &rig{sender: &fakeSender{}}
	current.ticks.Store(startedAt.UnixNano())
	current.sink = NewSink(current.sender, Settings{ServerName: serverName, Burst: testBurst, Cooldown: testCooldown})
	current.sink.clock = current.now
	current.sink.namesDir = filepath.Join(t.TempDir(), "sys")
	current.sink.retryBase = time.Second
	return current
}

func (r *rig) now() time.Time {
	return time.Unix(0, r.ticks.Load())
}

func (r *rig) advance(delay time.Duration) {
	r.ticks.Add(int64(delay))
}

func (r *rig) live(ctx context.Context, message string) {
	r.sink.Observe(ctx, kernel.Record{At: r.now(), Message: message})
}

func (r *rig) missed(ctx context.Context, message string, at time.Time) {
	r.sink.Observe(ctx, kernel.Record{At: at, Message: message, Missed: true})
}

func (r *rig) tick(ctx context.Context) {
	r.sink.Tick(ctx, r.now())
}

func blockDeviceAt(index int) string {
	return fmt.Sprintf("sd%c", 'a'+index)
}

func blockErrorAt(device, message int) string {
	return fmt.Sprintf("I/O error, dev %s, sector %d op 0x0:(read) flags 0x0 phys_seg 1 prio class 0", blockDeviceAt(device), 2048*(message+1))
}

func fsErrorAt(device, message int) string {
	return fmt.Sprintf("EXT4-fs error (device dm-%d-8): ext4_find_entry:1578: inode #%d: comm app: reading directory lblock %d", device, message, message)
}

func journalAbortAt(index int) string {
	return fmt.Sprintf("Aborting journal on device dm-%d-8.", index)
}

func journalChecksumError() string {
	return "JBD2: journal checksum error"
}

func fsMountsWithErrors() string {
	return "EXT4-fs (vda1): warning: mounting fs with errors, running e2fsck is recommended"
}

func snapshotInvalidated() string {
	return "device-mapper: snapshots: Invalidating snapshot: Unable to allocate exception."
}

func snapshotMountedReadOnly() string {
	return "EXT4-fs (dm-3): mounted filesystem on dm-3 ro with ordered data mode. Quota mode: none."
}

func containerLinkEvent() string {
	return "cni0: port 1(veth8f3a2c) entered blocking state"
}

func unnamedBlockError() string {
	return "I/O error, dev ?, sector 0 op 0x0:(read) flags 0x0 phys_seg 1 prio class 0"
}

func ioctlTableError() string {
	return "device-mapper: ioctl: error adding target to table"
}

func mapperNameAt(index int) string {
	return fmt.Sprintf("vg%d-lv%d", index, index)
}

func mapperDeviceAt(index int) string {
	return fmt.Sprintf("dm-%d", index)
}

func mapperNamePath(dir, device string) string {
	return filepath.Join(dir, "devices", "virtual", sysBlockDir, device, mapperNameFile)
}

func linkMapperDeviceTo(dir, device, target string) error {
	block := filepath.Join(dir, sysBlockDir)
	if err := os.MkdirAll(block, 0o700); err != nil {
		return fmt.Errorf("create %q: %w", block, err)
	}
	if err := os.Symlink(target, filepath.Join(block, device)); err != nil {
		return fmt.Errorf("link %q to %q: %w", device, target, err)
	}
	return nil
}

func linkMapperDevice(t *testing.T, dir, device string) {
	t.Helper()

	target := filepath.Join("..", "devices", "virtual", sysBlockDir, device)
	if err := linkMapperDeviceTo(dir, device, target); err != nil && !errors.Is(err, fs.ErrExist) {
		t.Fatalf("link %q to %q: %v", device, target, err)
	}
}

func fsErrorPrefix() string {
	return "EXT4-fs error (device "
}

func (r *rig) reportBurst(ctx context.Context) []notify.Message {
	r.advance(testBurst)
	r.tick(ctx)
	return r.sender.messages()
}

func labelOnly(current *fault) string {
	return current.class.label()
}

func assertMessage(t *testing.T, message notify.Message, title, want string) {
	t.Helper()

	if message.Category != notify.CategoryStorage || message.Title != title || message.Body != want || message.ID == "" {
		t.Fatalf("unexpected report %+v, want title %q and body:\n%s", message, title, want)
	}
}

func writeMapperName(t *testing.T, dir, device, name string) {
	t.Helper()

	writeMapperNameFile(t, dir, device, name+"\n")
}

func writeMapperNameFile(t *testing.T, dir, device, content string) {
	t.Helper()

	path := mapperNamePath(dir, device)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("create %q: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %q: %v", path, err)
	}
	linkMapperDevice(t, dir, device)
}

var rootOpens atomic.Int64

func countOpenRoot(name string) (*os.Root, error) {
	rootOpens.Add(1)
	return os.OpenRoot(name)
}

func countRootOpens(t *testing.T) {
	t.Helper()

	rootOpens.Store(0)
	original := openRoot
	openRoot = countOpenRoot
	t.Cleanup(func() { openRoot = original })
}

func nameFailureLogs(logs *syncedBuffer) (warnings, debugs int) {
	for line := range strings.Lines(logs.String()) {
		if !strings.Contains(line, `msg="mapper name is unavailable"`) {
			continue
		}
		switch {
		case strings.Contains(line, "level=WARN"):
			warnings++
		case strings.Contains(line, "level=DEBUG"):
			debugs++
		}
	}
	return warnings, debugs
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

func debugLogger(logs *syncedBuffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func assertLogged(t *testing.T, logs *syncedBuffer, want string) {
	t.Helper()

	if got := logs.String(); !strings.Contains(got, want) {
		t.Fatalf("expected the log to mention %q, got %q", want, got)
	}
}
