package pmdoc

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/json"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

// sharedWrites keeps the serializer's answers to whole writes, so the steps of one write that render
// the same tree make one engine call between them: an upload's read-back renders the tree its parse
// made (documentMisread), and its store renders the same tree again for its offsets and layout
// (docs' renderTreeWithLayout). Each step still builds its own offsets and layout from its own tree
// and the answer (renderViaEngine). An entry is found only by everything the serializer read: the
// SHA-256 of the exact document JSON it was sent, the engine, and the engine's schema generation,
// so a write under another block schema never finds it. A refusal or a failure is never kept. Only
// a write with no output limit comes here (engineWrite): a write held to a ceiling asks the engine
// itself, so no kept answer is ever handed to a caller whose own limit it might pass.
//
// The bound is sharedWriteBytes of entries, each charged its Markdown and its spans
// (sharedWriteSize), and sharedWriteEntries entries. The renders it shares are steps of one write
// that run back to back, so only the writes in flight at once are worth keeping, as with
// sharedReads, whose bound gives the reason. A write of the largest document keeps about one
// megabyte here between its read-back and its store.
var sharedWrites atomic.Pointer[sharedWriteCache]

func init() { sharedWrites.Store(newSharedWriteCache(sharedWriteBytes, sharedWriteEntries)) }

const (
	sharedWriteBytes   = 16 << 20
	sharedWriteEntries = 8
	// sharedWriteOverheadBytes is what a map slot and list element hold beyond the sharedWrite struct.
	sharedWriteOverheadBytes = int64(unsafe.Sizeof(sharedWrite{}) + unsafe.Sizeof(list.Element{}) + 64)
)

type sharedWriteKey struct {
	sum        [sha256.Size]byte
	engine     *mdengine.Engine
	generation int
}

type sharedWrite struct {
	key    sharedWriteKey
	result mdengine.WriteResult
	size   int64
}

type sharedWriteCache struct {
	mu         sync.Mutex
	byKey      map[sharedWriteKey]*list.Element
	order      *list.List
	held       int64
	maxBytes   int64
	maxEntries int
	// holds counts the writes running that share this cache (HoldSharedReads).
	holds int
	// hits counts the writes answered from an entry, which the tests read.
	hits int
}

func newSharedWriteCache(maxBytes int64, maxEntries int) *sharedWriteCache {
	return &sharedWriteCache{byKey: map[sharedWriteKey]*list.Element{}, order: list.New(), maxBytes: maxBytes, maxEntries: maxEntries}
}

// writeShared is e.Write of raw, answered from sharedWrites where it holds the same write. Its spans
// are copies the caller may change.
func writeShared(e *mdengine.Engine, raw json.RawMessage) (mdengine.WriteResult, error) {
	generation, generationErr := e.ReadGeneration()
	if generationErr != nil {
		return e.Write(context.Background(), raw)
	}
	key := sharedWriteKey{sum: sha256.Sum256(raw), engine: e, generation: generation}
	cache := sharedWrites.Load()
	if result, ok := cache.get(key); ok {
		return result, nil
	}
	result, err := e.Write(context.Background(), raw)
	if after, generationErr := e.ReadGeneration(); err == nil && generationErr == nil && after == generation {
		cache.put(key, result)
	}
	return result, err
}

func (c *sharedWriteCache) get(key sharedWriteKey) (mdengine.WriteResult, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	element, ok := c.byKey[key]
	if !ok {
		return mdengine.WriteResult{}, false
	}
	c.order.MoveToFront(element)
	c.hits++
	result := element.Value.(*sharedWrite).result
	result.Blocks = copySpans(result.Blocks)
	return result, true
}

func (c *sharedWriteCache) put(key sharedWriteKey, result mdengine.WriteResult) {
	if c.maxEntries == 0 || c.maxBytes <= 0 {
		return
	}
	result.Blocks = copySpans(result.Blocks)
	size := sharedWriteSize(result)
	if size > c.maxBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.holds == 0 {
		return
	}
	if element, ok := c.byKey[key]; ok {
		c.remove(element)
	}
	c.byKey[key] = c.order.PushFront(&sharedWrite{key: key, result: result, size: size})
	c.held += size
	for c.held > c.maxBytes || c.order.Len() > c.maxEntries {
		c.remove(c.order.Back())
	}
}

func (c *sharedWriteCache) remove(element *list.Element) {
	entry := c.order.Remove(element).(*sharedWrite)
	delete(c.byKey, entry.key)
	c.held -= entry.size
}

// sharedWriteSize is the heap bytes one entry retains: its Markdown and every span's Path and
// Attributes backing arrays and strings.
func sharedWriteSize(result mdengine.WriteResult) int64 {
	size := sharedWriteOverheadBytes + int64(len(result.Markdown))
	size += int64(cap(result.Blocks)) * int64(unsafe.Sizeof(mdengine.BlockSpan{}))
	for _, span := range result.Blocks {
		size += int64(cap(span.Path)) * int64(unsafe.Sizeof(int(0)))
		size += int64(cap(span.Attributes)) * int64(unsafe.Sizeof(mdengine.WrittenAttribute{}))
		for _, attr := range span.Attributes {
			size += int64(len(attr.Name) + len(attr.Value))
		}
	}
	return size
}
