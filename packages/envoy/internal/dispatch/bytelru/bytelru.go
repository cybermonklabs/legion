package bytelru

import (
	"container/list"
	"sync"
)

type byteString interface{ ~[]byte | ~string }

type entry[K comparable, V byteString] struct {
	key   K
	value V
	size  int64
}

type Cache[K comparable, V byteString] struct {
	limit int64

	mu      sync.Mutex
	held    int64
	items   map[K]*list.Element
	order   *list.List
	evicted int
}

func New[K comparable, V byteString](limit int64) *Cache[K, V] {
	return &Cache[K, V]{limit: limit, items: make(map[K]*list.Element), order: list.New()}
}

func (c *Cache[K, V]) Get(key K) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	element, held := c.items[key]
	if !held {
		var missing V
		return missing, false
	}
	c.order.MoveToFront(element)
	return element.Value.(*entry[K, V]).value, true
}

func (c *Cache[K, V]) Put(key K, value V) {
	c.PutSize(key, value, int64(len(value)))
}

func (c *Cache[K, V]) PutSize(key K, value V, size int64) {
	size = max(size, int64(len(value)))
	if size > c.limit {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if element, held := c.items[key]; held {
		c.order.MoveToFront(element)
		return
	}
	c.items[key] = c.order.PushFront(&entry[K, V]{key: key, value: value, size: size})
	c.held += size
	for c.held > c.limit {
		evicted := c.order.Remove(c.order.Back()).(*entry[K, V])
		delete(c.items, evicted.key)
		c.held -= evicted.size
		c.evicted++
	}
	if c.evicted > 0 && 2*c.evicted >= len(c.items) {
		c.renewItems()
	}
}

func (c *Cache[K, V]) DeleteFunc(drop func(K) bool) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	removed := 0
	for element := c.order.Front(); element != nil; {
		next := element.Next()
		if kept := element.Value.(*entry[K, V]); drop(kept.key) {
			c.order.Remove(element)
			delete(c.items, kept.key)
			c.held -= kept.size
			c.evicted++
			removed++
		}
		element = next
	}
	if c.evicted > 0 && 2*c.evicted >= len(c.items) {
		c.renewItems()
	}
	return removed
}

func (c *Cache[K, V]) renewItems() {
	items := make(map[K]*list.Element, len(c.items)+len(c.items)/4)
	for key, element := range c.items {
		items[key] = element
	}
	c.items = items
	c.evicted = 0
}

func (c *Cache[K, V]) Held() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.held
}
