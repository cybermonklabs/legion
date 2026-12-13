package pmdoc

import (
	"crypto/sha256"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

// sharedWritesText is prose with a list and a table, which writes block offsets, list markers and
// span cells into the layout.
const sharedWritesText = "# Shared writes\n\nThe outbox publishes each committed event, written beside dispatch://DOC-1.\n\n- one\n- two\n\n| a | b |\n| - | - |\n| c | d |\n"

// freshSharedWrites is an empty cache that a write holds (HoldSharedReads), as the steps of one
// write find it.
func freshSharedWrites() *sharedWriteCache {
	cache := newSharedWriteCache(sharedWriteBytes, sharedWriteEntries)
	cache.holds = 1
	return cache
}

// withSharedWrites runs write with sharedWrites replaced by cache. Its callers run alone, since the
// cache is the process's.
func withSharedWrites(cache *sharedWriteCache, write func()) {
	previous := sharedWrites.Swap(cache)
	defer sharedWrites.Store(previous)
	write()
}

// takenRender is what an upload's store renders of the tree it takes: its markdown, offsets and
// layout.
type takenRender struct {
	markdown string
	offsets  []BlockOffset
	layout   *Layout
}

func renderTaken(t *testing.T, taken *Node) takenRender {
	t.Helper()
	markdown, offsets, layout, err := RenderWithLayout(taken)
	if err != nil {
		t.Fatalf("render the taken tree: %v", err)
	}
	return takenRender{markdown: markdown, offsets: offsets, layout: layout}
}

// TestAnUploadsReadBackAndLayoutRenderShareOneSerializerWrite: the read-back's render of an
// upload's parse and the store's render of the tree it takes (docs' asUploaded) send the serializer
// the same document, so the second is answered from the first. The same tree rendered with the
// cache off answers the same markdown, offsets and layout, and takes nothing from the cache.
func TestAnUploadsReadBackAndLayoutRenderShareOneSerializerWrite(t *testing.T) {
	shared, alone := freshSharedWrites(), noSharedWrites()
	var (
		read            WrittenReadBack
		taken           *Node
		cached, written takenRender
	)
	withSharedWrites(shared, func() {
		doc, back, err := ParseWritten(sharedWritesText, nil)
		if err != nil {
			t.Fatalf("parse the upload: %v", err)
		}
		read = back
		taken = StripAnchorMarks(doc)
		StripServerOwnedAttrs(taken)
		cached = renderTaken(t, taken)
	})
	withSharedWrites(alone, func() { written = renderTaken(t, taken) })
	if shared.hits != 1 || alone.hits != 0 {
		t.Errorf("the store's render took %d answers from the cache and %d with it off, want 1 and 0", shared.hits, alone.hits)
	}
	if cached.markdown != read.Markdown {
		t.Errorf("the stored render is %q, want the read-back's %q", cached.markdown, read.Markdown)
	}
	if !reflect.DeepEqual(cached, written) {
		t.Errorf("with the cache the store's render is\n\t%+v\nwant the one the engine writes\n\t%+v", cached, written)
	}
}

func noSharedWrites() *sharedWriteCache { return newSharedWriteCache(0, 0) }

// TestARefusedWriteIsNotKept: a document the serializer refuses is written again each time, and
// refused alike each time.
func TestARefusedWriteIsNotKept(t *testing.T) {
	e, err := engine()
	if err != nil {
		t.Fatalf("start the engine: %v", err)
	}
	refused := json.RawMessage(`{"type":"doc","content":[{"type":"no_such_node"}]}`)
	cache := freshSharedWrites()
	var errs [2]error
	withSharedWrites(cache, func() {
		_, errs[0] = writeShared(e, refused)
		_, errs[1] = writeShared(e, refused)
	})
	if errs[0] == nil || errs[1] == nil || errs[0].Error() != errs[1].Error() || cache.order.Len() != 0 || cache.hits != 0 {
		t.Errorf("two writes of a refused document answered %v and %v with %d entries and %d hits, want the same refusal twice and nothing kept",
			errs[0], errs[1], cache.order.Len(), cache.hits)
	}
}

// TestAWriteUnderAnotherSchemaIsWrittenAgain: a write kept under one installed schema serves no
// write after another install, the reinstall of the first one included.
func TestAWriteUnderAnotherSchemaIsWrittenAgain(t *testing.T) {
	doc, err := Parse(sharedWritesText)
	if err != nil {
		t.Fatalf("parse the fixture: %v", err)
	}
	raw, err := doc.JSON()
	if err != nil {
		t.Fatalf("encode the fixture: %v", err)
	}
	cache := freshSharedWrites()
	write := func() {
		t.Helper()
		e, err := engine()
		if err != nil {
			t.Fatalf("start the engine: %v", err)
		}
		if _, err := writeShared(e, raw); err != nil {
			t.Fatalf("write the fixture: %v", err)
		}
	}
	withSharedWrites(cache, func() { write(); write() })
	if cache.hits != 1 {
		t.Fatalf("two writes under one manifest took %d answers from the cache, want 1", cache.hits)
	}
	restore, err := UseManifestForTest(SchemaJSON())
	if err != nil {
		t.Fatalf("install another manifest: %v", err)
	}
	withSharedWrites(cache, write)
	restore()
	withSharedWrites(cache, write)
	if cache.hits != 1 {
		t.Errorf("writes under another manifest and after reinstalling the first took %d answers from the cache in all, want the first 1", cache.hits)
	}
}

// TestSharedWriteSizeBoundsTheCache: an entry is charged its markdown and spans, an answer larger
// than the whole bound is not kept, and the oldest entry goes once the bound is passed.
func TestSharedWriteSizeBoundsTheCache(t *testing.T) {
	t.Parallel()
	answer := func(markdown string) mdengine.WriteResult {
		return mdengine.WriteResult{Markdown: markdown, Blocks: []mdengine.BlockSpan{{Path: []int{0}, From: 0, To: len(markdown)}}}
	}
	small := answer(strings.Repeat("a", 100))
	size := sharedWriteSize(small)
	if size < 100+sharedWriteOverheadBytes {
		t.Fatalf("an entry of 100 markdown bytes is charged %d, want at least its markdown and overhead", size)
	}
	cache := newSharedWriteCache(size*2, 10)
	cache.holds = 1
	key := func(name string) sharedWriteKey { return sharedWriteKey{sum: sha256.Sum256([]byte(name))} }
	cache.put(key("huge"), answer(strings.Repeat("b", int(size*3))))
	if cache.order.Len() != 0 {
		t.Fatalf("an answer past the whole bound was kept")
	}
	cache.put(key("first"), small)
	cache.put(key("second"), small)
	cache.put(key("third"), small)
	if _, ok := cache.get(key("first")); ok {
		t.Error("the oldest entry was kept past the bound")
	}
	if _, ok := cache.get(key("third")); !ok || cache.held > cache.maxBytes {
		t.Errorf("the newest entry was dropped or the cache holds %d bytes past its bound %d", cache.held, cache.maxBytes)
	}
}
