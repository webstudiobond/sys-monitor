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
	"strconv"
	"strings"
	"time"
)

const (
	maxAttempts           = 3
	maxResponseBody       = 4096
	maxDrainBytes         = 64 * 1024
	maxRetryAfter         = 5 * time.Second
	clientTimeout         = 30 * time.Second
	dialTimeout           = 10 * time.Second
	keepAliveInterval     = 30 * time.Second
	idleConnTimeout       = 90 * time.Second
	tlsHandshakeTimeout   = 10 * time.Second
	responseHeaderTimeout = 15 * time.Second
	expectContinueTimeout = time.Second
	maxIdleConns          = 20
	maxIdleConnsPerHost   = 4
)

var errRetryable = errors.New("retryable failure")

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
	return fmt.Sprintf("unexpected status %d: %s", e.code, strings.TrimSpace(e.body))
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
			Proxy:                 http.ProxyFromEnvironment,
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
	return fmt.Errorf("retry canceled: %w", ctx.Err())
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

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody))
	if readErr == nil && len(body) == maxResponseBody {
		drainResponseBody(resp.Body)
	}
	closeErr := resp.Body.Close()
	if readErr != nil {
		return nil, retryable(fmt.Errorf("read response: %w", readErr))
	}
	if closeErr != nil {
		return nil, retryable(fmt.Errorf("close response: %w", closeErr))
	}

	if resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices {
		return body, nil
	}

	unexpected := &statusError{code: resp.StatusCode, body: string(body)}
	if resp.StatusCode == http.StatusTooManyRequests {
		unexpected.retryAfter = parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
		return nil, retryable(unexpected)
	}
	if resp.StatusCode >= http.StatusInternalServerError {
		return nil, retryable(unexpected)
	}
	return nil, unexpected
}
