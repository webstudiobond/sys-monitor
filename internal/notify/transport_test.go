package notify

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestNewHTTPClientHardening(t *testing.T) {
	t.Parallel()

	client := NewHTTPClient()
	if client.Timeout != clientTimeout {
		t.Fatalf("expected timeout %s, got %s", clientTimeout, client.Timeout)
	}
	if client.CheckRedirect == nil {
		t.Fatal("expected CheckRedirect to be configured")
	}
	if err := client.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("expected ErrUseLastResponse from CheckRedirect, got %v", err)
	}

	tr, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", client.Transport)
	}
	if !tr.ForceAttemptHTTP2 || tr.MaxIdleConns != maxIdleConns || tr.MaxIdleConnsPerHost != maxIdleConnsPerHost {
		t.Fatalf("unexpected transport pooling settings: %+v", tr)
	}
	if tr.IdleConnTimeout != idleConnTimeout || tr.TLSHandshakeTimeout != tlsHandshakeTimeout ||
		tr.ResponseHeaderTimeout != responseHeaderTimeout || tr.ExpectContinueTimeout != expectContinueTimeout {
		t.Fatalf("unexpected transport timeouts: %+v", tr)
	}
	if tr.TLSClientConfig == nil || tr.TLSClientConfig.MinVersion != tls.VersionTLS13 {
		t.Fatalf("expected TLS 1.3 minimum version, got %+v", tr.TLSClientConfig)
	}
}

func TestExchangeDoesNotFollowRedirects(t *testing.T) {
	t.Parallel()

	recorder := newRecorder(http.StatusFound)
	recorder.replies = []string{"redirect blocked"}
	client := &http.Client{
		Transport:     recorder,
		CheckRedirect: rejectRedirect,
	}

	_, err := probeExchange(t.Context(), client)
	if err == nil || !strings.Contains(err.Error(), "unexpected status 302") {
		t.Fatalf("expected redirect response error, got %v", err)
	}
	if errors.Is(err, errRetryable) {
		t.Fatalf("expected redirect not to be retryable, got %v", err)
	}
	if got := len(recorder.recorded()); got != 1 {
		t.Fatalf("expected a single attempt without following redirect, got %d", got)
	}
}

func TestDefaultRetryDelay(t *testing.T) {
	t.Parallel()

	if defaultRetryDelay(0) != 200*time.Millisecond || defaultRetryDelay(2) != 600*time.Millisecond {
		t.Fatal("expected the retry delay to grow by 200ms per attempt")
	}
}

func TestDefaultTransportStaysOffline(t *testing.T) {
	t.Parallel()

	if _, ok := http.DefaultTransport.(offlineTransport); !ok {
		t.Fatalf("expected the default transport to refuse real network requests, got %T", http.DefaultTransport)
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.com", http.NoBody)
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	if err := rejectUnmocked(req); err == nil || !strings.Contains(err.Error(), "forbidden in tests") {
		t.Fatalf("expected the unmocked request to be refused, got %v", err)
	}
}

func TestExchangeRetriesUntilSuccess(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		statuses []int
	}{
		{name: "server errors then success", statuses: []int{http.StatusInternalServerError, http.StatusBadGateway, http.StatusOK}},
		{name: "rate limit then success", statuses: []int{http.StatusTooManyRequests, http.StatusOK}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			recorder := newRecorder(tc.statuses...)
			body, err := probeExchange(t.Context(), recorder.client())
			if err != nil || len(body) != 0 {
				t.Fatalf("expected an empty successful body, got %q, %v", body, err)
			}
			if got := len(recorder.recorded()); got != len(tc.statuses) {
				t.Fatalf("expected %d attempts, got %d", len(tc.statuses), got)
			}
		})
	}
}

func TestExchangeDoesNotRetryClientErrors(t *testing.T) {
	t.Parallel()

	recorder := newRecorder(http.StatusBadRequest)
	recorder.replies = []string{"Bad Request detail"}

	_, err := probeExchange(t.Context(), recorder.client())
	if err == nil || !strings.Contains(err.Error(), "unexpected status 400") || !strings.Contains(err.Error(), "Bad Request detail") {
		t.Fatalf("expected the client error with its body, got %v", err)
	}
	if got := len(recorder.recorded()); got != 1 {
		t.Fatalf("expected a single attempt, got %d", got)
	}
}

func TestExchangeGivesUpAfterMaxAttempts(t *testing.T) {
	t.Parallel()

	recorder := newRecorder(http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusOK)

	_, err := probeExchange(t.Context(), recorder.client())
	if err == nil || !strings.Contains(err.Error(), "unexpected status 503") || !errors.Is(err, errRetryable) {
		t.Fatalf("expected the last retryable status to surface, got %v", err)
	}
	if got := len(recorder.recorded()); got != maxAttempts {
		t.Fatalf("expected %d attempts, got %d", maxAttempts, got)
	}
}

func TestExchangeReturnsRequestBuildError(t *testing.T) {
	t.Parallel()

	recorder := newRecorder()

	_, err := newTransport(recorder.client()).exchange(t.Context(), func() (*http.Request, error) {
		return nil, errors.New("build failed")
	})
	if err == nil || !strings.Contains(err.Error(), "build failed") {
		t.Fatalf("expected the build error, got %v", err)
	}
	if got := len(recorder.recorded()); got != 0 {
		t.Fatalf("expected no request, got %d", got)
	}
}

func TestExchangeStopsRetryingWhenContextCanceled(t *testing.T) {
	t.Parallel()

	recorder := newRecorder(http.StatusInternalServerError)
	ctx, cancel := context.WithCancel(t.Context())
	recorder.onHit = cancel

	_, err := probeExchange(ctx, recorder.client())
	if err == nil || !strings.Contains(err.Error(), "retry canceled") || !errors.Is(err, context.Canceled) {
		t.Fatalf("expected the canceled context to stop the retry, got %v", err)
	}
	if got := len(recorder.recorded()); got != 1 {
		t.Fatalf("expected a single attempt, got %d", got)
	}
}

func TestExchangeRetriesNetworkErrors(t *testing.T) {
	t.Parallel()

	failing := &failingTransport{err: errors.New("connection reset")}

	_, err := probeExchange(t.Context(), &http.Client{Transport: failing})
	if err == nil || !strings.Contains(err.Error(), "request failed") || !errors.Is(err, errRetryable) {
		t.Fatalf("expected the retryable network failure to surface, got %v", err)
	}
	if failing.calls != maxAttempts {
		t.Fatalf("expected %d attempts, got %d", maxAttempts, failing.calls)
	}
}

func TestExchangeReturnsResponseBody(t *testing.T) {
	t.Parallel()

	recorder := newRecorder()
	recorder.replies = []string{`{"value":"kept"}`}

	body, err := newTransport(recorder.client()).exchange(t.Context(), probeRequest(t.Context(), "https://notify.example.com"))
	if err != nil || string(body) != `{"value":"kept"}` {
		t.Fatalf("expected the response body to be returned, got %q, %v", body, err)
	}
}

func TestWaitRetryStopsOnCanceledContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if err := waitRetry(ctx, time.Hour); err == nil || !strings.Contains(err.Error(), "retry canceled") || !errors.Is(err, context.Canceled) {
		t.Fatalf("expected the canceled context to end the wait, got %v", err)
	}
}

func TestWaitRetryElapsesAfterDelay(t *testing.T) {
	t.Parallel()

	if err := waitRetry(t.Context(), 0); err != nil {
		t.Fatalf("expected the wait to finish, got %v", err)
	}
}

func TestParseRetryAfter(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.June, 15, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name   string
		header string
		want   time.Duration
	}{
		{name: "empty", header: "", want: 0},
		{name: "zero seconds", header: "0", want: 0},
		{name: "negative seconds", header: "-5", want: 0},
		{name: "positive seconds", header: " 3 ", want: 3 * time.Second},
		{name: "above cap returns over-limit marker", header: "120", want: maxRetryAfter + time.Second},
		{name: "integer overflow returns over-limit marker", header: "99999999999999999999999", want: maxRetryAfter + time.Second},
		{name: "future http date", header: now.Add(4 * time.Second).Format(http.TimeFormat), want: 4 * time.Second},
		{name: "past http date", header: now.Add(-10 * time.Second).Format(http.TimeFormat), want: 0},
		{name: "malformed value", header: "soon", want: 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := parseRetryAfter(tc.header, now); got != tc.want {
				t.Fatalf("parseRetryAfter(%q) = %s, want %s", tc.header, got, tc.want)
			}
		})
	}
}

func TestExchangeHonorsRetryAfterWithinLimit(t *testing.T) {
	t.Parallel()

	recorder := newRecorder(http.StatusTooManyRequests, http.StatusOK)
	recorder.retryAfter = []string{"2"}
	var sleeps []time.Duration
	tr := newTransport(recorder.client())
	tr.sleep = func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		return nil
	}

	if _, err := tr.exchange(t.Context(), probeRequest(t.Context(), "https://retry-ok.example.com")); err != nil {
		t.Fatalf("expected retry to succeed, got %v", err)
	}
	if !slices.Equal(sleeps, []time.Duration{2 * time.Second}) {
		t.Fatalf("expected sleep of [2s], got %v", sleeps)
	}
	if got := len(recorder.recorded()); got != 2 {
		t.Fatalf("expected 2 requests, got %d", got)
	}
}

func TestExchangeAbortsImmediatelyWhenRetryAfterExceedsLimit(t *testing.T) {
	t.Parallel()

	recorder := newRecorder(http.StatusTooManyRequests, http.StatusOK)
	recorder.retryAfter = []string{"60"}
	var sleeps []time.Duration
	tr := newTransport(recorder.client())
	tr.sleep = func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		return nil
	}

	_, err := tr.exchange(t.Context(), probeRequest(t.Context(), "https://retry-abort.example.org"))
	if err == nil || !errors.Is(err, errRetryable) {
		t.Fatalf("expected retryable error on oversized Retry-After, got %v", err)
	}
	if len(sleeps) != 0 {
		t.Fatalf("expected no synchronous sleep, got %v", sleeps)
	}
	if got := len(recorder.recorded()); got != 1 {
		t.Fatalf("expected immediate abort after 1 request, got %d", got)
	}
}

type trackingBody struct {
	remaining int
	readBytes int
	closed    bool
}

func (b *trackingBody) Read(p []byte) (int, error) {
	if b.remaining <= 0 {
		return 0, io.EOF
	}
	n := min(len(p), b.remaining)
	for i := range n {
		p[i] = 'a'
	}
	b.remaining -= n
	b.readBytes += n
	return n, nil
}

func (b *trackingBody) Close() error {
	b.closed = true
	return nil
}

type bodyTransport struct {
	body *trackingBody
}

func (t bodyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusBadGateway,
		Body:       t.body,
		Request:    req,
	}, nil
}

func TestExchangeDrainsBoundedResponseBodyBeforeClose(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		size     int
		wantRead int
	}{
		{name: "moderately oversized body drained to EOF", size: maxResponseBody + 2048, wantRead: maxResponseBody + 2048},
		{name: "huge body capped at drain limit", size: maxResponseBody + maxDrainBytes + 1024, wantRead: maxResponseBody + maxDrainBytes},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			body := &trackingBody{remaining: tc.size}
			tr := newTransport(&http.Client{Transport: bodyTransport{body: body}})
			tr.sleep = func(context.Context, time.Duration) error { return nil }

			_, err := tr.attempt(probeRequest(t.Context(), "https://drain.example.net"))
			if err == nil {
				t.Fatal("expected HTTP 502 error from attempt")
			}
			if !body.closed {
				t.Fatal("expected response body to be closed")
			}
			if body.readBytes != tc.wantRead {
				t.Fatalf("expected %d drained bytes, got %d", tc.wantRead, body.readBytes)
			}
		})
	}
}

type failingBody struct {
	closeErr  error
	readErr   error
	remaining int
}

func (b *failingBody) Read(p []byte) (int, error) {
	if b.remaining <= 0 {
		return 0, b.readErr
	}
	n := min(len(p), b.remaining)
	for i := range n {
		p[i] = 'a'
	}
	b.remaining -= n
	return n, nil
}

func (b *failingBody) Close() error {
	return b.closeErr
}

type failingBodyTransport struct {
	body *failingBody
}

func (t failingBodyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusBadGateway,
		Body:       t.body,
		Request:    req,
	}, nil
}

func TestAttemptSurfacesResponseBodyFailures(t *testing.T) {
	t.Parallel()

	errBodyRead := errors.New("response stream broke")
	errBodyClose := errors.New("response close failed")
	tests := []struct {
		body     *failingBody
		name     string
		wantErr  error
		wantText string
	}{
		{body: &failingBody{readErr: errBodyRead}, name: "read failure", wantErr: errBodyRead, wantText: "read response"},
		{body: &failingBody{readErr: io.EOF, closeErr: errBodyClose}, name: "close failure", wantErr: errBodyClose, wantText: "close response"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			client := &http.Client{Transport: failingBodyTransport{body: tc.body}}
			_, err := newTransport(client).attempt(probeRequest(t.Context(), "https://body-failure.example.com"))
			if err == nil || !strings.Contains(err.Error(), tc.wantText) || !errors.Is(err, tc.wantErr) || !errors.Is(err, errRetryable) {
				t.Fatalf("expected the retryable %s failure to surface, got %v", tc.wantText, err)
			}
		})
	}
}

func TestDrainResponseBodyToleratesBrokenStream(t *testing.T) {
	t.Parallel()

	errBrokenStream := errors.New("stream broke while draining")
	body := &failingBody{remaining: maxResponseBody, readErr: errBrokenStream}

	drainResponseBody(body)

	if body.remaining != 0 {
		t.Fatalf("expected the drain to consume the readable bytes, got %d left", body.remaining)
	}
}

func TestExchangeStopsWhenRetryWaitFails(t *testing.T) {
	t.Parallel()

	recorder := newRecorder(http.StatusInternalServerError)
	errWaitInterrupted := errors.New("retry wait interrupted")
	tr := newTransport(recorder.client())
	tr.sleep = func(context.Context, time.Duration) error {
		return errWaitInterrupted
	}

	_, err := tr.exchange(t.Context(), probeRequest(t.Context(), "https://wait-failure.example.com"))
	if !errors.Is(err, errWaitInterrupted) {
		t.Fatalf("expected the failed retry wait to surface, got %v", err)
	}
	if got := len(recorder.recorded()); got != 1 {
		t.Fatalf("expected no further attempts after the failed wait, got %d", got)
	}
}
