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

func freshSharedWrites() *sharedWriteCache {
	return newSharedWriteCache(sharedWriteBytes, sharedWriteEntries)
}

// withSharedWrites runs write with sharedWrites replaced by cache. Its callers run alone, since the
// cache is the process's.
func withSharedWrites(cache *sharedWriteCache, write func()) {
	previous := sharedWrites.Swap(cache)
	defer sharedWrites.Store(previous)
	write()
}

// uploadRenders is what an upload's parse renders of markdown for its read-back, and what its
// store renders of the tree it takes (docs' asUploaded) with its offsets and layout.
type uploadRenders struct {
	readBack, stored string
	offsets          []BlockOffset
	layout           *Layout
}

func renderUpload(t *testing.T, markdown string) uploadRenders {
	t.Helper()
	doc, read, err := ParseWritten(markdown, nil)
	if err != nil {
		t.Fatalf("parse the upload: %v", err)
	}
	taken := StripAnchorMarks(doc)
	StripServerOwnedAttrs(taken)
	stored, offsets, layout, err := RenderWithLayout(taken)
	if err != nil {
		t.Fatalf("render the taken tree: %v", err)
	}
	return uploadRenders{readBack: read.Markdown, stored: stored, offsets: offsets, layout: layout}
}

// TestAnUploadsReadBackAndLayoutRenderShareOneSerializerWrite: the read-back's render of an
// upload's parse and the store's render of the tree it takes send the serializer the same document,
// so the second is answered from the first, with the same markdown, offsets and layout as when
// each asks the engine.
func TestAnUploadsReadBackAndLayoutRenderShareOneSerializerWrite(t *testing.T) {
	shared, alone := freshSharedWrites(), noSharedWrites()
	var withCache, withoutCache uploadRenders
	withSharedWrites(shared, func() { withCache = renderUpload(t, sharedWritesText) })
	withSharedWrites(alone, func() { withoutCache = renderUpload(t, sharedWritesText) })
	if shared.hits != 1 || alone.hits != 0 {
		t.Errorf("the upload's renders took %d answers from the cache and %d with it off, want 1 and 0", shared.hits, alone.hits)
	}
	if withCache.stored != withCache.readBack {
		t.Errorf("the stored render is %q, want the read-back's %q", withCache.stored, withCache.readBack)
	}
	if !reflect.DeepEqual(withCache, withoutCache) {
		t.Errorf("with the cache the renders are\n\t%+v\nwant those each engine write answers\n\t%+v", withCache, withoutCache)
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
