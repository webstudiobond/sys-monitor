package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	fakeBotToken    = "100000001:tgTestTokenExample00000000000000001"
	fakeMatrixToken = "syt_x"
	fakeNtfyToken   = "tk_x"
)

func TestMain(m *testing.M) {
	retryDelay = instantRetryDelay
	http.DefaultTransport = offlineTransport{}
	os.Exit(m.Run())
}

func instantRetryDelay(_ int) time.Duration {
	return 0
}

type offlineTransport struct{}

func (offlineTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return nil, rejectUnmocked(req)
}

func rejectUnmocked(req *http.Request) error {
	return fmt.Errorf("network access is forbidden in tests, %s %s is not mocked", req.Method, req.URL.Redacted())
}

type failingTransport struct {
	err   error
	calls int
}

func (f *failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	f.calls++
	return nil, f.err
}

type recordedRequest struct {
	method      string
	path        string
	query       string
	auth        string
	title       string
	contentType string
	body        []byte
}

type requestRecorder struct {
	onHit      func()
	statuses   []int
	replies    []string
	retryAfter []string
	requests   []recordedRequest
	mu         sync.Mutex
}

func (r *requestRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	body, err := readRequestBody(req)
	if err != nil {
		return nil, err
	}

	r.mu.Lock()
	status := http.StatusOK
	if len(r.statuses) > 0 {
		status = r.statuses[0]
		r.statuses = r.statuses[1:]
	}
	reply := ""
	if len(r.replies) > 0 {
		reply = r.replies[0]
		r.replies = r.replies[1:]
	}
	retryAfter := ""
	if len(r.retryAfter) > 0 {
		retryAfter = r.retryAfter[0]
		r.retryAfter = r.retryAfter[1:]
	}
	r.requests = append(r.requests, recordedRequest{
		method:      req.Method,
		path:        req.URL.EscapedPath(),
		query:       req.URL.RawQuery,
		auth:        req.Header.Get("Authorization"),
		title:       req.Header.Get("Title"),
		contentType: req.Header.Get("Content-Type"),
		body:        body,
	})
	onHit := r.onHit
	r.mu.Unlock()

	if onHit != nil {
		onHit()
	}

	header := http.Header{"Content-Type": {"application/json"}}
	if retryAfter != "" {
		header.Set("Retry-After", retryAfter)
	}
	return &http.Response{
		StatusCode: status,
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(reply)),
		Request:    req,
	}, nil
}

func readRequestBody(req *http.Request) ([]byte, error) {
	if req.Body == nil {
		return nil, nil
	}
	content, readErr := io.ReadAll(req.Body)
	closeErr := req.Body.Close()
	if readErr != nil {
		return nil, readErr
	}
	return content, closeErr
}

func (r *requestRecorder) client() *http.Client {
	return &http.Client{Transport: r}
}

func (r *requestRecorder) recorded() []recordedRequest {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]recordedRequest(nil), r.requests...)
}

func newRecorder(statuses ...int) *requestRecorder {
	return &requestRecorder{statuses: statuses}
}

func decodeJSON(t *testing.T, data []byte, target any) {
	t.Helper()

	if err := json.Unmarshal(data, target); err != nil {
		t.Fatalf("decode json: %v", err)
	}
}

func probeRequest(ctx context.Context, endpoint string) requestBuilder {
	return func() (*http.Request, error) {
		return newJSONRequest(ctx, endpoint, "probe", []byte("ping"))
	}
}

func probeExchange(ctx context.Context, client *http.Client) ([]byte, error) {
	return newTransport(client).exchange(ctx, probeRequest(ctx, "https://notify.example.com"))
}

type fakeSender struct {
	name string
	err  error
	got  []Message
	mu   sync.Mutex
}

func (s *fakeSender) Name() string {
	return s.name
}

func (s *fakeSender) Send(_ context.Context, msg Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.got = append(s.got, msg)
	return s.err
}

func (s *fakeSender) messages() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]Message(nil), s.got...)
}

var errSenderDown = errors.New("channel is down")

type attemptSender struct {
	onSend func()
	name   string
}

func (s *attemptSender) Name() string {
	return s.name
}

func (s *attemptSender) Send(context.Context, Message) error {
	s.onSend()
	return retryable(errSenderDown)
}

type contextSender struct {
	onSend func(context.Context) error
	name   string
}

func (s *contextSender) Name() string {
	return s.name
}

func (s *contextSender) Send(ctx context.Context, _ Message) error {
	return s.onSend(ctx)
}

func deadlineIn(ctx context.Context) time.Duration {
	deadline, ok := ctx.Deadline()
	if !ok {
		return 0
	}
	return time.Until(deadline)
}

func startRetryWorker(t *testing.T, sender Sender) (*channelRetryWorker, context.CancelFunc, <-chan struct{}) {
	t.Helper()

	worker := newRetryWorker(sender, nil)
	worker.baseDelay = time.Millisecond
	cancel, done := launchRetryWorker(t, worker)
	return worker, cancel, done
}

func launchRetryWorker(t *testing.T, worker *channelRetryWorker) (cancel context.CancelFunc, done <-chan struct{}) {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() {
		worker.run(ctx)
		close(finished)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
			t.Error("timed out waiting for the retry worker to stop")
		}
	})
	return cancel, finished
}

type manualClock struct {
	ticks atomic.Int64
}

func (c *manualClock) now() time.Time {
	return time.Unix(0, c.ticks.Load())
}

func (c *manualClock) set(at time.Time) {
	c.ticks.Store(at.UnixNano())
}

func retryBaseTime() time.Time {
	return time.Date(2026, time.December, 24, 12, 0, 0, 0, time.UTC)
}

func awaitIdleWorker(t *testing.T, worker *channelRetryWorker) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for !worker.idle() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !worker.idle() {
		t.Fatal("timed out waiting for the retry queue to drain")
	}
}

type scriptedSender struct {
	calls chan error
	name  string
	errs  []error
	sent  []Message
	mu    sync.Mutex
}

func (s *scriptedSender) Name() string {
	return s.name
}

func (s *scriptedSender) Send(_ context.Context, msg Message) error {
	s.mu.Lock()
	var err error
	if len(s.errs) > 0 {
		err = s.errs[0]
		s.errs = s.errs[1:]
	}
	s.sent = append(s.sent, msg)
	s.mu.Unlock()

	if s.calls != nil {
		select {
		case s.calls <- err:
		default:
		}
	}
	return err
}

func (s *scriptedSender) titles() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	titles := make([]string, len(s.sent))
	for i, msg := range s.sent {
		titles[i] = msg.Title
	}
	return titles
}

func (s *scriptedSender) awaitCall(t *testing.T) error {
	t.Helper()

	select {
	case err := <-s.calls:
		return err
	case <-time.After(5 * time.Second):
	}
	t.Fatal("timed out waiting for the retry attempt")
	return nil
}

func telegramMessageEcho(t *testing.T, msg Message) string {
	t.Helper()

	text := strings.TrimSuffix(strings.TrimPrefix(formatTelegram(msg), "<b>"), "</b>")
	raw, err := json.Marshal(map[string]any{
		"ok": true,
		"result": map[string]any{
			"message_id": 4711,
			"from":       map[string]any{"id": 100000001, "is_bot": true, "first_name": "sys-monitor", "username": "sys_monitor_bot"},
			"chat":       map[string]any{"id": -100123, "title": "ops", "type": "supergroup"},
			"date":       1790000000,
			"text":       html.UnescapeString(text),
			"entities":   []any{map[string]any{"type": "bold", "offset": 0, "length": len(msg.Title)}},
		},
	})
	if err != nil {
		t.Fatalf("marshal the telegram echo: %v", err)
	}
	return string(raw)
}

func canceledContext(t *testing.T) context.Context {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	return ctx
}

func expiredContext(t *testing.T) context.Context {
	t.Helper()

	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	cancel()
	return ctx
}

func assertSecretMasked(t *testing.T, err error, secret string) {
	t.Helper()

	if strings.Contains(err.Error(), secret) || strings.Contains(fmt.Sprintf("%#v", err), secret) {
		t.Fatalf("expected secret not to appear in error %q", err.Error())
	}
}
