package audit

import (
	"testing"
	"time"
)

func TestStreamRetryDelay(t *testing.T) {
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
		{failures: 7, want: maxStreamDelay},
		{failures: 90, want: maxStreamDelay},
	}

	for _, tc := range tests {
		if got := streamRetryDelay(streamRetryBase, tc.failures); got != tc.want {
			t.Fatalf("failure %d: expected %s, got %s", tc.failures, tc.want, got)
		}
	}
	if got := streamRetryDelay(time.Hour, 1); got != maxStreamDelay {
		t.Fatalf("expected the ceiling to hold, got %s", got)
	}
}

func TestStreamSupervisorAlertsOncePerOutage(t *testing.T) {
	t.Parallel()

	var supervisor streamSupervisor
	for attempt := 1; attempt < streamFailureThreshold; attempt++ {
		if _, alert := supervisor.ended(time.Second, streamRetryBase); alert {
			t.Fatalf("expected no alert on failure %d", attempt)
		}
	}

	if _, alert := supervisor.ended(time.Second, streamRetryBase); !alert {
		t.Fatalf("expected an alert after %d consecutive failures", streamFailureThreshold)
	}
	if _, alert := supervisor.ended(time.Second, streamRetryBase); alert {
		t.Fatal("expected a single alert per outage")
	}

	if _, alert := supervisor.ended(2*stableSession, streamRetryBase); alert || supervisor.failures != 1 {
		t.Fatalf("expected a stable session to reset the counter, got %d failures", supervisor.failures)
	}
}
