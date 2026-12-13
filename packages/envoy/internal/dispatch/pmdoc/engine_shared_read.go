package pmdoc

import (
	"container/list"
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

// sharedReads keeps the engine's answers to strict reads that asked for no syntax tree, so the
// steps of one write that read the same Markdown under the same policy make one engine call between
// them: an upload's parse of what its caller sent, the read-back of the rendering it stores where
// that is the same text, and the measure of that rendering (MeasureDocument). Each step still
// takes the document service's steps on the answer with its own budget (readEngineSource), so
// every budget is spent as it was. Only an answer the engine gave is kept: a refusal, a stop and a
// failure are never kept, so each of them stays the reader's own.
//
// An entry is found only by everything the engine read: the exact Markdown it was sent, the policy
// apart from its element budget, and the engine's schema generation, which every install moves, so
// a read under another block schema never finds it. A read with
// an element budget takes only an entry read with one at the same Server offset and at most as many
// Remaining elements: that read got this answer, so a read allowed more would get it too. A read
// without one takes any entry, without the weight.
//
// The bound is sharedReadBytes of entries, each charged its Markdown, its document's JSON and its
// spans, and sharedReadEntries entries. A write of the largest document keeps about 2.5 MB here
// between its parse and its measure, one request apart, so the bound keeps the reads of a dozen
// such writes in flight, and the entry count keeps a stream of small reads from growing the list.
var sharedReads atomic.Pointer[sharedReadCache]

func init() { sharedReads.Store(newSharedReadCache(sharedReadBytes, sharedReadEntries)) }

const (
	sharedReadBytes   = 32 << 20
	sharedReadEntries = 1024
	// sharedReadEntryBytes is what an entry costs beyond its Markdown, its document and its spans.
	sharedReadEntryBytes = 256
	sharedReadSpanBytes  = 64
)

type sharedReadKey struct {
	source     string
	policy     mdengine.ReadPolicy
	engine     *mdengine.Engine
	generation int
}

type sharedRead struct {
	key    sharedReadKey
	result mdengine.ReadResult
	// budget is the element budget the engine read with, nil for a read without one.
	budget *mdengine.ElementBudget
	size   int64
}

type sharedReadCache struct {
	mu         sync.Mutex
	byKey      map[sharedReadKey]*list.Element
	order      *list.List
	held       int64
	maxBytes   int64
	maxEntries int
}

func newSharedReadCache(maxBytes int64, maxEntries int) *sharedReadCache {
	return &sharedReadCache{byKey: map[sharedReadKey]*list.Element{}, order: list.New(), maxBytes: maxBytes, maxEntries: maxEntries}
}

// readShared is e.Read of source under policy, answered from sharedReads where it holds the same
// read. The answer is the caller's own to change: its spans are a copy.
func readShared(e *mdengine.Engine, source string, policy mdengine.ReadPolicy, syntax bool) (mdengine.ReadResult, error) {
	if syntax || policy.TypedBlocks != mdengine.TypedBlocksStrict {
		return e.Read(context.Background(), source, policy, syntax)
	}
	generation, generationErr := e.ReadGeneration()
	if generationErr != nil {
		return e.Read(context.Background(), source, policy, syntax)
	}
	key := sharedReadKey{source: source, policy: policy, engine: e, generation: generation}
	key.policy.Elements = nil
	cache := sharedReads.Load()
	if result, ok := cache.get(key, policy.Elements); ok {
		return result, nil
	}
	result, err := e.Read(context.Background(), source, policy, syntax)
	// The engine may install A, then B, then A while a read is running; a generation is never
	// reused, so such a read cannot be kept under the wrong schema.
	if after, generationErr := e.ReadGeneration(); err == nil && generationErr == nil && after == generation {
		cache.put(key, policy.Elements, result)
	}
	return result, err
}

func (c *sharedReadCache) get(key sharedReadKey, budget *mdengine.ElementBudget) (mdengine.ReadResult, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	element, ok := c.byKey[key]
	if !ok {
		return mdengine.ReadResult{}, false
	}
	entry := element.Value.(*sharedRead)
	if budget != nil && (entry.budget == nil || entry.budget.Server != budget.Server || entry.budget.Remaining > budget.Remaining) {
		return mdengine.ReadResult{}, false
	}
	c.order.MoveToFront(element)
	result := entry.result
	result.Blocks = copySpans(result.Blocks)
	if budget == nil {
		result.Elements = 0
	}
	return result, true
}

func (c *sharedReadCache) put(key sharedReadKey, budget *mdengine.ElementBudget, result mdengine.ReadResult) {
	size := int64(len(key.source)+len(result.Doc)+sharedReadEntryBytes) + int64(sharedReadSpanBytes*len(result.Blocks))
	if size > c.maxBytes || c.maxEntries == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if element, ok := c.byKey[key]; ok {
		held := element.Value.(*sharedRead)
		// An entry read with a budget serves every read without one too, so it stays.
		if budget == nil && held.budget != nil {
			return
		}
		c.remove(element)
	}
	key.source = strings.Clone(key.source)
	result.Blocks = copySpans(result.Blocks)
	if budget != nil {
		kept := *budget
		budget = &kept
	}
	c.byKey[key] = c.order.PushFront(&sharedRead{key: key, result: result, budget: budget, size: size})
	c.held += size
	for c.held > c.maxBytes || c.order.Len() > c.maxEntries {
		c.remove(c.order.Back())
	}
}

func (c *sharedReadCache) remove(element *list.Element) {
	entry := c.order.Remove(element).(*sharedRead)
	delete(c.byKey, entry.key)
	c.held -= entry.size
}

// copySpans is spans with every span's path and attributes in slices of their own, since a read
// moves its spans' offsets in place (unshift) and its callers keep them.
func copySpans(spans []mdengine.BlockSpan) []mdengine.BlockSpan {
	if spans == nil {
		return nil
	}
	out := make([]mdengine.BlockSpan, len(spans))
	for index, span := range spans {
		span.Path = slices.Clone(span.Path)
		span.Attributes = slices.Clone(span.Attributes)
		out[index] = span
	}
	return out
}
