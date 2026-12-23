package bytelru

import (
	"encoding/binary"
	"runtime"
	"testing"
)

func TestTheCacheCountsWhatItHoldsAndNeverPassesItsLimit(t *testing.T) {
	t.Parallel()
	cache := New[string, string](8)
	for _, step := range []struct {
		key, value string
		held       int64
		residents  map[string]string
	}{
		{"a", "aaa", 3, map[string]string{"a": "aaa"}},
		{"b", "bb", 5, map[string]string{"a": "aaa", "b": "bb"}},
		{"c", "cccc", 6, map[string]string{"b": "bb", "c": "cccc"}},
		{"d", "dddddddd", 8, map[string]string{"d": "dddddddd"}},
	} {
		cache.Put(step.key, step.value)
		if got := cache.Held(); got != step.held {
			t.Fatalf("after inserting %q, Held = %d; want %d", step.key, got, step.held)
		}
		for _, key := range []string{"a", "b", "c", "d"} {
			want, present := step.residents[key]
			if got, ok := cache.Get(key); ok != present || got != want {
				t.Fatalf("after inserting %q, Get(%q) = %q, %t; want %q, %t", step.key, key, got, ok, want, present)
			}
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
	t.Parallel()
	cache := New[string, string](6)
	cache.Put("same", "aa")
	cache.Put("other", "bb")
	cache.Put("same", "not")
	if got := cache.Held(); got != 4 {
		t.Fatalf("Held after reusing a key = %d; want 4", got)
	}
	cache.Put("new", "cccc")
	if got, ok := cache.Get("same"); !ok || got != "aa" {
		t.Errorf("Get(same) = %q, %t; want the original value", got, ok)
	}
	if _, ok := cache.Get("other"); ok {
		t.Error("the other key should have been evicted when the duplicate refreshed the first key")
	}
}

func TestTheCacheChargesAnEntryTheSizeItIsGiven(t *testing.T) {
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

func BenchmarkRetainedBytesAfterChurn(b *testing.B) {
	type key struct {
		sum  [32]byte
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
	var totalGrowth int64
	for b.Loop() {
		before := live()
		cache := New[key, []byte](entries * charged)
		put := func(number int) {
			var k key
			binary.LittleEndian.PutUint64(k.sum[:], uint64(number))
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
		grown := turned - full
		totalGrowth += grown
		if grown > 64*entries {
			b.Fatalf("retained bytes grew by %.1f per live entry after 40 turnovers; want at most 64", float64(grown)/entries)
		}
	}
	b.ReportMetric(float64(totalGrowth)/float64(b.N*entries), "growth-B/entry")
}
