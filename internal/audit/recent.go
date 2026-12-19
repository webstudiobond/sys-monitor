package audit

import "time"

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
