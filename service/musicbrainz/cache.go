package musicbrainz

import (
	"container/list"
	"sync"
	"time"
)

type cacheItem[V any] struct {
	key       string
	value     V
	expiresAt time.Time
	elem      *list.Element
}

// ttlCache is a bounded, concurrency-safe O(1) LRU cache with per-entry TTL.
type ttlCache[V any] struct {
	mu      sync.Mutex
	maxSize int
	ttl     time.Duration
	items   map[string]*cacheItem[V]
	order   *list.List
}

func newTTLCache[V any](maxSize int, ttl time.Duration) *ttlCache[V] {
	if maxSize <= 0 {
		maxSize = 1
	}
	return &ttlCache[V]{
		maxSize: maxSize,
		ttl:     ttl,
		items:   make(map[string]*cacheItem[V], maxSize),
		order:   list.New(),
	}
}

func (c *ttlCache[V]) get(key string) (V, bool) {
	var zero V
	if c == nil {
		return zero, false
	}
	now := time.Now().UTC()

	c.mu.Lock()
	defer c.mu.Unlock()

	item, ok := c.items[key]
	if !ok {
		return zero, false
	}
	if !now.Before(item.expiresAt) {
		c.removeItem(item)
		return zero, false
	}
	c.order.MoveToFront(item.elem)
	return item.value, true
}

func (c *ttlCache[V]) set(key string, val V) {
	if c == nil {
		return
	}
	now := time.Now().UTC()

	c.mu.Lock()
	defer c.mu.Unlock()

	if item, ok := c.items[key]; ok {
		item.value = val
		item.expiresAt = now.Add(c.ttl)
		c.order.MoveToFront(item.elem)
		return
	}

	// Opportunistically trim expired tail entries, then evict oldest-used while at capacity.
	for range 8 {
		back := c.order.Back()
		if back == nil {
			break
		}
		tail := back.Value.(*cacheItem[V])
		if now.Before(tail.expiresAt) {
			break
		}
		c.removeItem(tail)
	}
	for len(c.items) >= c.maxSize {
		back := c.order.Back()
		if back == nil {
			break
		}
		c.removeItem(back.Value.(*cacheItem[V]))
	}

	item := &cacheItem[V]{
		key:       key,
		value:     val,
		expiresAt: now.Add(c.ttl),
	}
	item.elem = c.order.PushFront(item)
	c.items[key] = item
}

func (c *ttlCache[V]) removeItem(item *cacheItem[V]) {
	c.order.Remove(item.elem)
	delete(c.items, item.key)
}
