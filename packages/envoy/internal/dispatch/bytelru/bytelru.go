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
	dropped int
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
	c.evictToLimit()
}

func (c *Cache[K, V]) Replace(key K, value V, size int64) {
	size = max(size, int64(len(value)))
	c.mu.Lock()
	defer c.mu.Unlock()
	element, held := c.items[key]
	switch {
	case size > c.limit:
		if held {
			c.drop(element)
			c.renewIfDue()
		}
		return
	case held:
		kept := element.Value.(*entry[K, V])
		c.held += size - kept.size
		kept.value, kept.size = value, size
		c.order.MoveToFront(element)
	default:
		c.items[key] = c.order.PushFront(&entry[K, V]{key: key, value: value, size: size})
		c.held += size
	}
	c.evictToLimit()
}

func (c *Cache[K, V]) Delete(key K) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if element, held := c.items[key]; held {
		c.drop(element)
		c.renewIfDue()
	}
}

func (c *Cache[K, V]) DeleteFunc(drop func(K) bool) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	removed := 0
	for element := c.order.Front(); element != nil; {
		next := element.Next()
		if drop(element.Value.(*entry[K, V]).key) {
			c.drop(element)
			removed++
		}
		element = next
	}
	c.renewIfDue()
	return removed
}

func (c *Cache[K, V]) evictToLimit() {
	for c.held > c.limit {
		c.drop(c.order.Back())
	}
	c.renewIfDue()
}

func (c *Cache[K, V]) drop(element *list.Element) {
	dropped := c.order.Remove(element).(*entry[K, V])
	delete(c.items, dropped.key)
	c.held -= dropped.size
	c.dropped++
}

func (c *Cache[K, V]) renewIfDue() {
	if c.dropped > 0 && 2*c.dropped >= len(c.items) {
		c.renewItems()
	}
}
func (c *Cache[K, V]) renewItems() {
	items := make(map[K]*list.Element, len(c.items)+len(c.items)/4)
	for key, element := range c.items {
		items[key] = element
	}
	c.items = items
	c.dropped = 0
}

func (c *Cache[K, V]) Held() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.held
}
