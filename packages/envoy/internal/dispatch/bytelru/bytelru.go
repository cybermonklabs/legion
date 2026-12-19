// Package bytelru holds the byte-bounded least-recently-used cache Dispatch keeps encodings in:
// the display trees a read is shown as (pmdoc), the dashboard assets another build's tabs ask for
// (routes), the GitHub snippet route's files (api) and the answers of githubapp's conditional
// reads. The first two key by content - a hash of the markdown, a hashed build file name - so an
// entry never goes stale and only ever leaves to make room for another (PutSize). The snippet
// route also removes the entries of a repository whose authority a GitHub event ended
// (DeleteFunc). githubapp's conditional reads key by request instead - a GET's credential scope,
// its Accept and its URL - so what one key holds changes: each answer GitHub gives anew takes the
// place of the one held before (Replace), and an answer that cannot be kept takes it away
// (Delete). Either way a value, once kept, is never written to.
//
// The bound is on what each entry is charged, and the caller says what that is: Put charges a
// value its own bytes, which leaves out the value's spare capacity, the key and the entry itself,
// so it suits values that dwarf those (routes' assets); PutSize and Replace charge whatever the
// caller counts - the spare capacity of a buffer handed over, the bytes of a key a request
// spelled, a fixed cost for the entry itself (pmdoc's display trees, api's list answers,
// githubapp's conditional reads). That charge is what each package's own bound promises its
// reader.
//
// What the entry itself costs stays fixed however long the cache runs, so a fixed charge can
// cover it: the map that finds an entry is made afresh each time the cache has dropped half as
// many entries as it holds, whether it evicted them or a caller took them away (renewItems). A Go
// map keeps the slot of a deleted key as a tombstone and splits its tables rather than reuse
// every one, so the map of a cache that evicted for days would grow to several times the slots
// its live keys fill, and an entry would cost more the longer the process ran (pmdoc's
// displayCacheEntryBytes holds the measurements).
package bytelru

import (
	"container/list"
	"sync"
)

// byteString is what a cache keeps: bytes, or a string, whose bytes are as immutable as a kept
// value's must be (Get), so a value read as a string is kept with no copy.
type byteString interface{ ~[]byte | ~string }

// entry is one kept value with the key that finds it, so eviction can drop the map's entry from
// the list's own element, and what the cache charged for it, so eviction gives back exactly what
// the entry added.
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

	mu    sync.Mutex
	held  int64
	items map[K]*list.Element
	order *list.List // of *entry[K, V], the most recently used at the front
	// dropped is how many entries the cache has dropped from items since items was last made
	// (renewItems): each one evicted, taken away (Delete, DeleteFunc), or replaced by a value
	// charged past the limit (Replace). A value replaced in place keeps its slot, so it counts
	// nothing.
	dropped int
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
// content and the value under one key never changes; a caller whose value under one key does
// change keeps it with Replace.
func (c *Cache[K, V]) PutSize(key K, value V, size int64) {
	// The limit bounds the bytes of the values whatever a caller passes, so a charge under the
	// value's own length is read as that length.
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

// Replace keeps value under key charged size bytes, whatever key held before, and drops the least
// recently used entries until what is charged fits the limit. It is PutSize for a caller whose key
// names a question rather than its answer, so the value under one key changes: githubapp's
// conditional reads key by request and keep GitHub's latest answer to it. The entry key held gives
// its charge back first, so the cache counts the new charge alone and evicts by it, never by the
// sum of the two. size is read as PutSize reads it. An entry charged more than the whole limit is
// never kept, as PutSize keeps none, and the entry key held is dropped all the same: its value is
// the one the caller has just said is no longer the one to keep. The whole of it is one step
// under the cache's lock, so no reader sees the key between its two values.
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
		// The entry keeps its slot in the map and its element in the list, so a value replaced in
		// place leaves no tombstone behind (renewItems). A reader that took the old value keeps
		// it: Get hands out the value, never the entry.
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

// Delete drops the entry key holds, where it holds one, and gives back what it was charged.
func (c *Cache[K, V]) Delete(key K) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if element, held := c.items[key]; held {
		c.drop(element)
		c.renewIfDue()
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
		if drop(element.Value.(*entry[K, V]).key) {
			c.drop(element)
			removed++
		}
		element = next
	}
	c.renewIfDue()
	return removed
}

// evictToLimit drops the least recently used entries until what is charged fits the limit, then
// makes the map afresh where that is due. The caller holds the cache's lock and has just put an
// entry charged no more than the limit at the front, so the list holds at least two entries
// whenever the loop runs and its back is never that entry.
func (c *Cache[K, V]) evictToLimit() {
	for c.held > c.limit {
		c.drop(c.order.Back())
	}
	c.renewIfDue()
}

// drop takes element's entry out of the list and the map and gives back its charge, counting the
// tombstone its key leaves in the map (renewItems). The caller holds the cache's lock.
func (c *Cache[K, V]) drop(element *list.Element) {
	dropped := c.order.Remove(element).(*entry[K, V])
	delete(c.items, dropped.key)
	c.held -= dropped.size
	c.dropped++
}

// renewIfDue makes items afresh once the cache has dropped half as many entries as it holds since
// it was last made (renewItems). The caller holds the cache's lock.
func (c *Cache[K, V]) renewIfDue() {
	if c.dropped > 0 && 2*c.dropped >= len(c.items) {
		c.renewItems()
	}
}

// renewItems makes items afresh, so the slots of the keys dropped since it was last made go with
// the old map. renewIfDue calls it each time the cache has dropped half as many entries as it
// holds: one pass over the live keys for that many drops, a constant share of each put or delete,
// and the map is never more than half a turnover old. The new map is made for a quarter more keys
// than it holds, so the tombstones of the half turnover before the next renewal fill room it
// already has. Made for exactly the keys it holds, its tables split again within that half
// turnover at some sizes, and a cache of 27,000 display trees swung by 1.8 MB between one reading
// and the next. The copy holds the cache's lock: about 2 ms for 27,000 keys and 3.5 ms for 47,000
// on go1.27.3.
func (c *Cache[K, V]) renewItems() {
	items := make(map[K]*list.Element, len(c.items)+len(c.items)/4)
	for key, element := range c.items {
		items[key] = element
	}
	c.items = items
	c.dropped = 0
}

// Held is the bytes the cache's entries are charged now, which is what its limit bounds.
func (c *Cache[K, V]) Held() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.held
}
