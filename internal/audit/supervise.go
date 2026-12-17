package audit

import "time"

const (
	streamFailureThreshold = 5
	stableSession          = time.Minute
	maxStreamShift         = 6
	maxStreamDelay         = time.Minute
)

type streamSupervisor struct {
	failures int
}

func (s *streamSupervisor) ended(ran, base time.Duration) (time.Duration, bool) {
	if ran >= stableSession {
		s.failures = 0
	}
	s.failures++
	return streamRetryDelay(base, s.failures), s.failures == streamFailureThreshold
}

func streamRetryDelay(base time.Duration, failures int) time.Duration {
	return exponentialBackoff(base, failures, maxStreamShift, maxStreamDelay)
}

func exponentialBackoff(base time.Duration, attempts, maxShift int, limit time.Duration) time.Duration {
	delay := base
	for range min(max(attempts-1, 0), maxShift) {
		delay *= 2
	}
	return min(delay, limit)
}
