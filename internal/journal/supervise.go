package journal

import "time"

const (
	// StableSession is how long a stream must run for its end to count as the start of a new outage.
	StableSession = time.Minute
	// FailureThreshold is the number of consecutive failed sessions after which an outage is real.
	FailureThreshold = 5
)

// Supervisor tracks how often a stream ended in a row to space out its restarts and to tell an
// outage from a single hiccup.
type Supervisor struct {
	failures int
}

// Ended records that a session which ran for ran has ended, and returns the delay before the next
// attempt, the number of consecutive failures, and whether the outage should be reported.
func (s *Supervisor) Ended(ran, base time.Duration) (time.Duration, int, bool) {
	if ran >= StableSession {
		s.failures = 0
	}
	s.failures++
	return RetryDelay(base, s.failures), s.failures, s.failures == FailureThreshold
}

// RetryDelay returns the wait before the given failure is retried: the base delay doubled for each
// earlier failure, at most one minute.
func RetryDelay(base time.Duration, failures int) time.Duration {
	return Backoff(base, failures, retryShifts, maxDelay)
}

// Backoff returns base doubled for each attempt after the first, at most maxShift times, capped at
// limit. A negative base or limit counts as zero.
func Backoff(base time.Duration, attempts, maxShift int, limit time.Duration) time.Duration {
	ceiling := max(limit, 0)
	delay := min(max(base, 0), ceiling)
	for range min(max(attempts-1, 0), maxShift) {
		if delay > ceiling/2 {
			return ceiling
		}
		delay *= 2
	}
	return delay
}

// FallbackSince returns the time a stream should resume from once its cursor proved unusable: the
// time of the last entry it read, else the time it was told to resume from, else the time the
// monitor started.
func FallbackSince(seenAt, started, resumeSince time.Time) time.Time {
	if !seenAt.IsZero() && seenAt.Unix() >= 0 {
		return seenAt
	}
	if resumeSince.IsZero() && started.Unix() >= 0 {
		return started
	}
	return resumeSince
}
