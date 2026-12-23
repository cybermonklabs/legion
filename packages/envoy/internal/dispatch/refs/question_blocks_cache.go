package refs

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const cachedEntryBaseBytes = 120

type cachedVersionBlocks struct {
	stamp  int64
	blocks []pmdoc.QuestionBlock
	bytes  int64
}

// QuestionBlocksCache keeps each document version's parsed question blocks (pmdoc.QuestionBlocks)
// by (artifact_id, version number) alongside that version's markdown stamp from
// question_version_revisions, so a later question-map read of an unchanged version reads no
// markdown from Postgres and scans no line.
//
// Rules:
//   - Only versions with non-null markdown are kept.
//   - An entry is replaced only when a read finds its version number at a strictly higher stamp.
//   - A read whose snapshot shows a lower stamp than the kept one parses its own markdown and keeps
//     nothing.
//   - A read that finds no artifacts row drops every kept entry for that document.
//   - Nothing else is evicted, so every later read of any version a process has read (including an
//     older version returned to after a newer one is deleted) hits the cache.
//   - Only parsed directives are kept, never asks or visibility answers, so each reader's access
//     stays in the SQL that reads the asks.
type QuestionBlocksCache struct {
	mu          sync.RWMutex
	docs        map[string]map[int32]cachedVersionBlocks
	entries     int
	approxBytes int64

	markdownReads atomic.Uint64
	blockParses   atomic.Uint64
}

var defaultQuestionBlocksCache = NewQuestionBlocksCache()

// DefaultQuestionBlocksCache is the process-wide parsed-blocks cache: the one the index-time
// resolver's question-map reads use, and the one a server's QuestionMap reads hand over.
func DefaultQuestionBlocksCache() *QuestionBlocksCache {
	return defaultQuestionBlocksCache
}

// NewQuestionBlocksCache returns an empty parsed-blocks cache of its own, for tests that isolate
// one process's cache from another's.
func NewQuestionBlocksCache() *QuestionBlocksCache {
	return &QuestionBlocksCache{
		docs: map[string]map[int32]cachedVersionBlocks{},
	}
}

// MarkdownReads is the number of non-null markdown values returned by question-map statements
// against c.
func (c *QuestionBlocksCache) MarkdownReads() uint64 {
	return c.markdownReads.Load()
}

// BlockParses is the number of pmdoc.QuestionBlocks calls made by question-map reads against c.
func (c *QuestionBlocksCache) BlockParses() uint64 {
	return c.blockParses.Load()
}

// Stats reports the number of cached (document, version) entries and their estimated size in bytes.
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

func (c *QuestionBlocksCache) snapshot(doc string) ([]int32, []int64, map[int32]cachedVersionBlocks) {
	c.mu.RLock()
	vers := c.docs[doc]
	if len(vers) == 0 {
		c.mu.RUnlock()
		return []int32{}, []int64{}, nil
	}
	numbers := make([]int32, 0, len(vers))
	for number := range vers {
		numbers = append(numbers, number)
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
		blocks := pmdoc.QuestionBlocks(*markdown)
		if keep {
			c.keep(doc, number, stamp, blocks)
		}
		return blocks, nil
	}
	entry, ok := held[number]
	if !ok || entry.stamp != stamp {
		return nil, fmt.Errorf("question map cache missed bound version (%d, %d) for document %s", number, stamp, doc)
	}
	return entry.blocks, nil
}

func (c *QuestionBlocksCache) keep(doc string, number int32, stamp int64, blocks []pmdoc.QuestionBlock) {
	size := estimateQuestionBlocksBytes(blocks)
	c.mu.Lock()
	defer c.mu.Unlock()
	vers := c.docs[doc]
	if vers == nil {
		vers = map[int32]cachedVersionBlocks{}
		c.docs[doc] = vers
	}
	if prev, exists := vers[number]; exists {
		if stamp <= prev.stamp {
			return
		}
		c.approxBytes -= prev.bytes
	} else {
		c.entries++
	}
	vers[number] = cachedVersionBlocks{
		stamp:  stamp,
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
