// Package lru holds the gateway's stores' most recently used values, up to a bound on their bytes,
// so a replica keeps serving them while what they are stored in cannot be reached.
package lru

import (
	"container/list"
	"sync"
)

// Cache holds values up to limit bytes, as each Put states its value's size, and drops the least
// recently used past it.
type Cache[K comparable, V any] struct {
	mu    sync.Mutex
	limit int64
	bytes int64
	order *list.List // of *item[K, V], the most recently used first
	items map[K]*list.Element
}

type item[K comparable, V any] struct {
	key   K
	value V
	size  int64
}

func New[K comparable, V any](limit int64) *Cache[K, V] {
	return &Cache[K, V]{limit: limit, order: list.New(), items: map[K]*list.Element{}}
}

func (c *Cache[K, V]) Get(key K) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	element, ok := c.items[key]
	if !ok {
		var zero V
		return zero, false
	}
	c.order.MoveToFront(element)
	return element.Value.(*item[K, V]).value, true
}

// Put holds value under key in place of what key held. A value bigger than the whole limit is not
// held.
func (c *Cache[K, V]) Put(key K, value V, size int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.removeLocked(key)
	if size > c.limit {
		return
	}
	c.items[key] = c.order.PushFront(&item[K, V]{key: key, value: value, size: size})
	c.bytes += size
	for c.bytes > c.limit {
		c.removeLocked(c.order.Back().Value.(*item[K, V]).key)
	}
}

func (c *Cache[K, V]) Remove(key K) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.removeLocked(key)
}

// Used is the bytes held.
func (c *Cache[K, V]) Used() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bytes
}

func (c *Cache[K, V]) removeLocked(key K) {
	element, ok := c.items[key]
	if !ok {
		return
	}
	c.bytes -= element.Value.(*item[K, V]).size
	c.order.Remove(element)
	delete(c.items, key)
}
