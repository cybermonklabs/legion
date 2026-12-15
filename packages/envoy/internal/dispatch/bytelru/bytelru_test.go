package bytelru

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"runtime"
	"testing"
)

// The count the cache keeps is the bytes the list actually holds, and it never passes the limit,
// however many values of however many sizes are handed to it. The sizes below are the dashboard
// assets' (routes/assets_test.go): a whole 8 MiB object, a byte, and several that fit a 64 MiB
// cache unevenly, so eviction runs with the list in every shape.
func TestTheCacheCountsWhatItHoldsAndNeverPassesItsLimit(t *testing.T) {
	const limit int64 = 64 << 20
	cache := New[string, []byte](limit)
	sizes := []int64{8 << 20, 3 << 20, 1, (8 << 20) - 1, 5 << 20, 1747955}
	for i := range 60 {
		cache.Put(fmt.Sprintf("chunk-%d", i), make([]byte, sizes[i%len(sizes)]))
		var held int64
		for element := cache.order.Front(); element != nil; element = element.Next() {
			held += int64(len(element.Value.(*entry[string, []byte]).value))
		}
		if held > limit || held != cache.held {
			t.Fatalf("after %d values the cache holds %d bytes and counts %d, want at most %d and the same count", i+1, held, cache.held, limit)
		}
		if len(cache.items) != cache.order.Len() {
			t.Fatalf("after %d values the map holds %d keys and the list %d entries", i+1, len(cache.items), cache.order.Len())
		}
	}
}

// The value evicted is the one used least recently, and a read counts as a use.
func TestTheCacheEvictsTheValueUsedLeastRecently(t *testing.T) {
	cache := New[string, []byte](64)
	cache.Put("first", make([]byte, 32))
	cache.Put("second", make([]byte, 32))
	if _, held := cache.Get("first"); !held {
		t.Fatal("the first value was evicted from a cache it fits in")
	}
	cache.Put("third", make([]byte, 32))
	if _, held := cache.Get("first"); !held {
		t.Error("the value read most recently was evicted")
	}
	if _, held := cache.Get("second"); held {
		t.Error("the value used least recently was kept past the limit")
	}
	if _, held := cache.Get("third"); !held {
		t.Error("the newest value was not kept")
	}
	if cache.Held() > 64 {
		t.Errorf("the cache holds %d bytes, over its 64 bound", cache.Held())
	}
}

// A value larger than the whole cache is never kept, and nothing already held is dropped for it.
func TestTheCacheKeepsNoValueLargerThanItself(t *testing.T) {
	cache := New[string, []byte](64)
	cache.Put("kept", make([]byte, 32))
	cache.Put("enormous", make([]byte, 65))
	if _, held := cache.Get("enormous"); held {
		t.Error("a value larger than the whole cache was kept")
	}
	if _, held := cache.Get("kept"); !held {
		t.Error("a value larger than the whole cache emptied it")
	}
}

// A key already held is marked used again rather than counted twice.
func TestPuttingAKeyTwiceCountsItOnce(t *testing.T) {
	cache := New[string, []byte](64)
	cache.Put("same", make([]byte, 32))
	cache.Put("same", make([]byte, 32))
	if cache.Held() != 32 {
		t.Errorf("the cache counts %d bytes for one key put twice, want 32", cache.Held())
	}
	if cache.order.Len() != 1 {
		t.Errorf("one key put twice left %d entries", cache.order.Len())
	}
}

// An entry is charged the size its caller gives it rather than the length of its value, and what
// it is charged is what the cache counts, what it evicts by and what it gives back. This is the
// cache a list answer of three bytes kept under a key of a megabyte goes in (api/list_answers.go):
// counted by its value alone, a flood of them would fill the process's memory under a cache that
// believed it held nothing.
func TestTheCacheChargesAnEntryTheSizeItIsGiven(t *testing.T) {
	const limit int64 = 64 << 10
	const charged = limit / 8
	cache := New[string, []byte](limit)
	for i := range 32 {
		cache.PutSize(fmt.Sprintf("entry-%d", i), []byte("[]"), charged)
		if held := cache.Held(); held > limit {
			t.Fatalf("after %d entries of %d charged bytes the cache counts %d, over its %d limit",
				i+1, charged, held, limit)
		}
		var counted int64
		for element := cache.order.Front(); element != nil; element = element.Next() {
			counted += element.Value.(*entry[string, []byte]).size
		}
		if counted != cache.held || len(cache.items) != cache.order.Len() {
			t.Fatalf("after %d entries the list is charged %d, the cache counts %d, and the map holds %d keys against %d entries",
				i+1, counted, cache.held, len(cache.items), cache.order.Len())
		}
	}
	if entries := cache.order.Len(); int64(entries) > limit/charged {
		t.Errorf("the cache holds %d entries charged %d bytes each under a %d limit", entries, charged, limit)
	}
	if _, held := cache.Get("entry-0"); held {
		t.Error("the first entry was kept though 32 entries charged an eighth of the limit followed it")
	}
	if value, held := cache.Get("entry-31"); !held || string(value) != "[]" {
		t.Errorf("the newest entry reads %q held=%t, want the value it was kept with", value, held)
	}
}

// An entry charged more than the whole cache is never kept, however short its value, and nothing
// already held is dropped for it.
func TestTheCacheKeepsNoEntryChargedMoreThanItself(t *testing.T) {
	cache := New[string, []byte](64)
	cache.Put("kept", make([]byte, 32))
	cache.PutSize("enormous", []byte("[]"), 65)
	if _, held := cache.Get("enormous"); held {
		t.Error("an entry charged more than the whole cache was kept")
	}
	if _, held := cache.Get("kept"); !held {
		t.Error("an entry charged more than the whole cache emptied it")
	}
}

// A charge under the value's own bytes is read as those bytes: the limit bounds the values the
// cache holds whatever a caller counts.
func TestTheCacheChargesAtLeastTheValuesOwnBytes(t *testing.T) {
	cache := New[string, []byte](64)
	cache.PutSize("understated", make([]byte, 32), 1)
	if held := cache.Held(); held != 32 {
		t.Errorf("a 32-byte value charged 1 byte counts %d, want its own 32", held)
	}
}

// requireConsistent fails the test unless what the cache counts is what its list is charged and
// its map holds one key for each entry of its list.
func requireConsistent(t *testing.T, cache *Cache[string, []byte], when string) {
	t.Helper()
	var counted int64
	for element := cache.order.Front(); element != nil; element = element.Next() {
		counted += element.Value.(*entry[string, []byte]).size
	}
	if counted != cache.held || len(cache.items) != cache.order.Len() {
		t.Fatalf("%s the list is charged %d, the cache counts %d, and the map holds %d keys against %d entries",
			when, counted, cache.held, len(cache.items), cache.order.Len())
	}
}

// A key replaced with a value of another size is charged the new size alone, not the sum of the
// two, and the cache evicts by that charge. This is the cache githubapp's revalidated reads keep
// GitHub's latest answer to each path in, where the answer under one key grows and shrinks as
// GitHub's does: a cache that counted the old charge beside the new would believe itself full of
// answers it no longer holds, and one that evicted by the old charge would pass its limit.
func TestReplacingAKeyChargesItsNewValueAlone(t *testing.T) {
	cache := New[string, []byte](64)
	cache.Replace("answer", make([]byte, 16), 16)
	cache.Replace("answer", make([]byte, 24), 40)
	requireConsistent(t, cache, "after a key's value was replaced")
	if held := cache.Held(); held != 40 {
		t.Fatalf("a key replaced with a value charged 40 bytes counts %d, want 40", held)
	}
	if value, held := cache.Get("answer"); !held || len(value) != 24 {
		t.Fatalf("the replaced key reads %d bytes held=%t, want its new 24", len(value), held)
	}

	// 40 and 24 fill the 64 bytes. Replacing the older key with a value charged 48 is 72 by the
	// new charge, which evicts the other key; by the old charge it would still fit.
	cache.Put("other", make([]byte, 24))
	cache.Replace("answer", make([]byte, 8), 48)
	requireConsistent(t, cache, "after a replacement past the limit")
	if held := cache.Held(); held != 48 {
		t.Fatalf("after a replacement charged 48 bytes evicted the other key the cache counts %d, want 48", held)
	}
	if _, held := cache.Get("other"); held {
		t.Fatal("the key used least recently was kept though the replacement's new charge passed the limit")
	}
	if value, held := cache.Get("answer"); !held || len(value) != 8 {
		t.Fatalf("the replaced key reads %d bytes held=%t, want its new 8", len(value), held)
	}

	// A replacement charged more than the whole cache is not kept, and the value it replaces goes.
	cache.Replace("answer", []byte("[]"), 65)
	requireConsistent(t, cache, "after a replacement charged past the whole cache")
	if _, held := cache.Get("answer"); held || cache.Held() != 0 {
		t.Fatalf("a key replaced with a value charged past the whole cache is held=%t and the cache counts %d, want neither",
			held, cache.Held())
	}
}

// Delete takes a key's entry away and gives back its charge, and leaves every other key and a key
// it does not hold as they were.
func TestDeletingAKeyGivesBackItsChargeAlone(t *testing.T) {
	cache := New[string, []byte](64)
	cache.PutSize("gone", make([]byte, 8), 24)
	cache.Replace("kept", make([]byte, 8), 16)
	cache.Delete("gone")
	cache.Delete("never held")
	requireConsistent(t, cache, "after a delete")
	if _, held := cache.Get("gone"); held {
		t.Fatal("a deleted key is still held")
	}
	if value, held := cache.Get("kept"); !held || len(value) != 8 || cache.Held() != 16 {
		t.Fatalf("the other key reads %d bytes held=%t and the cache counts %d, want 8 bytes held and 16 counted",
			len(value), held, cache.Held())
	}
}

// An entry costs the heap no more after the cache has turned over for long than when the cache
// was first full. A Go map keeps the slot of a deleted key as a tombstone and splits its tables
// rather than reuse every one, so a map that is never made afresh (renewItems) grows under a
// cache that evicts for long to several times the slots its keys fill, and a fixed charge for the
// entry itself (pmdoc's displayCacheEntryBytes) stops covering it. The keys are SHA-256 sums, as
// the display trees' are, and every value is one shared byte, so the heap the cache holds is its
// entries, their list elements and its map. On go1.27.3 linux/amd64 each entry held 241-249 bytes
// when the cache was first full; after 40 turnovers it held 250-251 bytes, and 373 bytes when the
// map was never made afresh.
func TestAnEntryCostsNoMoreHeapAfterTheCacheTurnsOverForLong(t *testing.T) {
	type key struct {
		sum  [sha256.Size]byte
		mode int
	}
	const charged = 256
	const entries = 30_000
	live := func() int64 {
		runtime.GC()
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		return int64(stats.HeapAlloc)
	}
	value := []byte{1}
	before := live()
	cache := New[key, []byte](entries * charged)
	put := func(number int) {
		var k key
		binary.LittleEndian.PutUint64(k.sum[:], uint64(number))
		k.sum = sha256.Sum256(k.sum[:8])
		cache.PutSize(k, value, charged)
	}
	for number := range entries {
		put(number)
	}
	full := live() - before
	for number := entries; number < 41*entries; number++ {
		put(number)
	}
	turned := live() - before
	// The cache is held past the reading, so the collection that reads it cannot free it.
	runtime.KeepAlive(cache)
	t.Logf("%d entries hold %.1f bytes each when the cache is first full and %.1f after it has turned over 40 times",
		entries, float64(full)/entries, float64(turned)/entries)
	if grown := turned - full; grown > 64*entries {
		t.Errorf("after 40 turnovers the cache's %d entries hold %d bytes more than when it was first full, %.1f an entry, want at most 64 an entry: its map grows the longer it evicts",
			entries, grown, float64(grown)/entries)
	}
}
