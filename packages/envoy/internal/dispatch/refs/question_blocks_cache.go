package refs

import (
	"container/list"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

const (
	questionBlocksCacheBytes = 32 << 20
	cachedEntryBaseBytes     = 800
)

type cachedVersionBlocks struct {
	stamp  int64
	schema pmdoc.Schema
	blocks []pmdoc.QuestionBlock
	bytes  int64
	used   *list.Element
}

type cachedVersion struct {
	doc    string
	number int32
}

type QuestionBlocksCache struct {
	mu          sync.RWMutex
	docs        map[string]map[int32]cachedVersionBlocks
	recency     *list.List
	bound       int64
	approxBytes int64
	// generation counts the calls of Clear. A read takes it with its snapshot, before it reads any
	// markdown, and keep keeps the read's blocks only while it is the same: after a test restore, a
	// version and its stamp can come again with other markdown.
	generation uint64

	markdownReads atomic.Uint64
	blockParses   atomic.Uint64
}

var defaultQuestionBlocksCache = NewQuestionBlocksCache()

func DefaultQuestionBlocksCache() *QuestionBlocksCache {
	return defaultQuestionBlocksCache
}

func NewQuestionBlocksCache() *QuestionBlocksCache {
	return &QuestionBlocksCache{
		docs: map[string]map[int32]cachedVersionBlocks{}, recency: list.New(), bound: questionBlocksCacheBytes,
	}
}

func (c *QuestionBlocksCache) MarkdownReads() uint64 {
	return c.markdownReads.Load()
}

func (c *QuestionBlocksCache) BlockParses() uint64 {
	return c.blockParses.Load()
}

func (c *QuestionBlocksCache) Stats() (entries int, approxBytes int64) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.recency.Len(), c.approxBytes
}

func (c *QuestionBlocksCache) recordMarkdownRead() {
	c.markdownReads.Add(1)
}

func (c *QuestionBlocksCache) recordParse() {
	c.blockParses.Add(1)
}

func (c *QuestionBlocksCache) snapshot(doc string, schema pmdoc.Schema) ([]int32, []int64, map[int32]cachedVersionBlocks, uint64) {
	c.mu.RLock()
	generation := c.generation
	vers := c.docs[doc]
	numbers := make([]int32, 0, len(vers))
	for number, entry := range vers {
		if entry.schema == schema {
			numbers = append(numbers, number)
		}
	}
	if len(numbers) == 0 {
		c.mu.RUnlock()
		return []int32{}, []int64{}, nil, generation
	}
	slices.Sort(numbers)
	stamps := make([]int64, len(numbers))
	held := make(map[int32]cachedVersionBlocks, len(numbers))
	for index, number := range numbers {
		entry := vers[number]
		stamps[index] = entry.stamp
		held[number] = entry
	}
	c.mu.RUnlock()
	return numbers, stamps, held, generation
}

// versionBlocks answers the blocks of a version: parsed from markdown where the read has it, else
// the ones held in the read's snapshot. generation is the one the snapshot was taken at.
func (c *QuestionBlocksCache) versionBlocks(doc string, number int32, stamp int64, markdown *string, keep bool, held map[int32]cachedVersionBlocks, generation uint64) ([]pmdoc.QuestionBlock, error) {
	if markdown != nil {
		c.recordMarkdownRead()
		c.recordParse()
		schema := pmdoc.ServedSchema()
		blocks := pmdoc.QuestionBlocks(*markdown)
		if keep {
			c.keep(doc, number, stamp, schema, blocks, generation)
		}
		return blocks, nil
	}
	entry, ok := held[number]
	if !ok || entry.stamp != stamp {
		return nil, fmt.Errorf("question map cache missed bound version (%d, %d) for document %s", number, stamp, doc)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.recency.MoveToFront(entry.used)
	return entry.blocks, nil
}

// keep keeps blocks unless Clear ran after the read took generation, or the served schema is no
// longer the one the blocks were parsed under.
func (c *QuestionBlocksCache) keep(doc string, number int32, stamp int64, schema pmdoc.Schema, blocks []pmdoc.QuestionBlock, generation uint64) {
	size := estimateQuestionBlocksBytes(blocks)
	c.mu.Lock()
	defer c.mu.Unlock()
	if generation != c.generation || pmdoc.ServedSchema() != schema {
		return
	}
	vers := c.docs[doc]
	if vers == nil {
		vers = map[int32]cachedVersionBlocks{}
		c.docs[doc] = vers
	}
	if prev, exists := vers[number]; exists {
		if prev.schema == schema && stamp <= prev.stamp {
			return
		}
		c.recency.Remove(prev.used)
		c.approxBytes -= prev.bytes
	}
	vers[number] = cachedVersionBlocks{
		stamp:  stamp,
		schema: schema,
		blocks: detachedQuestionBlocks(blocks),
		bytes:  size,
		used:   c.recency.PushFront(cachedVersion{doc: doc, number: number}),
	}
	c.approxBytes += size
	for c.approxBytes > c.bound {
		c.drop(c.recency.Back())
	}
}

func (c *QuestionBlocksCache) drop(used *list.Element) {
	version := c.recency.Remove(used).(cachedVersion)
	vers := c.docs[version.doc]
	c.approxBytes -= vers[version.number].bytes
	delete(vers, version.number)
	if len(vers) == 0 {
		delete(c.docs, version.doc)
	}
}

func detachedQuestionBlocks(blocks []pmdoc.QuestionBlock) []pmdoc.QuestionBlock {
	detached := make([]pmdoc.QuestionBlock, len(blocks))
	for index, block := range blocks {
		detached[index] = pmdoc.QuestionBlock{ID: strings.Clone(block.ID), CopiedFrom: strings.Clone(block.CopiedFrom)}
	}
	return detached
}

func (c *QuestionBlocksCache) dropDocument(doc string) {
	c.mu.RLock()
	_, exists := c.docs[doc]
	c.mu.RUnlock()
	if !exists {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, entry := range c.docs[doc] {
		c.drop(entry.used)
	}
}

// Clear removes cached blocks whose document versions can recur after a test restore, and keeps
// none that a read begun before it parses after it (keep).
func (c *QuestionBlocksCache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	c.docs = map[string]map[int32]cachedVersionBlocks{}
	c.recency = list.New()
	c.approxBytes = 0
}

func estimateQuestionBlocksBytes(blocks []pmdoc.QuestionBlock) int64 {
	total := int64(cachedEntryBaseBytes)
	for _, block := range blocks {
		total += 64 + int64(len(block.ID)) + int64(len(block.CopiedFrom))
	}
	return total
}
