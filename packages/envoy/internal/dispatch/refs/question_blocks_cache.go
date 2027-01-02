package refs

import (
	"container/list"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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

// QuestionBlocksCache reads the question blocks of stored versions and keeps them.
type QuestionBlocksCache struct {
	*keptQuestionBlocks
	texts *doctext.Texts
}

type keptQuestionBlocks struct {
	mu          sync.RWMutex
	docs        map[string]map[int32]cachedVersionBlocks
	recency     *list.List
	bound       int64
	approxBytes int64
	testHooks   questionBlocksTestHooks
}

var defaultQuestionBlocksCache = NewQuestionBlocksCache()

func DefaultQuestionBlocksCache() *QuestionBlocksCache {
	return defaultQuestionBlocksCache
}

func NewQuestionBlocksCache() *QuestionBlocksCache {
	return &QuestionBlocksCache{keptQuestionBlocks: &keptQuestionBlocks{
		docs: map[string]map[int32]cachedVersionBlocks{}, recency: list.New(), bound: questionBlocksCacheBytes,
	}}
}

// ReadingWith is a view of c, over what c keeps, that reads a version with texts.
func (c *QuestionBlocksCache) ReadingWith(texts *doctext.Texts) *QuestionBlocksCache {
	return &QuestionBlocksCache{keptQuestionBlocks: c.keptQuestionBlocks, texts: texts}
}

func (c *QuestionBlocksCache) questionsOf(ctx context.Context, markdown string) ([]pmdoc.QuestionBlock, error) {
	c.testHooks.beforeParse()
	read, err := c.texts.Questions(ctx, markdown)
	if err != nil {
		return nil, err
	}
	return read[0], nil
}

func (c *QuestionBlocksCache) Stats() (entries int, approxBytes int64) {
	c = c.testHooks.aroundRead(c)
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.recency.Len(), c.approxBytes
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

func (c *QuestionBlocksCache) versionBlocks(ctx context.Context, doc string, number int32, stamp int64, markdown *string, keep bool, held map[int32]cachedVersionBlocks) ([]pmdoc.QuestionBlock, error) {
	if markdown != nil {
		c.testHooks.afterMarkdownRead()
		schema := pmdoc.ServedSchema()
		blocks, err := c.questionsOf(ctx, *markdown)
		if err != nil {
			return nil, fmt.Errorf("read the questions of version %d of document %s: %w", number, doc, err)
		}
		if keep {
			c.keep(doc, number, stamp, schema, blocks)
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

func estimateQuestionBlocksBytes(blocks []pmdoc.QuestionBlock) int64 {
	total := int64(cachedEntryBaseBytes)
	for _, block := range blocks {
		total += 64 + int64(len(block.ID)) + int64(len(block.CopiedFrom))
	}
	return total
}
