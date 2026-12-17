package audit

import (
	"context"
	"crypto/rand"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/notify"
)

const (
	maxSendShift = 6
	maxSendDelay = 5 * time.Minute
	queueLimit   = 64
	recentLimit  = 1024
)

type loginBatch struct {
	firstAt time.Time
	id      string
	latest  []*missedLogin
	total   int
}

func (b *loginBatch) add(item *missedLogin) {
	if b.total == 0 {
		b.firstAt = item.at
		b.id = rand.Text()
	}
	b.total++
	if len(b.latest) < summaryListLimit {
		b.latest = append(b.latest, item)
		return
	}
	copy(b.latest, b.latest[1:])
	b.latest[len(b.latest)-1] = item
}

type staged struct {
	message  *notify.Message
	backlog  *loginBatch
	overflow *loginBatch
	cursor   string
	identity string
}

type missedLogin struct {
	current  *login
	at       time.Time
	cursor   string
	identity string
}

type recentEntry struct {
	prev     *recentEntry
	next     *recentEntry
	at       time.Time
	identity string
}

type recentCache struct {
	entries map[string]*recentEntry
	head    *recentEntry
	tail    *recentEntry
	window  time.Duration
	limit   int
}

func newRecentCache(window time.Duration, limit int) recentCache {
	return recentCache{
		entries: make(map[string]*recentEntry),
		window:  window,
		limit:   limit,
	}
}

func (c *recentCache) contains(identity string, now time.Time) bool {
	if c.window <= 0 || identity == "" {
		return false
	}
	item, found := c.entries[identity]
	if !found {
		return false
	}
	if now.Sub(item.at) >= c.window {
		c.remove(item)
		return false
	}
	return true
}

func (c *recentCache) remember(identity string, now time.Time) {
	if c.window <= 0 || identity == "" || c.limit <= 0 {
		return
	}
	if item, found := c.entries[identity]; found {
		item.at = now
		c.unlink(item)
		c.pushFront(item)
		return
	}
	for c.tail != nil && now.Sub(c.tail.at) >= c.window {
		c.remove(c.tail)
	}
	if len(c.entries) >= c.limit && c.tail != nil {
		c.remove(c.tail)
	}
	item := &recentEntry{identity: identity, at: now}
	c.entries[identity] = item
	c.pushFront(item)
}

func (c *recentCache) remove(item *recentEntry) {
	c.unlink(item)
	delete(c.entries, item.identity)
}

func (c *recentCache) unlink(item *recentEntry) {
	if item.prev != nil {
		item.prev.next = item.next
	} else {
		c.head = item.next
	}
	if item.next != nil {
		item.next.prev = item.prev
	} else {
		c.tail = item.prev
	}
	item.prev = nil
	item.next = nil
}

func (c *recentCache) pushFront(item *recentEntry) {
	item.prev = nil
	item.next = c.head
	if c.head != nil {
		c.head.prev = item
	} else {
		c.tail = item
	}
	c.head = item
}

type pipeline struct {
	server    string
	seen      string
	acked     string
	persisted string
	queue     []staged
	seenAt    time.Time
	recent    recentCache
	attempts  int
}

func newPipeline(server, acked string, repeat time.Duration) *pipeline {
	return &pipeline{
		recent:    newRecentCache(repeat, recentLimit),
		server:    server,
		seen:      acked,
		acked:     acked,
		persisted: acked,
	}
}

func sendRetryDelay(base time.Duration, attempts int) time.Duration {
	return exponentialBackoff(base, attempts, maxSendShift, maxSendDelay)
}

func (p *pipeline) observe(cursor string, at time.Time) {
	p.seen = cursor
	if !at.IsZero() && at.Unix() >= 0 {
		p.seenAt = at
	}
}

func (p *pipeline) resetCursor() {
	p.seen = ""
	p.acked = ""
	p.persisted = ""
}

func (p *pipeline) skip() {
	if len(p.queue) == 0 {
		p.acked = p.seen
		return
	}
	p.queue[len(p.queue)-1].cursor = p.seen
}

func (p *pipeline) takeLogin(detected *login, at, now time.Time) {
	identity := detected.identity()
	if !p.repeatable(identity, now) {
		p.skip()
		return
	}
	if len(p.queue) >= queueLimit || p.tailIsOverflow() {
		p.foldOverflow(&missedLogin{current: detected, at: at, cursor: p.seen, identity: identity})
		return
	}
	message := loginMessage(p.server, detected, at, now)
	message.ID = rand.Text()
	p.queue = append(p.queue, staged{message: &message, identity: identity, cursor: p.seen})
}

func (p *pipeline) tailIsOverflow() bool {
	return len(p.queue) > 0 && p.queue[len(p.queue)-1].overflow != nil
}

func (p *pipeline) foldOverflow(item *missedLogin) {
	if p.tailIsOverflow() {
		tail := &p.queue[len(p.queue)-1]
		tail.overflow.add(item)
		tail.cursor = p.seen
		return
	}
	batch := &loginBatch{}
	batch.add(item)
	p.queue = append(p.queue, staged{overflow: batch, cursor: p.seen})
}

func (p *pipeline) deferLogin(item *missedLogin, now time.Time) {
	if !p.repeatable(item.identity, now) {
		p.skip()
		return
	}
	item.cursor = p.seen
	if len(p.queue) > 0 && p.queue[len(p.queue)-1].backlog != nil {
		tail := &p.queue[len(p.queue)-1]
		tail.backlog.add(item)
		tail.cursor = p.seen
		return
	}
	batch := &loginBatch{}
	batch.add(item)
	p.queue = append(p.queue, staged{backlog: batch, cursor: p.seen})
}

func (p *pipeline) deliver(ctx context.Context, notifier notify.Notifier, now time.Time) (bool, error) {
	delivered := false
	for len(p.queue) > 0 && p.queue[0].backlog == nil {
		head := p.queue[0]
		message, sendable := p.messageFor(head, now)
		if sendable {
			if err := notifier.Send(ctx, message); err != nil {
				p.attempts++
				return delivered, fmt.Errorf("deliver notification: %w", err)
			}
			p.attempts = 0
			p.recent.remember(head.identity, now)
			delivered = true
		}
		p.popFront()
		p.acked = head.cursor
	}
	return delivered, nil
}

func (p *pipeline) messageFor(head staged, now time.Time) (notify.Message, bool) {
	if head.overflow != nil {
		msg := overflowMessage(p.server, head.overflow, now)
		msg.ID = head.overflow.id + "_" + strconv.Itoa(head.overflow.total)
		return msg, true
	}
	if head.message == nil || !p.repeatable(head.identity, now) {
		return notify.Message{}, false
	}
	return *head.message, true
}

func (p *pipeline) popFront() {
	p.queue[0] = staged{}
	p.queue = p.queue[1:]
	if len(p.queue) == 0 {
		p.queue = nil
	}
}

func (p *pipeline) settle(downtime time.Duration, now time.Time) {
	index := slices.IndexFunc(p.queue, func(item staged) bool {
		return item.backlog != nil
	})
	if index < 0 {
		return
	}
	entry := p.queue[index]
	batch := entry.backlog
	if batch.total <= individualLimit && downtime <= individualDowntime {
		expanded := make([]staged, 0, len(batch.latest))
		for _, item := range batch.latest {
			message := loginMessage(p.server, item.current, item.at, now)
			message.ID = rand.Text()
			expanded = append(expanded, staged{message: &message, identity: item.identity, cursor: item.cursor})
		}
		expanded[len(expanded)-1].cursor = entry.cursor
		p.queue = slices.Replace(p.queue, index, index+1, expanded...)
		return
	}
	message := summaryMessage(p.server, downtime, batch, now)
	message.ID = rand.Text()
	p.queue[index] = staged{message: &message, cursor: entry.cursor}
}

func (p *pipeline) repeatable(identity string, now time.Time) bool {
	return !p.recent.contains(identity, now)
}
