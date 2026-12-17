package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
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
	return errSenderDown
}

func startRetryWorker(t *testing.T, sender Sender) (*channelRetryWorker, context.CancelFunc, <-chan struct{}) {
	t.Helper()

	worker := &channelRetryWorker{
		sender:    sender,
		wake:      make(chan struct{}, 1),
		baseDelay: time.Millisecond,
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		worker.run(ctx)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("timed out waiting for the retry worker to stop")
		}
	})
	return worker, cancel, done
}

func assertSecretMasked(t *testing.T, err error, secret string) {
	t.Helper()

	if strings.Contains(err.Error(), secret) || strings.Contains(fmt.Sprintf("%#v", err), secret) {
		t.Fatalf("expected secret not to appear in error %q", err.Error())
	}
}
