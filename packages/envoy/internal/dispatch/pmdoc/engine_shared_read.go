package pmdoc

import (
	"container/list"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

// sharedReads keeps the engine's answers to strict reads (with or without a syntax tree), so the
// steps of one write that read the same Markdown under the same policy make one engine call between
// them: an upload's parse of what its caller sent, the read-back of the rendering it stores where
// that is the same text, and the measure of that rendering (MeasureDocument). Each step still
// takes the document service's steps on the answer with its own budget (readEngineSource), so
// every budget is spent as it was. Only an answer the engine gave is kept: a refusal, a stop and a
// failure are never kept, so each of them stays the reader's own.
//
// An entry is found only by everything the engine read: the exact Markdown it was sent, the policy
// apart from its element budget, whether it asked for the syntax tree, the engine, and the engine's
// schema generation, which every install moves, so a read under another block schema never finds
// it. A read without syntax may also take an entry kept with syntax, with the syntax tree and
// question blocks left off. A read with an element budget takes only an entry read with one at the
// same Server offset, with at most as many Remaining elements and at most as much parse-guard
// headroom (guardHeadroom): each of the engine's refusals passes a count over one of those two,
// so a read allowed as much or more on both would get this answer too. A read without a budget
// takes any entry, without the weight or the guard's count.
//
// The bound is sharedReadBytes of entries, each charged its Markdown, its document's JSON, its
// spans' backing arrays and strings, its question blocks, and its syntax tree's nodes, slices,
// maps and strings (sharedReadSize), and sharedReadEntries entries. The reads it shares are steps
// of one write that run back to back, so only the writes in flight at once are worth keeping. A
// longer list only holds the reads of writes that have already answered. Those reads are memory a
// room's writer would retain past each write: 200 uploads of a 25 KB spec held 30 MB under 1024
// entries (TestUploadsToARoomInUseKeepMemoryWithinTheBound). A write of the largest document keeps
// a few megabytes here between its parse and its measure, so the byte bound keeps several such
// writes in flight.
var sharedReads atomic.Pointer[sharedReadCache]

func init() { sharedReads.Store(newSharedReadCache(sharedReadBytes, sharedReadEntries)) }

const (
	sharedReadBytes   = 32 << 20
	sharedReadEntries = 8
	// sharedReadOverheadBytes is what a map slot and list element hold beyond the sharedRead struct.
	sharedReadOverheadBytes = int64(unsafe.Sizeof(sharedRead{}) + unsafe.Sizeof(list.Element{}) + 64)
)

type sharedReadKey struct {
	source     string
	policy     mdengine.ReadPolicy
	syntax     bool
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
	// holds counts the writes running that share this cache (HoldSharedReads). An answer is kept
	// only while one runs, and the cache empties once none does.
	holds int
}

func newSharedReadCache(maxBytes int64, maxEntries int) *sharedReadCache {
	return &sharedReadCache{byKey: map[sharedReadKey]*list.Element{}, order: list.New(), maxBytes: maxBytes, maxEntries: maxEntries}
}

// readShared is e.Read of source under policy, answered from sharedReads where it holds the same
// read. Its spans and question blocks are copies the caller may change; its syntax tree is shared
// and immutable, so a caller that changes it copies it first (cloneSyntax).
func readShared(e *mdengine.Engine, source string, policy mdengine.ReadPolicy, syntax bool) (mdengine.ReadResult, error) {
	if policy.TypedBlocks != mdengine.TypedBlocksStrict || policy.MintIDs {
		return e.Read(context.Background(), source, policy, syntax)
	}
	generation, generationErr := e.ReadGeneration()
	if generationErr != nil {
		return e.Read(context.Background(), source, policy, syntax)
	}
	key := sharedReadKey{source: source, policy: policy, syntax: syntax, engine: e, generation: generation}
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
	if result, ok := c.takeLocked(key, budget, false); ok {
		return result, true
	}
	if !key.syntax {
		withSyntax := key
		withSyntax.syntax = true
		if result, ok := c.takeLocked(withSyntax, budget, true); ok {
			return result, true
		}
	}
	return mdengine.ReadResult{}, false
}

func (c *sharedReadCache) takeLocked(key sharedReadKey, budget *mdengine.ElementBudget, stripSyntax bool) (mdengine.ReadResult, bool) {
	element, ok := c.byKey[key]
	if !ok {
		return mdengine.ReadResult{}, false
	}
	entry := element.Value.(*sharedRead)
	if budget != nil && (entry.budget == nil || entry.budget.Server != budget.Server ||
		entry.budget.Remaining > budget.Remaining || guardHeadroom(entry.budget) > guardHeadroom(budget)) {
		return mdengine.ReadResult{}, false
	}
	c.order.MoveToFront(element)
	result := entry.result
	result.Blocks = copySpans(result.Blocks)
	if stripSyntax {
		result.Syntax = nil
		result.AskBlocks = nil
	} else {
		result.AskBlocks = slices.Clone(result.AskBlocks)
	}
	if budget == nil {
		result.Elements = 0
		result.GuardNodes = 0
	}
	return result, true
}

// guardHeadroom is how many nodes a budgeted read may make before the engine's parse guard stops
// it (element-stop.ts): twice the write's limit, less what its earlier parses counted.
func guardHeadroom(budget *mdengine.ElementBudget) int {
	return 2*budget.Limit - budget.Nodes
}

func (c *sharedReadCache) put(key sharedReadKey, budget *mdengine.ElementBudget, result mdengine.ReadResult) {
	if c.maxEntries == 0 || c.maxBytes <= 0 {
		return
	}
	key.source = strings.Clone(key.source)
	result.Blocks = copySpans(result.Blocks)
	result.AskBlocks = slices.Clone(result.AskBlocks)
	size := sharedReadSize(key.source, result)
	if size > c.maxBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.holds == 0 {
		return
	}
	if element, ok := c.byKey[key]; ok {
		held := element.Value.(*sharedRead)
		// An entry read with a budget serves every read without one too, so it stays.
		if budget == nil && held.budget != nil {
			return
		}
		c.remove(element)
	}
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

// HoldSharedReads keeps what strict reads and whole writes share (sharedReads, sharedWrites) until
// release is called, which may be called more than once. The answers they share are steps of one
// write, so an answer is kept only while a write holds them, and both caches are emptied once no
// write does: kept past its write, a 25 KB spec's read with its syntax tree held megabytes beside
// the document's room after it had answered (TestUploadsToARoomInUseKeepMemoryWithinTheBound).
func HoldSharedReads() (release func()) {
	reads, writes := sharedReads.Load(), sharedWrites.Load()
	reads.mu.Lock()
	reads.holds++
	reads.mu.Unlock()
	writes.mu.Lock()
	writes.holds++
	writes.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			reads.mu.Lock()
			if reads.holds--; reads.holds == 0 {
				reads.byKey, reads.held = map[sharedReadKey]*list.Element{}, 0
				reads.order.Init()
			}
			reads.mu.Unlock()
			writes.mu.Lock()
			if writes.holds--; writes.holds == 0 {
				writes.byKey, writes.held = map[sharedWriteKey]*list.Element{}, 0
				writes.order.Init()
			}
			writes.mu.Unlock()
		})
	}
}

// SharedCachesForTest puts fresh, empty shared caches (sharedReads, sharedWrites) in place of the
// process's until restore is called, and answers a reader of how many answers each holds and how
// many writes hold them.
func SharedCachesForTest() (held func() (reads, writes, holds int), restore func()) {
	reads := newSharedReadCache(sharedReadBytes, sharedReadEntries)
	writes := newSharedWriteCache(sharedWriteBytes, sharedWriteEntries)
	previousReads, previousWrites := sharedReads.Swap(reads), sharedWrites.Swap(writes)
	held = func() (int, int, int) {
		reads.mu.Lock()
		readCount, holds := reads.order.Len(), reads.holds
		reads.mu.Unlock()
		writes.mu.Lock()
		writeCount := writes.order.Len()
		writes.mu.Unlock()
		return readCount, writeCount, holds
	}
	return held, func() {
		sharedReads.Store(previousReads)
		sharedWrites.Store(previousWrites)
	}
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

// cloneSyntax is a deep copy of node, for a reader that changes a syntax tree sharedReads may keep.
func cloneSyntax(node *mdengine.SyntaxNode) (*mdengine.SyntaxNode, error) {
	encoded, err := json.Marshal(node)
	if err != nil {
		return nil, err
	}
	var copied mdengine.SyntaxNode
	if err := json.Unmarshal(encoded, &copied); err != nil {
		return nil, err
	}
	return &copied, nil
}

// sharedReadSize is the heap bytes one entry retains: its Markdown, its document's JSON array,
// every span's Path and Attributes backing arrays and strings, every question block, and every
// node, slice, map and string of its syntax tree.
func sharedReadSize(source string, result mdengine.ReadResult) int64 {
	size := sharedReadOverheadBytes + int64(len(source)) + int64(cap(result.Doc))
	size += int64(cap(result.Blocks)) * int64(unsafe.Sizeof(mdengine.BlockSpan{}))
	for _, span := range result.Blocks {
		size += int64(cap(span.Path)) * int64(unsafe.Sizeof(int(0)))
		size += int64(cap(span.Attributes)) * int64(unsafe.Sizeof(mdengine.WrittenAttribute{}))
		for _, attr := range span.Attributes {
			size += int64(len(attr.Name) + len(attr.Value))
		}
	}
	size += int64(cap(result.AskBlocks)) * int64(unsafe.Sizeof(mdengine.AskBlock{}))
	for _, ask := range result.AskBlocks {
		size += int64(len(ask.ID) + len(ask.CopiedFrom))
	}
	if result.Syntax != nil {
		size += int64(unsafe.Sizeof(mdengine.SyntaxNode{})) + syntaxNodeSize(result.Syntax)
	}
	return size
}

func syntaxNodeSize(node *mdengine.SyntaxNode) int64 {
	size := int64(len(node.Type))
	size += int64(cap(node.Children)) * int64(unsafe.Sizeof(mdengine.SyntaxNode{}))
	for index := range node.Children {
		size += syntaxNodeSize(&node.Children[index])
	}
	for _, present := range []bool{node.Depth != nil, node.Start != nil} {
		if present {
			size += int64(unsafe.Sizeof(int(0)))
		}
	}
	for _, present := range []bool{node.Ordered != nil, node.Spread != nil, node.Checked != nil} {
		if present {
			size += int64(unsafe.Sizeof(false))
		}
	}
	for _, text := range []*string{node.Lang, node.Meta, node.URL, node.Alt, node.Title, node.Name, node.Label, node.Identifier, node.Value} {
		if text != nil {
			size += int64(unsafe.Sizeof("")) + int64(len(*text))
		}
	}
	if len(node.Attributes) > 0 {
		// Map table overhead plus one bucket slot per entry.
		size += 64 + int64(len(node.Attributes))*48
		for name, value := range node.Attributes {
			size += int64(len(name))
			if value != nil {
				size += int64(unsafe.Sizeof("")) + int64(len(*value))
			}
		}
	}
	size += int64(cap(node.Align)) * int64(unsafe.Sizeof((*string)(nil)))
	for _, align := range node.Align {
		if align != nil {
			size += int64(unsafe.Sizeof("")) + int64(len(*align))
		}
	}
	if node.Data != nil {
		size += syntaxFactsSize(node.Data)
	}
	return size
}

func syntaxFactsSize(facts *mdengine.SyntaxFacts) int64 {
	size := int64(unsafe.Sizeof(*facts))
	if facts.Resource != nil {
		size += int64(unsafe.Sizeof(*facts.Resource))
	}
	if facts.Fence != nil {
		size += int64(unsafe.Sizeof(*facts.Fence))
	}
	if facts.FenceLines != nil {
		size += int64(unsafe.Sizeof(*facts.FenceLines))
		if facts.FenceLines.Closing != nil {
			size += int64(unsafe.Sizeof(*facts.FenceLines.Closing))
		}
	}
	if facts.CodeSpan != nil {
		size += int64(unsafe.Sizeof(*facts.CodeSpan))
	}
	if facts.ParagraphContinuation != nil {
		size += int64(unsafe.Sizeof(*facts.ParagraphContinuation))
	}
	if facts.Marker != nil {
		size += int64(unsafe.Sizeof(*facts.Marker))
	}
	if facts.Directive != nil {
		size += int64(unsafe.Sizeof(*facts.Directive))
		if facts.Directive.Closing != nil {
			size += int64(unsafe.Sizeof(*facts.Directive.Closing))
		}
		size += int64(cap(facts.Directive.ContentStarts)) * int64(unsafe.Sizeof(int(0)))
	}
	if facts.Label != nil {
		size += int64(unsafe.Sizeof(*facts.Label))
	}
	size += int64(cap(facts.Escapes)+cap(facts.CellDelimiters)+cap(facts.ContentStarts)+cap(facts.ContentColumns)+cap(facts.ValueStarts)) * int64(unsafe.Sizeof(int(0)))
	size += int64(cap(facts.QuotePrefixes)) * int64(unsafe.Sizeof(mdengine.QuotePrefixFacts{}))
	size += int64(cap(facts.ValueLeads)) * int64(unsafe.Sizeof(mdengine.ValueLeadFacts{}))
	size += int64(cap(facts.InlineSource)) * int64(unsafe.Sizeof(mdengine.InlineSourceFact{}))
	for _, fact := range facts.InlineSource {
		size += int64(len(fact.Type) + len(fact.Marker) + len(fact.Kind))
		if fact.LabelEnd != nil {
			size += int64(unsafe.Sizeof(int(0)))
		}
	}
	return size
}
