package journal

import (
	"testing"
	"time"
)

func TestRetryDelay(t *testing.T) {
	t.Parallel()

	tests := []struct {
		failures int
		want     time.Duration
	}{
		{failures: 0, want: time.Second},
		{failures: 1, want: time.Second},
		{failures: 2, want: 2 * time.Second},
		{failures: 3, want: 4 * time.Second},
		{failures: 4, want: 8 * time.Second},
		{failures: 5, want: 16 * time.Second},
		{failures: 6, want: 32 * time.Second},
		{failures: 7, want: maxDelay},
		{failures: 90, want: maxDelay},
	}

	for _, tc := range tests {
		if got := RetryDelay(RetryBase, tc.failures); got != tc.want {
			t.Fatalf("failure %d: expected %s, got %s", tc.failures, tc.want, got)
		}
	}
	if got := RetryDelay(time.Hour, 1); got != maxDelay {
		t.Fatalf("expected the ceiling to hold, got %s", got)
	}
}

func TestBackoff(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		base     time.Duration
		limit    time.Duration
		want     time.Duration
		attempts int
		maxShift int
	}{
		{name: "no attempts beyond the first", base: time.Second, attempts: 0, maxShift: 3, limit: time.Hour, want: time.Second},
		{name: "doubling per attempt", base: 5 * time.Second, attempts: 3, maxShift: 3, limit: time.Hour, want: 20 * time.Second},
		{name: "shift capped", base: time.Second, attempts: 9, maxShift: 2, limit: time.Hour, want: 4 * time.Second},
		{name: "delay capped by limit", base: time.Hour, attempts: 1, maxShift: 6, limit: time.Minute, want: time.Minute},
		{name: "limit reached between shifts", base: 20 * time.Second, attempts: 3, maxShift: 6, limit: time.Minute, want: time.Minute},
		{name: "odd limit", base: 3, attempts: 2, maxShift: 3, limit: 5, want: 5},
		{name: "base beyond the limit", base: time.Hour, attempts: 0, maxShift: 6, limit: time.Minute, want: time.Minute},
		{name: "doubling that would overflow", base: 1 << 62, attempts: 3, maxShift: 6, limit: time.Minute, want: time.Minute},
		{name: "shifts beyond the integer range", base: time.Nanosecond, attempts: 100, maxShift: 100, limit: time.Hour, want: time.Hour},
		{name: "negative base", base: -time.Second, attempts: 3, maxShift: 3, limit: time.Hour},
		{name: "zero limit", base: time.Second, attempts: 3, maxShift: 3},
		{name: "negative limit", base: time.Second, attempts: 3, maxShift: 3, limit: -time.Second},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := Backoff(tc.base, tc.attempts, tc.maxShift, tc.limit); got != tc.want {
				t.Fatalf("expected %s, got %s", tc.want, got)
			}
		})
	}
}

func TestSupervisorAlertsOncePerOutage(t *testing.T) {
	t.Parallel()

	var supervisor Supervisor
	for attempt := 1; attempt < FailureThreshold; attempt++ {
		if _, _, alert := supervisor.Ended(time.Second, RetryBase); alert {
			t.Fatalf("expected no alert on failure %d", attempt)
		}
	}

	if _, failures, alert := supervisor.Ended(time.Second, RetryBase); !alert || failures != FailureThreshold {
		t.Fatalf("expected an alert after %d consecutive failures, got %d failures and alert=%v", FailureThreshold, failures, alert)
	}
	if _, _, alert := supervisor.Ended(time.Second, RetryBase); alert {
		t.Fatal("expected a single alert per outage")
	}

	if _, _, alert := supervisor.Ended(2*StableSession, RetryBase); alert || supervisor.failures != 1 {
		t.Fatalf("expected a stable session to reset the counter, got %d failures", supervisor.failures)
	}
}

func TestFallbackSince(t *testing.T) {
	t.Parallel()

	seen := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	started := seen.Add(time.Hour)
	saved := seen.Add(-time.Hour)

	tests := []struct {
		seenAt      time.Time
		started     time.Time
		resumeSince time.Time
		want        time.Time
		name        string
	}{
		{name: "last seen entry", seenAt: seen, started: started, resumeSince: saved, want: seen},
		{name: "daemon start without a saved position", started: started, want: started},
		{name: "saved position", started: started, resumeSince: saved, want: saved},
		{name: "entry before the epoch", seenAt: time.Unix(-1, 0), started: started, resumeSince: saved, want: saved},
		{name: "clock before the epoch", seenAt: time.Unix(-1, 0), started: time.Unix(-1, 0)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := FallbackSince(tc.seenAt, tc.started, tc.resumeSince); !got.Equal(tc.want) {
				t.Fatalf("expected %s, got %s", tc.want, got)
			}
		})
	}
}
