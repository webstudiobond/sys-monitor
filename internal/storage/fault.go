package storage

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"
)

type faultKey struct {
	device string
	class  errorClass
}

var overflowKey = faultKey{class: classOther}

type burstWindow struct {
	deadline time.Time
}

type fault struct {
	firstAt    time.Time
	first      string
	lastAt     time.Time
	latest     string
	next       time.Time
	seenAt     time.Time
	device     string
	firstName  string
	latestName string
	wait       time.Duration
	total      int
	unreported int
	class      errorClass
}

func (s *Sink) add(event faultEvent, at, now time.Time, missed bool) *fault {
	key := faultKey{device: event.device, class: event.class}
	if _, known := s.faults[key]; !known && len(s.faults) >= maxFaults-1 {
		key = overflowKey
		event.text = ""
	}
	current := s.faults[key]
	if current == nil {
		current = &fault{
			device:    key.device,
			class:     key.class,
			first:     event.text,
			firstName: event.name,
			firstAt:   at,
			wait:      s.gap,
		}
		s.faults[key] = current
	}
	current.latest = event.text
	current.latestName = event.name
	current.lastAt = at
	current.seenAt = now
	current.total++
	current.unreported++
	s.replaying = s.replaying || missed
	return current
}

func (s *Sink) fresh() []*fault {
	var found []*fault
	for _, current := range s.faults {
		if current.next.IsZero() {
			found = append(found, current)
		}
	}
	return sortFaults(found)
}

func (s *Sink) sweep(now time.Time) {
	var ended []*fault
	for key, current := range s.faults {
		if s.replaying || now.Sub(current.seenAt) < s.gap {
			continue
		}
		delete(s.faults, key)
		if current.unreported > 0 {
			ended = append(ended, current)
		}
	}
	if len(ended) > 0 {
		s.enqueue(sortFaults(ended), closingReport, 0, now)
	}
}

func (s *Sink) summarize(ctx context.Context, now time.Time) {
	var due []*fault
	for _, current := range s.faults {
		if current.unreported > 0 && !current.next.IsZero() && !now.Before(current.next) {
			due = append(due, current)
		}
	}
	if len(due) == 0 {
		return
	}
	sortFaults(due)
	s.enqueue(due, digestReport, 0, now)
	s.markReported(due, now, true)
	s.deliver(ctx, now)
}

func (s *Sink) markReported(faults []*fault, now time.Time, escalate bool) {
	for _, current := range faults {
		current.unreported = 0
		if escalate {
			current.wait = min(current.wait*2, maxCooldown)
		}
		current.next = now.Add(current.wait)
	}
}

func (f *fault) quoted() string {
	if f.next.IsZero() {
		return f.first
	}
	return f.latest
}

func (f *fault) volume() string {
	if f.next.IsZero() {
		return f.firstName
	}
	return f.latestName
}

func sortFaults(faults []*fault) []*fault {
	slices.SortFunc(faults, func(a, b *fault) int {
		if order := cmp.Compare(a.class, b.class); order != 0 {
			return order
		}
		return strings.Compare(a.device, b.device)
	})
	return faults
}
