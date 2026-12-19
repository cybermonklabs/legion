package held

import (
	"encoding/binary"
	"reflect"
	"testing"
	"time"
	"unsafe"
)

func TestIndexEntrySlabLayout(t *testing.T) {
	t.Parallel()
	if got := unsafe.Sizeof(indexEntry{}); got != 48 {
		t.Fatalf("indexEntry = %d bytes, want 48", got)
	}
	if got, alignment := unsafe.Sizeof(exactTime{}), unsafe.Alignof(exactTime{}); got != 12 || alignment != 4 {
		t.Fatalf("exactTime size/alignment = %d/%d, want 12/4", got, alignment)
	}
	var check func(reflect.Type)
	check = func(typ reflect.Type) {
		t.Helper()
		switch typ.Kind() {
		case reflect.Struct:
			var end uintptr
			for i := range typ.NumField() {
				field := typ.Field(i)
				if field.Offset != end {
					t.Fatalf("%s.%s has padding before offset %d", typ, field.Name, field.Offset)
				}
				check(field.Type)
				end += field.Type.Size()
			}
			if end != typ.Size() {
				t.Fatalf("%s has trailing padding: fields=%d size=%d", typ, end, typ.Size())
			}
		case reflect.Array:
			check(typ.Elem())
		case reflect.Bool, reflect.Uint8, reflect.Int32, reflect.Uint32, reflect.Uint64:
		default:
			t.Fatalf("%s is not a pointer-free entry field", typ)
		}
	}
	check(reflect.TypeFor[indexEntry]())
	if got := allocationRound(uint64(unsafe.Sizeof(indexEntry{})), false); got != 48 {
		t.Fatalf("entry allocation = %d bytes, want 48", got)
	}
	if got := unsafe.Sizeof(entrySlab{}); got != 24576 {
		t.Fatalf("entrySlab = %d bytes, want 24576", got)
	}
	if got := allocationRound(uint64(unsafe.Sizeof(entrySlab{})), false); got != 24576 {
		t.Fatalf("slab allocation = %d bytes, want 24576", got)
	}
	if got := unsafe.Sizeof(handle(0)); got != 4 {
		t.Fatalf("handle = %d bytes, want 4", got)
	}
}

func TestIndexEntryTimesKeepSignedSecondsAndNanoseconds(t *testing.T) {
	t.Parallel()
	var previous exactTime
	first := true
	for _, seconds := range []int64{-1 << 63, -(1 << 32) - 1, -1 << 32, -1, 0, 1, 1<<32 - 1, 1 << 32, 1<<63 - 1} {
		for _, nanos := range []int64{0, 999999999} {
			original := time.Unix(seconds-unixEpochSeconds, nanos).UTC()
			got := exact(original)
			if !got.time().Equal(original) {
				t.Fatalf("seconds=%d nanos=%d did not round-trip", seconds, nanos)
			}
			if !first && (!previous.before(got) || got.before(previous)) {
				t.Fatalf("seconds=%d nanos=%d did not preserve signed ordering", seconds, nanos)
			}
			previous, first = got, false
		}
	}
}

func checkSlabIndex(t *testing.T, index *heldIndex, want map[identity]indexEntry) {
	t.Helper()
	if index.live != len(want) || index.liveByRoute[0]+index.liveByRoute[1] != len(want) {
		t.Fatalf("live=%d routes=%v, want %d", index.live, index.liveByRoute, len(want))
	}
	var counts [2][len(reasonNames)]int64
	for id, expected := range want {
		h, ok := index.find(id)
		if !ok {
			t.Fatalf("lookup lost %s", id.key())
		}
		got := *index.entry(h)
		position := got.position
		got.position = 0
		if got != expected {
			t.Fatalf("entry %s = %+v, want %+v", id.key(), got, expected)
		}
		if uint32(h)>>31 != uint32(id.route-1) || uint32(h)&0x7fffffff == 0 {
			t.Fatalf("%s has invalid route/slot handle %#x", id.key(), h)
		}
		if (position != 0) != (expected.state == queued) {
			t.Fatalf("%s: state=%d position=%d", id.key(), expected.state, position)
		}
		if position != 0 && index.heaps[id.route-1][position-1] != h {
			t.Fatalf("%s: heap position %d does not point back to handle %#x", id.key(), position, h)
		}
		counts[id.route-1][expected.reason]++
	}
	if index.counts != counts {
		t.Fatalf("reason counts=%v, want %v", index.counts, counts)
	}
	for route, live := range index.liveByRoute {
		if got, expected := len(index.slabs[route]), (live+511)/512; got != expected {
			t.Fatalf("route %d: slabs=%d, want %d at live=%d", route, got, expected, live)
		}
		for slot := range live {
			h := handle(uint32(route)<<31 | uint32(slot+1))
			id := index.entry(h).id
			found, ok := index.find(id)
			if _, expected := want[id]; !expected || !ok || found != h {
				t.Fatalf("route %d dense slot %d: lookup=%#x/%v, want %#x", route, slot, found, ok, h)
			}
		}
		for position, h := range index.heaps[route] {
			e := index.entry(h)
			if e.position != uint32(position+1) || e.id.route != uint8(route+1) {
				t.Fatalf("route %d heap %d: entry=%+v", route, position, *e)
			}
			if position > 0 {
				parent := index.entry(index.heaps[route][(position-1)/2])
				if e.due.time().Before(parent.due.time()) || e.due == parent.due && e.id.key() < parent.id.key() {
					t.Fatalf("route %d: child %s precedes parent %s", route, e.id.key(), parent.id.key())
				}
			}
		}
	}
	for shard, s := range index.shards {
		var live int
		for _, h := range s.slots {
			if h == 0 {
				continue
			}
			live++
			id := index.entry(h).id
			if _, ok := want[id]; !ok || id.shard() != shard {
				t.Fatalf("shard %d contains unexpected %s", shard, id.key())
			}
		}
		if live != s.live || len(s.slots) > 4*live || live*4 > 3*len(s.slots) {
			t.Fatalf("shard %d: observed/live/slots=%d/%d/%d", shard, live, s.live, len(s.slots))
		}
	}
}

func TestIndexSlabSwapRemoveRepairsHashAndHeapUnderChurn(t *testing.T) {
	t.Parallel()
	for _, skew := range []bool{false, true} {
		name := "distributed"
		if skew {
			name = "one shard per route"
		}
		t.Run(name, func(t *testing.T) {
			var index heldIndex
			want := make(map[identity]indexEntry)
			ids := make([]identity, 0, 2800)
			for route := range 2 {
				for serial := 1; serial <= 1400; serial++ {
					shard := route*256 + serial%256
					if skew {
						shard = route * 256
					}
					id := memoryIndexIdentity(shard, serial)
					binary.LittleEndian.PutUint64(id.token[8:], uint64(serial)*4096+4095)
					e := indexEntry{id: id, revision: 10, due: exact(time.Unix(int64(1400-serial), int64(serial%3))), seen: 3, reason: uint8(serial % len(reasonNames))}
					if serial%13 == 0 {
						e.state = claimed
					} else if serial%17 == 0 {
						e.state = started
					}
					index.put(e)
					want[id] = e
					ids = append(ids, id)
				}
			}
			checkSlabIndex(t, &index, want)
			for round := range 3 {
				for i := round; i < len(ids); i += 3 {
					id := ids[i]
					if !index.erase(id) {
						t.Fatalf("erase lost %s", id.key())
					}
					delete(want, id)
					if i%97 == 0 {
						checkSlabIndex(t, &index, want)
					}
				}
				checkSlabIndex(t, &index, want)
			}
			if index.erase(ids[0]) {
				t.Fatal("erasing an absent identity changed the index")
			}
		})
	}
}

func TestIndexSlabReleaseClearsTailAndShrinksDirectory(t *testing.T) {
	t.Parallel()
	var index heldIndex
	for serial := 1; serial <= 4097; serial++ {
		index.put(indexEntry{id: memoryIndexIdentity(0, serial), revision: 1})
	}
	if got := len(index.slabs[0]); got != 9 {
		t.Fatalf("slabs=%d, want 9", got)
	}
	directory := index.slabs[0][:cap(index.slabs[0])]
	tail := index.slabs[0][8]
	index.erase(memoryIndexIdentity(0, 1))
	if len(index.slabs[0]) != 8 || directory[8] != nil || tail[0] != (indexEntry{}) {
		t.Fatal("crossing a slab boundary retained its pointer or last entry")
	}
	for serial := 2; serial <= 3586; serial++ {
		index.erase(memoryIndexIdentity(0, serial))
	}
	if index.live != 511 || len(index.slabs[0]) != 1 || cap(index.slabs[0]) > 4 {
		t.Fatalf("after drain: live=%d slabs=%d capacity=%d", index.live, len(index.slabs[0]), cap(index.slabs[0]))
	}
	for serial := 3587; serial <= 4097; serial++ {
		index.erase(memoryIndexIdentity(0, serial))
	}
	if index.slabs[0] != nil || index.heaps[0] != nil || index.shards[0].slots != nil {
		t.Fatal("empty route retained slabs, heap or hash slots")
	}
}

func TestIndexSlabHashAndHeapHysteresis(t *testing.T) {
	t.Parallel()
	var index heldIndex
	for serial := 1; serial <= 193; serial++ {
		index.put(indexEntry{id: memoryIndexIdentity(0, serial), revision: 1})
	}
	for serial := 193; serial > 128; serial-- {
		index.erase(memoryIndexIdentity(0, serial))
	}
	if len(index.shards[0].slots) != 512 {
		t.Fatal("hash shrank at, rather than below, one-quarter occupancy")
	}
	index.erase(memoryIndexIdentity(0, 128))
	if len(index.shards[0].slots) != 256 {
		t.Fatal("hash did not halve below one-quarter occupancy")
	}
	for round := range 100 {
		id := memoryIndexIdentity(0, 1000+round)
		index.put(indexEntry{id: id, revision: 1})
		index.erase(id)
		if len(index.shards[0].slots) != 256 {
			t.Fatal("hash resized while churning near its shrink threshold")
		}
	}
	for serial := 127; serial > 64; serial-- {
		index.erase(memoryIndexIdentity(0, serial))
	}
	if len(index.shards[0].slots) != 256 || cap(index.heaps[0]) != 256 {
		t.Fatal("hash or heap shrank at one-quarter occupancy")
	}
	index.erase(memoryIndexIdentity(0, 64))
	if len(index.shards[0].slots) != 128 || cap(index.heaps[0]) != 64 {
		t.Fatal("hash or heap did not shrink below one-quarter occupancy")
	}
}

func TestIndexSlabMovedClaimsKeepRevisionFences(t *testing.T) {
	t.Parallel()
	var index heldIndex
	want := make(map[identity]indexEntry)
	first := memoryIndexIdentity(0, 1)
	otherRoute := memoryIndexIdentity(256, 2)
	moved := memoryIndexIdentity(255, 3)
	for _, e := range []indexEntry{
		{id: first, revision: 10, due: exact(time.Unix(1, 0))},
		{id: otherRoute, revision: 20, due: exact(time.Unix(2, 0))},
		{id: moved, revision: 30, due: exact(time.Unix(3, 0)), state: started},
	} {
		index.put(e)
		want[e.id] = e
	}
	index.erase(first)
	delete(want, first)
	checkSlabIndex(t, &index, want)
	if index.put(indexEntry{id: moved, revision: 29, seen: 4}) {
		t.Fatal("an older revision replaced a moved, started entry")
	}
	e := want[moved]
	e.seen = 4
	want[moved] = e
	checkSlabIndex(t, &index, want)
	next := indexEntry{id: moved, revision: 31, seen: 5, due: exact(time.Unix(0, 0)), reason: 1}
	if !index.put(next) {
		t.Fatal("a newer revision did not update the moved entry")
	}
	next.state = started
	want[moved] = next
	checkSlabIndex(t, &index, want)
	h, _ := index.find(moved)
	index.entry(h).state = queued
	index.push(h)
	next.state = queued
	want[moved] = next
	checkSlabIndex(t, &index, want)
}

func TestIndexSlabScanWrapCannotReuseAncientStamps(t *testing.T) {
	t.Parallel()
	var store Store
	for _, e := range []indexEntry{
		{id: memoryIndexIdentity(0, 1), revision: 1, seen: 1},
		{id: memoryIndexIdentity(255, 2), revision: 2, seen: 17, state: claimed},
		{id: memoryIndexIdentity(256, 3), revision: 3, seen: 1},
	} {
		store.index.put(e)
	}
	store.scan = [2]uint32{^uint32(0), 8}
	if got := store.nextScan(1); got != 1 {
		t.Fatalf("wrapped scan=%d, want 1", got)
	}
	for _, shard := range []int{0, 255, 256} {
		serial, seen := 1, uint32(0)
		if shard == 255 {
			serial = 2
		} else if shard == 256 {
			serial, seen = 3, 1
		}
		h, ok := store.index.find(memoryIndexIdentity(shard, serial))
		if !ok || store.index.entry(h).seen != seen {
			t.Fatalf("shard %d: live=%v, want seen=%d", shard, ok, seen)
		}
	}
	if got := store.nextScan(1); got != 2 || store.scan[1] != 8 {
		t.Fatalf("following scans=%v, want [2 8]", store.scan)
	}
}
