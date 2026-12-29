package bytelru

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"runtime"
	"testing"
)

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

func TestPuttingAKeyTwiceCountsItOnce(t *testing.T) {
	t.Parallel()
	cache := New[string, string](6)
	cache.Put("same", "aa")
	cache.Put("other", "bb")
	cache.Put("same", "not")
	if got := cache.Held(); got != 4 {
		t.Fatalf("Held after reusing a key = %d; want 4", got)
	}
	if cache.order.Len() != 2 {
		t.Errorf("two keys with one duplicate left %d entries", cache.order.Len())
	}
	cache.Put("new", "cccc")
	if got, ok := cache.Get("same"); !ok || got != "aa" {
		t.Errorf("Get(same) = %q, %t; want the original value", got, ok)
	}
	if _, ok := cache.Get("other"); ok {
		t.Error("the duplicate did not refresh the first key's place in the cache")
	}
}

func TestUnequalChargesEvictOnlyWhatMustGo(t *testing.T) {
	t.Parallel()
	cache := New[string, string](12)
	cache.PutSize("first", "a", 5)
	cache.PutSize("second", "b", 4)
	if got := cache.Held(); got != 9 {
		t.Fatalf("Held for charges 5 and 4 = %d; want 9", got)
	}
	cache.PutSize("third", "c", 8)
	if got := cache.Held(); got != 12 {
		t.Errorf("Held after eviction = %d; want 12", got)
	}
	if _, ok := cache.Get("first"); ok {
		t.Error("the charge of the third key should have evicted the first")
	}
	if got, ok := cache.Get("second"); !ok || got != "b" {
		t.Errorf("Get(second) = %q, %t; want b, true", got, ok)
	}
	if got, ok := cache.Get("third"); !ok || got != "c" {
		t.Errorf("Get(third) = %q, %t; want c, true", got, ok)
	}
	cache.Put("full", "abcdefghijkl")
	for _, key := range []string{"second", "third"} {
		if _, ok := cache.Get(key); ok {
			t.Errorf("Get(%q) succeeded after a value filled the whole cache", key)
		}
	}
	if got, ok := cache.Get("full"); !ok || got != "abcdefghijkl" || cache.Held() != 12 {
		t.Errorf("Get(full) = %q, %t; Held = %d; want the 12-byte value alone", got, ok, cache.Held())
	}
}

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

func TestTheCacheChargesAtLeastTheValuesOwnBytes(t *testing.T) {
	cache := New[string, []byte](64)
	cache.PutSize("understated", make([]byte, 32), 1)
	if held := cache.Held(); held != 32 {
		t.Errorf("a 32-byte value charged 1 byte counts %d, want its own 32", held)
	}
}

func TestReplacingAKeyChargesItsNewValueAlone(t *testing.T) {
	t.Parallel()
	cache := New[string, []byte](64)
	consistent := func(when string) {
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

	cache.Replace("answer", make([]byte, 16), 16)
	cache.Replace("answer", make([]byte, 24), 40)
	consistent("after a key's value was replaced")
	if held := cache.Held(); held != 40 {
		t.Fatalf("a key replaced with a value charged 40 bytes counts %d, want 40", held)
	}
	if value, held := cache.Get("answer"); !held || len(value) != 24 {
		t.Fatalf("the replaced key reads %d bytes held=%t, want its new 24", len(value), held)
	}

	cache.Put("other", make([]byte, 24))
	cache.Replace("answer", make([]byte, 8), 48)
	consistent("after a replacement past the limit")
	if held := cache.Held(); held != 48 {
		t.Fatalf("after a replacement charged 48 bytes evicted the other key the cache counts %d, want 48", held)
	}
	if _, held := cache.Get("other"); held {
		t.Fatal("the key used least recently was kept though the replacement's new charge passed the limit")
	}
	if value, held := cache.Get("answer"); !held || len(value) != 8 {
		t.Fatalf("the replaced key reads %d bytes held=%t, want its new 8", len(value), held)
	}

	cache.Replace("answer", []byte("[]"), 65)
	consistent("after a replacement charged past the whole cache")
	if _, held := cache.Get("answer"); held || cache.Held() != 0 {
		t.Fatalf("a key replaced with a value charged past the whole cache is held=%t and the cache counts %d, want neither",
			held, cache.Held())
	}
}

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
	runtime.KeepAlive(cache)
	t.Logf("%d entries hold %.1f bytes each when the cache is first full and %.1f after it has turned over 40 times",
		entries, float64(full)/entries, float64(turned)/entries)
	if grown := turned - full; grown > 64*entries {
		t.Errorf("after 40 turnovers the cache's %d entries hold %d bytes more than when it was first full, %.1f an entry, want at most 64 an entry: its map grows the longer it evicts",
			entries, grown, float64(grown)/entries)
	}
}
