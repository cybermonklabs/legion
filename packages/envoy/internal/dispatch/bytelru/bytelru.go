// Package bytelru holds the byte-bounded least-recently-used cache Dispatch keeps immutable
// encodings in: the display trees a read is shown as (pmdoc), the dashboard assets another
// build's tabs ask for (routes) and the GitHub snippet route's files (api). The first two key by
// content - a hash of the markdown, a hashed build file name - so an entry never goes stale and
// only ever leaves to make room for another. The snippet route also removes the entries of a
// repository whose authority a GitHub event ended (DeleteFunc).
//
// The bound is on what each entry is charged, and the caller says what that is: Put charges a
// value its own bytes, which leaves out the value's spare capacity, the key and the entry itself,
// so it suits values that dwarf those (routes' assets); PutSize charges whatever the caller
// counts - the spare capacity of a buffer handed over, the bytes of a key a request spelled, a
// fixed cost for the entry itself (pmdoc's display trees, api's list answers). That charge is what
// each package's own bound promises its reader.
//
// What the entry itself costs stays fixed however long the cache runs, so a fixed charge can
// cover it: the map that finds an entry is made afresh each time the cache has evicted half as
// many entries as it holds (PutSize). A Go map keeps the slot of a deleted key as a tombstone and
// splits its tables rather than reuse every one, so the map of a cache that evicted for days
// would grow to several times the slots its live keys fill, and an entry would cost more the
// longer the process ran (pmdoc's displayCacheEntryBytes holds the measurements).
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

// Cache is the values kept by their key, least recently used first out, holding at most the
// limit it was made with. Every method takes the cache's lock, so one cache serves every
// goroutine of a process.
type Cache[K comparable, V byteString] struct {
	limit int64

	mu      sync.Mutex
	held    int64
	items   map[K]*list.Element
	order   *list.List
	evicted int
}

// New is an empty cache charging at most limit bytes of entries.
func New[K comparable, V byteString](limit int64) *Cache[K, V] {
	return &Cache[K, V]{limit: limit, items: make(map[K]*list.Element), order: list.New()}
}

// Get is the value kept under key, marked the most recently used. The value is shared, never
// copied: a caller must not write to it.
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

// Put keeps value under key, charged the value's own bytes. A caller whose entry holds more than
// that - a key of its own bytes, a buffer with capacity past its length - charges it with
// PutSize.
func (c *Cache[K, V]) Put(key K, value V) {
	c.PutSize(key, value, int64(len(value)))
}

// PutSize keeps value under key charged size bytes, and drops the least recently used entries
// until what is charged fits the limit. size is what the entry really costs this process, which
// is never less than the value's own bytes and is often more. An entry charged more than the
// whole limit is never kept, so one enormous one cannot empty the cache for everybody else; that
// same bound leaves the list holding at least two entries whenever the eviction loop runs, so its
// back is always an entry. A key already held is only marked used again, since a caller keys by
// content and the value under one key never changes.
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

// DeleteFunc removes every entry whose key drop reports true, gives back what each was charged,
// and answers how many it removed. It reads every entry once under the cache's lock, so a caller
// calls it for a rare event, never on each read. drop must not call the cache.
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

// Held is the bytes the cache's entries are charged now, which is what its limit bounds.
func (c *Cache[K, V]) Held() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.held
}
