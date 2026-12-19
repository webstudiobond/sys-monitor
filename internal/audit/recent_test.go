package audit

import (
	"slices"
	"testing"
	"time"
)

func TestRecentCacheRelinksMiddleEntries(t *testing.T) {
	t.Parallel()

	now := time.Now()
	cache := newRecentCache(time.Hour, 4)
	for _, identity := range []string{"oldest", "older", "newer", "newest"} {
		cache.remember(identity, now)
	}

	cache.remember("older", now.Add(time.Second))
	assertRecentOrder(t, &cache, "older", "newest", "newer", "oldest")

	if cache.contains("newer", now.Add(2*time.Hour)) {
		t.Fatal("expected the expired identity to be forgotten")
	}
	assertRecentOrder(t, &cache, "older", "newest", "oldest")
}

func assertRecentOrder(t *testing.T, cache *recentCache, want ...string) {
	t.Helper()

	var forward, backward []string
	for item := cache.head; item != nil && len(forward) <= len(want); item = item.next {
		forward = append(forward, item.identity)
	}
	for item := cache.tail; item != nil && len(backward) <= len(want); item = item.prev {
		backward = append(backward, item.identity)
	}
	if !slices.Equal(forward, want) {
		t.Fatalf("expected the recent order %v from the head, got %v", want, forward)
	}
	slices.Reverse(backward)
	if !slices.Equal(backward, want) {
		t.Fatalf("expected the recent order %v from the tail, got %v", want, backward)
	}
}
