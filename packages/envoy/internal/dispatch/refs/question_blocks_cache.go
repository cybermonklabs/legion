package refs

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

const cachedEntryBaseBytes = 120

type cachedVersionBlocks struct {
	stamp  int64
	schema pmdoc.Schema
	blocks []pmdoc.QuestionBlock
	bytes  int64
}

type QuestionBlocksCache struct {
	mu          sync.RWMutex
	docs        map[string]map[int32]cachedVersionBlocks
	entries     int
	approxBytes int64

	markdownReads atomic.Uint64
	blockParses   atomic.Uint64
}

var defaultQuestionBlocksCache = NewQuestionBlocksCache()

func DefaultQuestionBlocksCache() *QuestionBlocksCache {
	return defaultQuestionBlocksCache
}

func NewQuestionBlocksCache() *QuestionBlocksCache {
	return &QuestionBlocksCache{
		docs: map[string]map[int32]cachedVersionBlocks{},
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
	return c.entries, c.approxBytes
}

func (c *QuestionBlocksCache) recordMarkdownRead() {
	c.markdownReads.Add(1)
}

func (c *QuestionBlocksCache) recordParse() {
	c.blockParses.Add(1)
}

func (c *QuestionBlocksCache) snapshot(doc string, schema pmdoc.Schema) ([]int32, []int64, map[int32]cachedVersionBlocks) {
	c.mu.RLock()
	vers := c.docs[doc]
	numbers := make([]int32, 0, len(vers))
	for number, entry := range vers {
		if entry.schema == schema {
			numbers = append(numbers, number)
		}
	}
	if len(numbers) == 0 {
		c.mu.RUnlock()
		return []int32{}, []int64{}, nil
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
	return numbers, stamps, held
}

func (c *QuestionBlocksCache) versionBlocks(doc string, number int32, stamp int64, markdown *string, keep bool, held map[int32]cachedVersionBlocks) ([]pmdoc.QuestionBlock, error) {
	if markdown != nil {
		c.recordMarkdownRead()
		c.recordParse()
		schema := pmdoc.ServedSchema()
		blocks := pmdoc.QuestionBlocks(*markdown)
		if keep {
			c.keep(doc, number, stamp, schema, blocks)
		}
		return blocks, nil
	}
	entry, ok := held[number]
	if !ok || entry.stamp != stamp {
		return nil, fmt.Errorf("question map cache missed bound version (%d, %d) for document %s", number, stamp, doc)
	}
	return entry.blocks, nil
}

func (c *QuestionBlocksCache) keep(doc string, number int32, stamp int64, schema pmdoc.Schema, blocks []pmdoc.QuestionBlock) {
	size := estimateQuestionBlocksBytes(blocks)
	c.mu.Lock()
	defer c.mu.Unlock()
	if pmdoc.ServedSchema() != schema {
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
		c.approxBytes -= prev.bytes
	} else {
		c.entries++
	}
	vers[number] = cachedVersionBlocks{
		stamp:  stamp,
		schema: schema,
		blocks: detachedQuestionBlocks(blocks),
		bytes:  size,
	}
	c.approxBytes += size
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
	vers, exists := c.docs[doc]
	if !exists {
		return
	}
	for _, entry := range vers {
		c.approxBytes -= entry.bytes
	}
	c.entries -= len(vers)
	delete(c.docs, doc)
}

func estimateQuestionBlocksBytes(blocks []pmdoc.QuestionBlock) int64 {
	total := int64(cachedEntryBaseBytes)
	for _, block := range blocks {
		total += 64 + int64(len(block.ID)) + int64(len(block.CopiedFrom))
	}
	return total
}
