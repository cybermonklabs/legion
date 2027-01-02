//go:build testhooks

package refs

import (
	"cmp"
	"sync/atomic"
)

// questionBlocksTestHooks counts what a cache reads and parses. successor is the empty cache that
// the last Clear put in its place. counting is set in a successor alone: it names the hooks of the
// cache that was cleared, which count for its successors too.
type questionBlocksTestHooks struct {
	markdownReads atomic.Uint64
	blockParses   atomic.Uint64
	successor     atomic.Pointer[QuestionBlocksCache]
	counting      *questionBlocksTestHooks
}

func (h *questionBlocksTestHooks) afterMarkdownRead() { cmp.Or(h.counting, h).markdownReads.Add(1) }

func (h *questionBlocksTestHooks) beforeParse() { cmp.Or(h.counting, h).blockParses.Add(1) }

func (h *questionBlocksTestHooks) aroundRead(c *QuestionBlocksCache) *QuestionBlocksCache {
	return cmp.Or(h.successor.Load(), c)
}

// Clear puts an empty cache in the place of c for each read that begins after it. A read begun
// before it goes on with the cache it began with, so no later read is answered from what it keeps:
// after a test restore, a version and its stamp can come again with other markdown.
func (c *QuestionBlocksCache) Clear() {
	empty := NewQuestionBlocksCache()
	empty.testHooks.counting = &c.testHooks
	c.testHooks.successor.Store(empty)
}

// MarkdownReads is how many versions' markdown c took from the database.
func (c *QuestionBlocksCache) MarkdownReads() uint64 {
	return c.testHooks.markdownReads.Load()
}

// BlockParses is how many texts c parsed into question blocks.
func (c *QuestionBlocksCache) BlockParses() uint64 {
	return c.testHooks.blockParses.Load()
}

// versionTextsTestHooks is to VersionTexts what questionBlocksTestHooks is to QuestionBlocksCache.
type versionTextsTestHooks struct {
	parses    atomic.Uint64
	successor atomic.Pointer[VersionTexts]
	counting  *versionTextsTestHooks
}

func (h *versionTextsTestHooks) afterParse() { cmp.Or(h.counting, h).parses.Add(1) }

func (h *versionTextsTestHooks) aroundRead(c *VersionTexts) *VersionTexts {
	return cmp.Or(h.successor.Load(), c)
}

// Clear puts an empty cache in the place of c, as QuestionBlocksCache.Clear does. It also empties
// the one it replaces: a read begun before it looks for its version only later, and must then ask
// the store.
func (c *VersionTexts) Clear() {
	empty := &VersionTexts{}
	empty.testHooks.counting = &c.testHooks
	replaced := cmp.Or(c.testHooks.successor.Swap(empty), c)
	replaced.mu.Lock()
	defer replaced.mu.Unlock()
	clear(replaced.entries)
	replaced.order.Init()
}

// Parses is how many versions c parsed into the texts of their blocks.
func (c *VersionTexts) Parses() uint64 {
	return c.testHooks.parses.Load()
}
