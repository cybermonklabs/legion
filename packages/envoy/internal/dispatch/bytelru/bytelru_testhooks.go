//go:build testhooks

package bytelru

import "container/list"

// ClearForTest drops every entry, under the cache's lock, so the cache holds nothing, as New
// leaves it: the test reset hook empties a process's caches of what the database it emptied had
// made them keep (package api's resetCachesForTest).
func (c *Cache[K, V]) ClearForTest() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.items = make(map[K]*list.Element)
	c.order.Init()
	c.held = 0
	c.evicted = 0
}
