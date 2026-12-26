package notify

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/url"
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
	if tr.Proxy == nil {
		t.Fatal("expected Proxy function to be configured")
	}
}

func failingProxyFromEnvironment(*http.Request) (*url.URL, error) {
	return nil, errors.New("invalid proxy")
}

func TestProxyForRequestBypassesLoopbackHosts(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://proxy.example.com:8080")
	t.Setenv("NO_PROXY", "")

	tests := []struct {
		name      string
		rawURL    string
		wantProxy string
	}{
		{name: "localhost", rawURL: "http://localhost:8080/alerts"},
		{name: "localhost with trailing dot", rawURL: "http://localhost.:8080/alerts"},
		{name: "subdomain of localhost with dot", rawURL: "http://sub.localhost.:8080/alerts"},
		{name: "ipv4 loopback", rawURL: "http://127.0.0.1:8080/alerts"},
		{name: "ipv6 loopback", rawURL: "http://[::1]:8080/alerts"},
		{name: "external host uses proxy", rawURL: "http://notify.example.org:8080/alerts", wantProxy: "http://proxy.example.com:8080"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, tc.rawURL, http.NoBody)
			if err != nil {
				t.Fatalf("build request: %v", err)
			}
			got, err := proxyForRequest(req)
			if err != nil {
				t.Fatalf("proxyForRequest(%q): %v", tc.rawURL, err)
			}
			if tc.wantProxy == "" {
				if got != nil {
					t.Fatalf("expected nil proxy for %q, got %v", tc.rawURL, got)
				}
				return
			}
			if got == nil || got.String() != tc.wantProxy {
				t.Fatalf("expected proxy %q for %q, got %v", tc.wantProxy, tc.rawURL, got)
			}
		})
	}

	previous := proxyFromEnvironment
	t.Cleanup(func() { proxyFromEnvironment = previous })
	proxyFromEnvironment = failingProxyFromEnvironment
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://notify.example.org:8080/alerts", http.NoBody)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if _, err := proxyForRequest(req); err == nil || !strings.Contains(err.Error(), "resolve proxy URL") || !strings.Contains(err.Error(), "invalid proxy") {
		t.Fatalf("expected wrapped proxy error to propagate, got %v", err)
	}
}

func TestStatusErrorSanitizesBody(t *testing.T) {
	t.Parallel()

	err := &statusError{code: http.StatusBadGateway, body: "  bad\x1b[31m\n\u202e\n  "}
	want := `unexpected status 502: bad\x1b[31m\x0a\u202e`
	if got := err.Error(); got != want {
		t.Fatalf("expected %q, got %q", want, got)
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
	if err == nil || !strings.Contains(err.Error(), "retry canceled") || !errors.Is(err, context.Canceled) || errors.Is(err, errRetryable) {
		t.Fatalf("expected the canceled context to stop the retry without a transient marker, got %v", err)
	}
	if got := len(recorder.recorded()); got != 1 {
		t.Fatalf("expected a single attempt, got %d", got)
	}
}

func TestExchangeKeepsAnExpiredBudgetTransient(t *testing.T) {
	t.Parallel()

	recorder := newRecorder(http.StatusServiceUnavailable)

	_, err := probeExchange(expiredContext(t), recorder.client())
	if err == nil || !strings.Contains(err.Error(), "retry canceled") || !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, errRetryable) {
		t.Fatalf("expected an expired send budget to stay a transient failure, got %v", err)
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

	err := waitRetry(ctx, time.Hour)
	if err == nil || !strings.Contains(err.Error(), "retry canceled") || !errors.Is(err, context.Canceled) || errors.Is(err, errRetryable) {
		t.Fatalf("expected the canceled context to end the wait without a transient marker, got %v", err)
	}
}

func TestWaitRetryKeepsAnExpiredDeadlineTransient(t *testing.T) {
	t.Parallel()

	err := waitRetry(expiredContext(t), time.Hour)
	if err == nil || !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, errRetryable) {
		t.Fatalf("expected an expired context to end the wait as a transient failure, got %v", err)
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

	for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()

			recorder := newRecorder(status, http.StatusOK)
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
		})
	}
}

func TestExchangeAbortsImmediatelyWhenRetryAfterExceedsLimit(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()

			recorder := newRecorder(status, http.StatusOK)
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
		})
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
	body   *trackingBody
	status int
}

func (t bodyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: t.status,
		Body:       t.body,
		Request:    req,
	}, nil
}

func TestAttemptDrainsAndCutsTheErrorBody(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		size     int
		wantRead int
	}{
		{name: "moderately oversized body drained to EOF", size: maxErrorResponseBody + 2048, wantRead: maxErrorResponseBody + 2048},
		{name: "huge body capped at drain limit", size: maxErrorResponseBody + 1 + maxDrainBytes + 1024, wantRead: maxErrorResponseBody + 1 + maxDrainBytes},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			body := &trackingBody{remaining: tc.size}
			tr := newTransport(&http.Client{Transport: bodyTransport{status: http.StatusBadGateway, body: body}})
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
			statusErr, ok := errors.AsType[*statusError](err)
			if !ok || len(statusErr.body) != maxErrorResponseBody {
				bodyLen := 0
				if ok {
					bodyLen = len(statusErr.body)
				}
				t.Fatalf("expected the error body to be cut to %d bytes, got %d, err %v", maxErrorResponseBody, bodyLen, err)
			}
		})
	}
}

func TestAttemptReturnsWholeSuccessBodyUpToTheLimit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		size    int
		wantErr bool
	}{
		{name: "body far above the error cap", size: 2 * maxErrorResponseBody},
		{name: "body at the success cap", size: maxSuccessResponseBody},
		{name: "body one byte over the success cap", size: maxSuccessResponseBody + 1, wantErr: true},
		{name: "huge body", size: maxSuccessResponseBody + 4096, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			body := &trackingBody{remaining: tc.size}
			tr := newTransport(&http.Client{Transport: bodyTransport{status: http.StatusOK, body: body}})

			got, err := tr.attempt(probeRequest(t.Context(), "https://success.example.com"))
			if !tc.wantErr {
				if err != nil || len(got) != tc.size {
					t.Fatalf("expected the whole %d-byte body, got %d bytes, %v", tc.size, len(got), err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "exceeds") || errors.Is(err, errRetryable) {
				t.Fatalf("expected an oversized success body to fail without a retry, got %d bytes, %v", len(got), err)
			}
			if !body.closed || body.readBytes != tc.size {
				t.Fatalf("expected the closed body to be consumed to the drain limit, read %d of %d, closed %t", body.readBytes, tc.size, body.closed)
			}
		})
	}
}

type failingBody struct {
	closeErr  error
	readErr   error
	remaining int
	closed    bool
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
	b.closed = true
	return b.closeErr
}

type failingBodyTransport struct {
	body   *failingBody
	status int
}

func (t failingBodyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: t.status,
		Body:       t.body,
		Request:    req,
	}, nil
}

func TestAttemptIgnoresCloseErrorOnceTheBodyIsRead(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		status int
	}{
		{name: "success status", status: http.StatusOK},
		{name: "error status", status: http.StatusBadGateway},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			errClose := errors.New("response close failed")
			body := &failingBody{readErr: io.EOF, closeErr: errClose}
			client := &http.Client{Transport: failingBodyTransport{status: tc.status, body: body}}

			got, err := newTransport(client).attempt(probeRequest(t.Context(), "https://close.example.com"))
			if tc.status == http.StatusOK {
				if err != nil || len(got) != 0 {
					t.Fatalf("expected a complete success reply to stand despite the close error, got %q, %v", got, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "unexpected status 502") {
				t.Fatalf("expected the error status to surface, got %v", err)
			}
			if !body.closed || errors.Is(err, errClose) {
				t.Fatalf("expected the closed body to keep the close error out of the result, closed %t, err %v", body.closed, err)
			}
		})
	}
}

func TestAttemptClassifiesUnreadableBodiesByStatus(t *testing.T) {
	t.Parallel()

	errRead := errors.New("response stream broke")
	tests := []struct {
		wantErr   error
		name      string
		wantText  string
		status    int
		retryable bool
	}{
		{name: "success status", status: http.StatusOK, wantErr: errRead, wantText: "status 200: response body is unreadable"},
		{name: "server error", status: http.StatusServiceUnavailable, wantText: "unexpected status 503", retryable: true},
		{name: "client error", status: http.StatusBadRequest, wantText: "unexpected status 400"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			body := &failingBody{readErr: errRead}
			client := &http.Client{Transport: failingBodyTransport{status: tc.status, body: body}}

			_, err := newTransport(client).attempt(probeRequest(t.Context(), "https://unreadable.example.com"))
			if err == nil || !strings.Contains(err.Error(), tc.wantText) || errors.Is(err, errRetryable) != tc.retryable ||
				errors.Is(err, errRead) != (tc.wantErr != nil) {
				t.Fatalf("expected %q with retryable %t, got %v", tc.wantText, tc.retryable, err)
			}
			if !body.closed {
				t.Fatal("expected response body to be closed")
			}
		})
	}
}

func TestDrainResponseBodyToleratesBrokenStream(t *testing.T) {
	t.Parallel()

	errBrokenStream := errors.New("stream broke while draining")
	body := &failingBody{remaining: maxErrorResponseBody, readErr: errBrokenStream}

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
