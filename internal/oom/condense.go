package oom

import (
	"crypto/rand"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/notify"
)

const (
	digestListSize = 5
	digestPathSize = 64
)

type killWindow struct {
	deadline time.Time
	batch    batch
	size     time.Duration
}

type batch struct {
	firstAt  time.Time
	lastAt   time.Time
	id       string
	latest   []*kill
	total    int
	downtime time.Duration
}

func (b *batch) add(event *kill) {
	if b.total == 0 {
		b.firstAt = event.at
		b.id = rand.Text()
	}
	b.total++
	b.keep(event)
}

func (b *batch) keep(event *kill) {
	if event.at.After(b.lastAt) {
		b.lastAt = event.at
	}
	if len(b.latest) < digestListSize {
		b.latest = append(b.latest, event)
		return
	}
	copy(b.latest, b.latest[1:])
	b.latest[len(b.latest)-1] = event
}

func (b *batch) absorb(other *batch) {
	if other.firstAt.Before(b.firstAt) {
		b.firstAt = other.firstAt
	}
	b.total += other.total
	b.downtime = max(b.downtime, other.downtime)
	for _, event := range other.latest {
		b.keep(event)
	}
}

type missedKills struct {
	first *kill
	rest  batch
}

func (m *missedKills) add(event *kill) {
	if m.first == nil {
		m.first = event
		return
	}
	m.rest.add(event)
}

type outbox struct {
	head     *notify.Message
	digest   *batch
	retryAt  time.Time
	attempts int
}

func (o *outbox) empty() bool {
	return o.head == nil && o.digest == nil
}

func (o *outbox) offer(message notify.Message, event *kill) {
	if o.empty() {
		o.head = &message
		return
	}
	if o.digest == nil {
		o.digest = &batch{}
	}
	o.digest.add(event)
}

func (o *outbox) merge(pending *batch) {
	if o.digest == nil {
		o.digest = pending
		return
	}
	o.digest.absorb(pending)
}

func (o *outbox) next(server string, now time.Time) notify.Message {
	if o.head != nil {
		return *o.head
	}
	return digestMessage(server, o.digest, now)
}

func (o *outbox) pop() {
	if o.head != nil {
		o.head = nil
		return
	}
	o.digest = nil
}
