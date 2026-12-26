package notify

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/printable"
)

const (
	maxAttempts            = 3
	maxErrorResponseBody   = 4096
	maxSuccessResponseBody = 64 * 1024
	maxDrainBytes          = 64 * 1024
	maxRetryAfter          = 5 * time.Second
	clientTimeout          = 30 * time.Second
	dialTimeout            = 10 * time.Second
	keepAliveInterval      = 30 * time.Second
	idleConnTimeout        = 90 * time.Second
	tlsHandshakeTimeout    = 10 * time.Second
	responseHeaderTimeout  = 15 * time.Second
	expectContinueTimeout  = time.Second
	maxIdleConns           = 20
	maxIdleConnsPerHost    = 4
)

var (
	errRetryable         = errors.New("retryable failure")
	proxyFromEnvironment = http.ProxyFromEnvironment
)

func defaultRetryDelay(attempt int) time.Duration {
	return time.Duration(attempt+1) * 200 * time.Millisecond
}

var retryDelay = defaultRetryDelay

type requestBuilder func() (*http.Request, error)

type transport struct {
	client *http.Client
	sleep  func(context.Context, time.Duration) error
}

type statusError struct {
	body       string
	retryAfter time.Duration
	code       int
}

func (e *statusError) Error() string {
	return fmt.Sprintf("unexpected status %d: %s", e.code, printable.Clip(strings.TrimSpace(e.body), maxErrorResponseBody))
}

func rejectRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

// NewHTTPClient returns a hardened HTTP client with explicit timeouts, TLS 1.3 minimum, and no redirects.
func NewHTTPClient() *http.Client {
	dialer := &net.Dialer{
		Timeout:   dialTimeout,
		KeepAlive: keepAliveInterval,
	}
	return &http.Client{
		Timeout:       clientTimeout,
		CheckRedirect: rejectRedirect,
		Transport: &http.Transport{
			Proxy:                 proxyForRequest,
			DialContext:           dialer.DialContext,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          maxIdleConns,
			MaxIdleConnsPerHost:   maxIdleConnsPerHost,
			IdleConnTimeout:       idleConnTimeout,
			TLSHandshakeTimeout:   tlsHandshakeTimeout,
			ResponseHeaderTimeout: responseHeaderTimeout,
			ExpectContinueTimeout: expectContinueTimeout,
			TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS13},
		},
	}
}

func proxyForRequest(req *http.Request) (proxyURL *url.URL, err error) {
	if req.URL == nil || !isLoopbackHost(req.URL.Hostname()) {
		proxyURL, err = proxyFromEnvironment(req)
		if err != nil {
			return nil, fmt.Errorf("resolve proxy URL: %w", err)
		}
	}
	return proxyURL, nil
}

func isLoopbackHost(host string) bool {
	normalized := strings.ToLower(strings.TrimSuffix(host, "."))
	if normalized == "localhost" || strings.HasSuffix(normalized, ".localhost") {
		return true
	}
	addr, err := netip.ParseAddr(normalized)
	return err == nil && addr.Unmap().IsLoopback()
}

func newTransport(client *http.Client) *transport {
	if client == nil {
		client = NewHTTPClient()
	}
	return &transport{client: client, sleep: waitRetry}
}

func newJSONRequest(ctx context.Context, endpoint, label string, payload []byte) (*http.Request, error) {
	return newUploadRequest(ctx, http.MethodPost, endpoint, "application/json", label, bytes.NewReader(payload))
}

func newUploadRequest(ctx context.Context, method, endpoint, contentType, label string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, fmt.Errorf("create %s request: %w", label, err)
	}
	req.Header.Set("Content-Type", contentType)
	return req, nil
}

func retryable(err error) error {
	return fmt.Errorf("%w: %w", errRetryable, err)
}

func retryCanceled(ctx context.Context) error {
	err := fmt.Errorf("retry canceled: %w", ctx.Err())
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return retryable(err)
	}
	return err
}

func waitRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return retryCanceled(ctx)
	case <-timer.C:
		return nil
	}
}

func (t *transport) exchange(ctx context.Context, build requestBuilder) ([]byte, error) {
	var lastErr error
	for attempt := range maxAttempts {
		body, err := t.attempt(build)
		if err == nil {
			return body, nil
		}
		if !errors.Is(err, errRetryable) {
			return nil, err
		}
		if ctx.Err() != nil {
			return nil, retryCanceled(ctx)
		}

		var statusErr *statusError
		if errors.As(err, &statusErr) && statusErr.retryAfter > maxRetryAfter {
			return nil, err
		}

		lastErr = err
		if attempt == maxAttempts-1 {
			break
		}
		delay := retryDelay(attempt)
		if statusErr != nil && statusErr.retryAfter > delay {
			delay = statusErr.retryAfter
		}
		if waitErr := t.sleep(ctx, delay); waitErr != nil {
			return nil, waitErr
		}
	}
	return nil, lastErr
}

func parseRetryAfter(header string, now time.Time) time.Duration {
	value := strings.TrimSpace(header)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds <= 0 {
			return 0
		}
		if seconds > int64(maxRetryAfter/time.Second) {
			return maxRetryAfter + time.Second
		}
		return time.Duration(seconds) * time.Second
	} else if errors.Is(err, strconv.ErrRange) && value[0] != '-' {
		return maxRetryAfter + time.Second
	}
	when, err := http.ParseTime(value)
	if err != nil {
		return 0
	}
	delay := when.Sub(now)
	if delay <= 0 {
		return 0
	}
	return delay
}

func drainResponseBody(body io.Reader) {
	if _, err := io.CopyN(io.Discard, body, maxDrainBytes); err != nil && !errors.Is(err, io.EOF) {
		slog.Debug("draining response body stopped", "error", err)
	}
}

func (t *transport) attempt(build requestBuilder) ([]byte, error) {
	req, err := build()
	if err != nil {
		return nil, err
	}

	resp, err := t.client.Do(req)
	if err != nil {
		return nil, retryable(fmt.Errorf("request failed: %w", err))
	}

	success := successStatus(resp.StatusCode)
	limit := maxErrorResponseBody
	if success {
		limit = maxSuccessResponseBody
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if readErr == nil && len(body) > limit {
		drainResponseBody(resp.Body)
	}
	if closeErr := resp.Body.Close(); closeErr != nil {
		slog.Debug("closing the response body failed", "error", closeErr)
	}

	switch {
	case !success:
		return nil, statusFailure(resp.StatusCode, resp.Header, body[:min(len(body), limit)])
	case readErr != nil:
		return nil, fmt.Errorf("status %d: response body is unreadable: %w", resp.StatusCode, readErr)
	case len(body) > limit:
		return nil, fmt.Errorf("status %d: response body exceeds %d bytes", resp.StatusCode, limit)
	}
	return body, nil
}

func successStatus(code int) bool {
	return code >= http.StatusOK && code < http.StatusMultipleChoices
}

func statusFailure(code int, header http.Header, body []byte) error {
	unexpected := &statusError{code: code, body: string(body)}
	if code == http.StatusTooManyRequests || code == http.StatusServiceUnavailable {
		unexpected.retryAfter = parseRetryAfter(header.Get("Retry-After"), time.Now())
	}
	if code == http.StatusTooManyRequests || code >= http.StatusInternalServerError {
		return retryable(unexpected)
	}
	return unexpected
}
