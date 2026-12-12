package held

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/gob"
	"encoding/hex"
	"fmt"
	"reflect"
	"runtime"
	"testing"
	"time"
	"unsafe"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestCompactMemoryDerivationIncludesEachAllocationOnce(t *testing.T) {
	t.Parallel()
	t.Run("running pools are not charged twice during refresh", func(t *testing.T) {
		without := DeriveIndexMemory(nil, [2]int{}, false)
		with := DeriveIndexMemory(nil, [2]int{}, true)
		if got, want := with.RefreshBound(0, 0, 0)-without.RefreshBound(0, 0, 0), with.Retained()-without.Retained(); got != want {
			t.Fatalf("refresh adds %d bytes for the timer and pools, want their single retained term of %d", got, want)
		}
	})
	t.Run("pinned runtime select waiters and actual processor cache bound", func(t *testing.T) {
		if unsafe.Sizeof(uintptr(0)) == 8 {
			if got := unsafe.Sizeof(sudogLayout{}); got != 104 {
				t.Fatalf("Go 1.27 amd64/arm64 sudog layout=%d, want 104 bytes", got)
			}
			if got := allocationRound(uint64(unsafe.Sizeof(sudogLayout{})), true); got != 112 {
				t.Fatalf("rounded sudog allocation=%d, want 112 bytes", got)
			}
		}
		byName := map[string]uint64{}
		for _, term := range DeriveIndexMemory(nil, [2]int{}, true).Terms {
			byName[term.Name] = term.Bytes
		}
		waiter := allocationRound(uint64(unsafe.Sizeof(sudogLayout{})), true)
		if got, want := byName["live configured pool/root/lease select waiters"], uint64(2*(2*ConcurrentTriesPerRoute+6+2)+3)*waiter; got != want {
			t.Errorf("live select waiters=%d, want %d", got, want)
		}
		if got, want := byName["runtime per-P sudog caches (128 entries per actual P)"], uint64(runtime.GOMAXPROCS(0))*128*waiter; got != want {
			t.Errorf("per-P select caches=%d, want %d at actual GOMAXPROCS=%d", got, want, runtime.GOMAXPROCS(0))
		}
	})
	t.Run("the pinned allocator's final classes and large boundary", func(t *testing.T) {
		for _, row := range []struct {
			bytes    uint64
			pointers bool
			want     uint64
		}{
			{512, true, 512},
			{513, true, 576},
			{18433, false, 19072},
			{19072, true, 20480},
			{32760, true, 32768},
			{32761, true, 32768},
			{32768, true, 32768},
			{32769, false, 40960},
		} {
			if got := allocationRound(row.bytes, row.pointers); got != row.want {
				t.Errorf("round %d bytes (pointers %t) = %d, want %d", row.bytes, row.pointers, got, row.want)
			}
		}
	})
	t.Run("direct Store.refreshRoute charges fixed pool state and every concurrent-read term", func(t *testing.T) {
		const (
			listed       = 1000
			encoded      = 2048
			materialized = 4096
		)
		terms := refreshRouteTermsAt(RefreshReadsPerRoute, listed, encoded, materialized)
		byName := make(map[string]uint64, len(terms))
		var sum uint64
		for _, term := range terms {
			if term.Bytes == 0 {
				t.Errorf("refresh term %q charged zero bytes", term.Name)
			}
			byName[term.Name] = term.Bytes
			sum += term.Bytes
		}
		required := []string{
			"stored-key page walk",
			"refresh pool fixed state: closures, WaitGroup, child context, unbuffered channel and first-error",
			"concurrent raw base64 JSON replies",
			"concurrent decoded gob bytes",
			"concurrent materialized records",
			"concurrent leader reply and header structs",
			"concurrent NATS client request bookkeeping",
			"concurrent receipt identity representations",
			"refresh worker goroutine stacks",
			"failed-scan late replies",
			"refresh worker/request select waiters",
		}
		for _, name := range required {
			if byName[name] == 0 {
				t.Errorf("missing or zero refresh memory term %q", name)
			}
		}
		if got, want := byName["concurrent decoded gob bytes"], uint64(RefreshReadsPerRoute)*allocationRound(encoded, false); got != want {
			t.Errorf("concurrent decoded gob bytes = %d, want %d", got, want)
		}
		if got, want := byName["concurrent materialized records"], uint64(RefreshReadsPerRoute)*materialized; got != want {
			t.Errorf("concurrent materialized records = %d, want %d", got, want)
		}
		if got, want := byName["refresh worker goroutine stacks"], uint64(RefreshReadsPerRoute)*refreshWorkerStackBytes; got != want {
			t.Errorf("refresh worker goroutine stacks = %d, want %d", got, want)
		}
		minRespChans := uint64(RefreshReadsPerRoute) * (allocationRound(uint64(unsafe.Sizeof(channelLayout{})), true) +
			allocationRound(nats.RequestChanLen*uint64(unsafe.Sizeof((*nats.Msg)(nil))), true))
		if got := byName["concurrent NATS client request bookkeeping"]; got <= minRespChans {
			t.Errorf("NATS request bookkeeping %d must cover %d response channels of cap %d plus inbox strings and respMap", got, RefreshReadsPerRoute, nats.RequestChanLen)
		}
		minLate := uint64(RefreshReadsPerRoute) * allocationRound((encoded*4+2)/3+4096, false)
		if got := byName["failed-scan late replies"]; got <= minLate {
			t.Errorf("failed-scan late replies %d must exceed %d raw reply buffers", got, minLate)
		}
		// Direct Store.refreshRoute path (includeTimer=false) must charge both
		// routes' fixed pool state and concurrent-read terms.
		without := DeriveIndexMemory(nil, [2]int{}, false)
		if got, want := without.RefreshBound(listed, encoded, materialized)-without.Retained(), 2*sum; got != want {
			t.Fatalf("direct refresh bound delta = %d, want 2 * route terms (%d)", got, want)
		}
		// Scaling check: +delta materialized per read adds 2*RefreshReadsPerRoute*delta.
		const delta uint64 = 1024
		if got, want := without.RefreshBound(listed, encoded, materialized+delta)-without.RefreshBound(listed, encoded, materialized), 2*uint64(RefreshReadsPerRoute)*delta; got != want {
			t.Fatalf("materialized delta scaled by %d, want %d (2 * RefreshReadsPerRoute * delta)", got, want)
		}
	})
}

func memoryIndexIdentity(shard, serial int) identity {
	id := identity{route: uint8(shard/256 + 1)}
	id.token[0] = byte(shard)
	binary.LittleEndian.PutUint64(id.token[8:], uint64(serial))
	return id
}

func TestIndexMemoryUpperBoundCoversRoundedHysteresisAllocations(t *testing.T) {
	t.Parallel()
	// These are pointer-free arrays: no malloc header is charged. Check every
	// small-array capacity and the first page-aligned capacities. At 8192
	// elements and above, every power-of-two array is an exact heap-page multiple.
	for _, element := range []uint64{uint64(unsafe.Sizeof(indexEntry{})), uint64(unsafe.Sizeof(handle(0)))} {
		for capacity := uint64(4); capacity <= 8192; capacity *= 2 {
			bytes := allocationRound(capacity*element, false)
			if allowance := capacity * allocationRound(element, false); bytes > allowance {
				t.Errorf("%d pointer-free elements of %d bytes allocate %d, above per-element allowance %d", capacity, element, bytes, allowance)
			}
		}
	}
	// A real history reaches 512 slots at 193 entries, then retains those
	// slots and a 256-handle heap at the strict shrink thresholds, 64 entries.
	var index heldIndex
	for serial := 1; serial <= 193; serial++ {
		index.put(indexEntry{id: memoryIndexIdentity(0, serial), revision: 1})
	}
	for serial := 1; serial <= 129; serial++ {
		index.erase(memoryIndexIdentity(0, serial))
	}
	if index.live != 64 || len(index.shards[0].slots) != 512 || cap(index.heaps[0]) != 256 {
		t.Fatalf("hysteresis history: live=%d slots=%d heap=%d", index.live, len(index.shards[0].slots), cap(index.heaps[0]))
	}
	layout := DeriveIndexMemory([]int{len(index.shards[0].slots)}, [2]int{cap(index.heaps[0]), 0}, true)
	if got, bound := layout.Retained(), IndexMemoryUpperBound(index.live); got > bound {
		t.Fatalf("rounded at-rest allocations=%d exceed bound=%d", got, bound)
	}
	if unsafe.Sizeof(indexEntry{}) == 72 {
		// Negative control: rounding the eight-slot allowance as one object
		// misses this reachable array's span rounding, even before any resize.
		oldSlope := allocationRound(8*uint64(unsafe.Sizeof(indexEntry{})), false) + allocationRound(4*uint64(unsafe.Sizeof(handle(0))), false)
		if old := IndexMemoryUpperBound(0) + uint64(index.live)*oldSlope; layout.Retained() <= old {
			t.Fatalf("history did not expose grouped-rounding undercount: retained=%d old=%d", layout.Retained(), old)
		}
	}
}

func TestIndexResizeTransientUpperBoundCoversCapacityBoundaries(t *testing.T) {
	t.Parallel()
	for _, records := range []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 12, 13, 16, 17, 24, 25, 32, 33, 48, 49, 64, 65, 96, 97, 128, 129, 192, 193, 256, 257, 384, 385, 512, 513, 768, 769, 1024, 1025, 1536, 1537} {
		t.Run(fmt.Sprint(records), func(t *testing.T) {
			var index heldIndex
			slotBytes := func(capacity int) uint64 {
				return allocationRound(uint64(capacity)*uint64(unsafe.Sizeof(indexEntry{})), false)
			}
			heapBytes := func(capacity int) uint64 {
				return allocationRound(uint64(capacity)*uint64(unsafe.Sizeof(handle(0))), false)
			}
			atRest := IndexMemoryUpperBound(records) - IndexMemoryUpperBound(0)
			resize := IndexResizeTransientUpperBound(records)
			var largestSlotShrink, largestHeapShrink uint64
			check := func(operation string, oldSlots, oldHeap int) {
				t.Helper()
				slots, heap := len(index.shards[0].slots), cap(index.heaps[0])
				// resize returns before push or shrinkHeap allocates. Retain
				// the old heap during a slot resize, but not the old slots
				// during a heap resize. These are two distinct live peaks.
				slotPeak := slotBytes(slots) + heapBytes(oldHeap)
				if slots != oldSlots {
					slotPeak += slotBytes(oldSlots)
				}
				heapPeak := slotBytes(slots) + heapBytes(heap)
				if heap != oldHeap {
					heapPeak += heapBytes(oldHeap)
				}
				if peak := max(slotPeak, heapPeak); peak > atRest+resize {
					t.Fatalf("%s at live=%d: old/new slots=%d/%d heap=%d/%d peak=%d exceeds at-rest=%d plus resize=%d", operation, index.live, oldSlots, slots, oldHeap, heap, peak, atRest, resize)
				}
				if slots > 0 && slots < oldSlots {
					largestSlotShrink = max(largestSlotShrink, slotBytes(slots))
				}
				if heap > 0 && heap < oldHeap {
					largestHeapShrink = max(largestHeapShrink, heapBytes(heap))
				}
			}
			// Filling and draining one shard reaches every capacity possible
			// at this ceiling. All transitions come from the production index,
			// including initial allocations, strict thresholds and empty resets.
			for serial := 1; serial <= records; serial++ {
				slots, heap := len(index.shards[0].slots), cap(index.heaps[0])
				index.put(indexEntry{id: memoryIndexIdentity(0, serial), revision: 1})
				check("put", slots, heap)
			}
			for serial := 1; serial <= records; serial++ {
				slots, heap := len(index.shards[0].slots), cap(index.heaps[0])
				index.erase(memoryIndexIdentity(0, serial))
				check("erase", slots, heap)
			}
			if want := max(largestSlotShrink, largestHeapShrink); resize != want {
				t.Fatalf("resize bound=%d, want largest reachable rounded new array=%d (slots=%d heap=%d)", resize, want, largestSlotShrink, largestHeapShrink)
			}
		})
	}
}

func TestIndexResizeTransientUpperBoundCoversSkewedShrinkHistory(t *testing.T) {
	t.Parallel()
	// Construct a capacity history in integers, not population-sized arrays.
	// A power-of-two n reaches 8*n slots at 3*n+1 inserts, then keeps them
	// through erases to n. Other shards retain their own hysteresis capacities.
	var slots [indexShards]int
	var routeLive, heaps [2]int
	var maxLive int
	stage := func(shard, live int) {
		route := shard / 256
		peak := routeLive[route] + 3*live + 1
		maxLive = max(maxLive, routeLive[1-route]+peak)
		heaps[route] = max(4, heaps[route])
		for heaps[route] < peak {
			heaps[route] *= 2
		}
		routeLive[route] += live
		if 4*routeLive[route] < heaps[route] {
			t.Fatalf("stage %d would shrink its heap, invalidating the history", shard)
		}
		slots[shard] = 8 * live
	}
	const hot = 1 << 14
	stage(0, hot)
	for shard := 256; shard < indexShards; shard++ {
		stage(shard, 64)
	}
	// Prime the second heap while the first route has only hot entries.
	// Its first shard rises from 64 to 16,449 entries (32,769 on that
	// route), reaching 32,768 slots, then shrinks through 8192, 2048 and
	// 512 slots on its way back to 64. Its route never drops below 16,384,
	// so the newly grown 65,536-handle heap does not shrink.
	heapPeak := heaps[0]/2 + 1
	if heapPeak != heaps[1]+1 {
		t.Fatal("priming must cross exactly the next heap growth threshold")
	}
	primedShardPeak := heapPeak - (routeLive[1] - 64)
	capacity := 2 * hot
	if 3*(capacity/2) >= 4*primedShardPeak || 3*capacity < 4*primedShardPeak {
		t.Fatal("primed shard capacity is not reachable at the constructed peak")
	}
	for capacity > slots[256] {
		remaining, target := capacity/8-1, capacity/4
		if 3*target < 4*remaining || 3*(target/2) >= 4*remaining {
			t.Fatal("primed shard cannot follow the constructed shrink sequence")
		}
		capacity = target
	}
	if capacity != slots[256] || capacity != 8*64 {
		t.Fatal("primed shard does not return to its retained capacity")
	}
	maxLive = max(maxLive, routeLive[0]+heapPeak)
	heaps[1] = heaps[0]
	if 4*routeLive[1] != heaps[1] {
		t.Fatalf("primed heap is not at its strict shrink threshold: live=%d capacity=%d", routeLive[1], heaps[1])
	}
	for shard := 1; shard < 256; shard++ {
		stage(shard, 64)
	}
	// Erasing one hot entry shrinks its slot array while both route heaps
	// are still live. The old slot array remains referenced inside resize.
	remaining := hot - 1
	replacement := slots[0] / 4
	if remaining*8 >= slots[0] || 3*replacement < 4*remaining || 3*(replacement/2) >= 4*remaining {
		t.Fatal("constructed replacement is not the smallest permitted shrink target")
	}
	before := DeriveIndexMemory(slots[:], heaps, true).Retained()
	peak := before + allocationRound(uint64(replacement)*uint64(unsafe.Sizeof(indexEntry{})), false)
	atRest := IndexMemoryUpperBound(maxLive)
	if peak <= atRest {
		t.Fatalf("history must expose old+new excess over the corrected at-rest bound: peak=%d at-rest=%d", peak, atRest)
	}
	if bound := atRest + IndexResizeTransientUpperBound(maxLive); peak > bound {
		t.Fatalf("skewed shrink peak=%d exceeds combined bound=%d by %d", peak, bound, peak-bound)
	}
}

// Gob matches struct fields by name, not the writer's type name or complete
// field list. The wire value holds only the fields this minimal record sets.
func trimmedHeldWire(r Record) any {
	value := reflect.ValueOf(r.Delivery)
	var fields []reflect.StructField
	for _, name := range []string{"Route", "Attempt", "SenderID", "Received", "Digest", "Size", "Object"} {
		field := value.FieldByName(name)
		if !field.IsZero() {
			fields = append(fields, reflect.StructField{Name: name, Type: field.Type()})
		}
	}
	d := reflect.New(reflect.StructOf(fields)).Elem()
	for _, field := range fields {
		d.FieldByName(field.Name).Set(value.FieldByName(field.Name))
	}
	wire := reflect.New(reflect.StructOf([]reflect.StructField{{Name: "Delivery", Type: d.Type()}})).Elem()
	wire.Field(0).Set(d)
	return wire.Interface()
}

func trimmedHeldRecord(t *testing.T, r Record) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := gob.NewEncoder(&b).Encode(trimmedHeldWire(r)); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// encodeTwice writes v twice on one gob.Encoder. The first write is a whole
// stream, as a fresh encoder writes it: v's type descriptors and its value.
// The second sends no descriptor again, so its length is v's value message alone.
func encodeTwice(t *testing.T, v any) (stream []byte, value int) {
	t.Helper()
	var b bytes.Buffer
	enc := gob.NewEncoder(&b)
	if err := enc.Encode(v); err != nil {
		t.Fatal(err)
	}
	n := b.Len()
	if err := enc.Encode(v); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()[:n:n], b.Len() - n
}

// smallestHeldRecord is the shortest delivery the receiver's writer accepts
// (Delivery.Message), as Hold stores it: an object-backed delivery carries a
// real body above the inline limit until Message accepts it, then keeps only
// its object's metadata.
func smallestHeldRecord(t *testing.T, route delivery.Route, sender string, object bool) (Record, delivery.Identity) {
	t.Helper()
	var body []byte
	if object {
		body = make([]byte, delivery.InlineLimit+1)
	}
	sum := sha256.Sum256(body)
	d := delivery.Delivery{Route: route, SenderID: sender, Attempt: "a",
		Received: time.Date(1, 1, 1, 0, 0, 0, 1, time.UTC), Digest: hex.EncodeToString(sum[:]),
		Size: int64(len(body)), Body: body}
	identity, err := delivery.NewIdentity(d.Route, d.SenderID, d.Digest)
	if err != nil {
		t.Fatalf("shortest receipt identity is invalid: %v", err)
	}
	if object {
		d.Object = delivery.ObjectName(identity, d.Attempt)
	}
	if _, err := d.Message(); err != nil {
		t.Fatalf("shortest receipt is invalid: %v", err)
	}
	if object {
		d.Body = nil // Hold stores an object's metadata, not its body.
	}
	return Record{Delivery: d}, identity
}

func TestMinimumEncodedRecordBytesCoversTrimmedRecords(t *testing.T) {
	t.Parallel()
	inline, object := MinimumEncodedRecordBytes()
	storedInline, storedObject := MinimumStoredRecordBytes()
	if inline != 166 || object != 299 {
		t.Fatalf("MinimumEncodedRecordBytes() = (%d, %d), want (166, 299)", inline, object)
	}
	if storedInline != 256 || storedObject != 389 {
		t.Fatalf("MinimumStoredRecordBytes() = (%d, %d), want (256, 389)", storedInline, storedObject)
	}
	for _, row := range []struct {
		route  delivery.Route
		sender string
	}{
		{delivery.GitHub, "a"},
		{delivery.Slack, "a"},
		{delivery.Slack, ""},
	} {
		for _, objectBacked := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/sender=%q/object=%t", row.route, row.sender, objectBacked), func(t *testing.T) {
				r, identity := smallestHeldRecord(t, row.route, row.sender, objectBacked)
				full, err := encode(r)
				if err != nil {
					t.Fatal(err)
				}
				floor := inline
				if objectBacked {
					floor = object
				}
				for name, wire := range map[string]any{"writer": r, "trimmed": trimmedHeldWire(r)} {
					stream, value := encodeTwice(t, wire)
					if name == "writer" && !bytes.Equal(stream, full) {
						t.Fatal("the writer's first gob write is not the stream encode stores")
					}
					decoded, err := decodeRecord(Key(identity), stream)
					if err != nil {
						t.Fatalf("%s minimal record refused: %v", name, err)
					}
					if !reflect.DeepEqual(decoded, r) {
						t.Fatalf("%s lost required fields: %+v", name, decoded)
					}
					if floor == 0 || floor > uint64(len(stream)) {
						t.Errorf("%s encoded floor %d exceeds its %d-byte complete stream", name, floor, len(stream))
					}
					t.Logf("%s: stream=%d value=%d floor=%d", name, len(stream), value, floor)
				}
			})
		}
	}
	const bucketBytes = 2500 << 20
	wantPop := uint64(bucketBytes) / min(storedInline, storedObject)
	if got := MaximumHeldPopulation(bucketBytes); got != wantPop || got != 10_240_000 {
		t.Fatalf("MaximumHeldPopulation(%d) = %d, want %d (10240000)", bucketBytes, got, wantPop)
	}
	t.Logf("encoded floor=(%d, %d) stored floor=(%d, %d) maximum population=%d",
		inline, object, storedInline, storedObject, MaximumHeldPopulation(bucketBytes))
}

const minimalTimeDescriptorLen = 3

func appendGobUint(dst []byte, x uint64) []byte {
	if x <= 0x7f {
		return append(dst, byte(x))
	}
	var buf [8]byte
	n := 0
	for v := x; v > 0; v >>= 8 {
		n++
		buf[8-n] = byte(v)
	}
	dst = append(dst, byte(256-n))
	return append(dst, buf[8-n:]...)
}

func appendGobInt(dst []byte, i int64) []byte {
	var u uint64
	if i < 0 {
		u = uint64(^i<<1) | 1
	} else {
		u = uint64(i << 1)
	}
	return appendGobUint(dst, u)
}

func appendGobBytes(dst, b []byte) []byte {
	dst = appendGobUint(dst, uint64(len(b)))
	return append(dst, b...)
}

// minimalHeldGobWitness encodes r using the smallest Go 1.27.3 encoding/gob
// wire stream accepted by held.decodeRecord:
//   - A 3-byte GobEncoderT descriptor for time.Time at type ID 64 (omitting
//     CommonType and trailing zero terminators since decodeStruct stops at
//     end-of-message).
//   - A single recursive shared StructT descriptor at type ID 65 serving both
//     outer Record and inner delivery.Delivery, listing only fields set in r.
//   - One value message with no redundant trailing zero terminators.
func minimalHeldGobWitness(t testing.TB, r Record) []byte {
	t.Helper()
	const (
		gobTypeInt    = 2  // encoding/gob tInt
		gobTypeString = 6  // encoding/gob tString
		gobTypeTime   = 64 // first user type ID (-64 encodes to 1 byte 0x7f)
		gobTypeStruct = 65 // recursive shared Record/Delivery struct
	)
	receivedBin, err := r.Delivery.Received.GobEncode()
	if err != nil {
		t.Fatalf("GobEncode received time: %v", err)
	}

	type wireField struct {
		name string
		id   int64
	}
	fields := []wireField{
		{"Delivery", gobTypeStruct},
		{"Route", gobTypeString},
		{"Attempt", gobTypeString},
	}
	if r.Delivery.SenderID != "" {
		fields = append(fields, wireField{"SenderID", gobTypeString})
	}
	fields = append(fields, wireField{"Received", gobTypeTime})
	if r.Delivery.Size != 0 {
		fields = append(fields, wireField{"Size", gobTypeInt})
	}
	if r.Delivery.Object != "" {
		fields = append(fields, wireField{"Object", gobTypeString})
	}
	// Place Digest last so empty-sender Slack inline templates have the 64-byte
	// hex digest as their final 64 bytes.
	fields = append(fields, wireField{"Digest", gobTypeString})

	var out []byte
	// Message 1 (3 bytes): wireType{GobEncoderT: &gobEncoderType{}} at ID 64.
	timeDesc := appendGobInt(nil, -gobTypeTime)
	timeDesc = append(timeDesc, 5) // wireType field 5 = GobEncoderT
	out = appendGobBytes(out, timeDesc)
	if len(out) != minimalTimeDescriptorLen {
		t.Fatalf("time descriptor length = %d, want %d", len(out), minimalTimeDescriptorLen)
	}

	// Message 2: wireType{StructT: &structType{Field: fields}} at ID 65.
	structDesc := appendGobInt(nil, -gobTypeStruct)
	structDesc = append(structDesc, 3) // wireType field 3 = StructT
	structDesc = append(structDesc, 2) // structType field 2 = Field (skipping CommonType)
	structDesc = appendGobUint(structDesc, uint64(len(fields)))
	for i, f := range fields {
		structDesc = append(structDesc, 1) // fieldType field 1 = Name
		structDesc = appendGobBytes(structDesc, []byte(f.name))
		structDesc = append(structDesc, 1) // fieldType field 2 = Id
		structDesc = appendGobInt(structDesc, f.id)
		if i < len(fields)-1 {
			structDesc = append(structDesc, 0) // end fieldType
		}
	}
	out = appendGobBytes(out, structDesc)

	// Message 3: value message for Record{Delivery: r.Delivery}.
	val := appendGobInt(nil, gobTypeStruct)
	val = append(val, 1) // outer Record field 0 (Delivery), delta 1 from -1
	// Inner Delivery starts at field 1 (Route), delta 2 from -1; each
	// subsequent field in fields has delta 1.
	val = append(val, 2)
	val = appendGobBytes(val, []byte(r.Delivery.Route))
	val = append(val, 1)
	val = appendGobBytes(val, []byte(r.Delivery.Attempt))
	if r.Delivery.SenderID != "" {
		val = append(val, 1)
		val = appendGobBytes(val, []byte(r.Delivery.SenderID))
	}
	val = append(val, 1)
	val = appendGobBytes(val, receivedBin)
	if r.Delivery.Size != 0 {
		val = append(val, 1)
		val = appendGobInt(val, r.Delivery.Size)
	}
	if r.Delivery.Object != "" {
		val = append(val, 1)
		val = appendGobBytes(val, []byte(r.Delivery.Object))
	}
	val = append(val, 1)
	val = appendGobBytes(val, []byte(r.Delivery.Digest))
	out = appendGobBytes(out, val)
	return out
}

func TestEncodedFloorMinimalWitnessesAndNegativeControls(t *testing.T) {
	t.Parallel()
	inlineFloor, objectFloor := MinimumEncodedRecordBytes()
	cases := []struct {
		name         string
		route        delivery.Route
		sender       string
		object       bool
		wantLen      uint64
		exactMinimum bool
	}{
		{"slack-empty-inline", delivery.Slack, "", false, 166, true},
		{"slack-empty-object", delivery.Slack, "", true, 299, true},
		{"slack-supplied-inline", delivery.Slack, "a", false, 182, false},
		{"slack-supplied-object", delivery.Slack, "a", true, 315, false},
		{"github-inline", delivery.GitHub, "a", false, 183, false},
		{"github-object", delivery.GitHub, "a", true, 317, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, identity := smallestHeldRecord(t, tc.route, tc.sender, tc.object)
			key := Key(identity)
			wire := minimalHeldGobWitness(t, r)
			decoded, err := decodeRecord(key, wire)
			if err != nil {
				t.Fatalf("decodeRecord rejected %d-byte minimal witness: %v", len(wire), err)
			}
			if !reflect.DeepEqual(decoded, r) {
				t.Fatalf("decoded witness mismatch:\ngot:  %+v\nwant: %+v", decoded, r)
			}
			gotLen := uint64(len(wire))
			if gotLen != tc.wantLen {
				t.Fatalf("witness length = %d, want %d", gotLen, tc.wantLen)
			}
			floor := inlineFloor
			if tc.object {
				floor = objectFloor
			}
			if gotLen < floor {
				t.Fatalf("accepted witness %d bytes is below floor %d", gotLen, floor)
			}
			if tc.exactMinimum && gotLen != floor {
				t.Fatalf("exact minimum witness = %d bytes, want floor %d", gotLen, floor)
			}
			if tc.exactMinimum {
				t.Run("negative/last-byte-removed", func(t *testing.T) {
					if _, err := decodeRecord(key, wire[:len(wire)-1]); err == nil {
						t.Fatalf("decodeRecord accepted %d-byte truncated witness", len(wire)-1)
					}
				})
				t.Run("negative/time-descriptor-removed", func(t *testing.T) {
					if _, err := decodeRecord(key, wire[minimalTimeDescriptorLen:]); err == nil {
						t.Fatalf("decodeRecord accepted witness without its time descriptor")
					}
				})
			}
		})
	}
}

// fileStoreMsgSizeRaw mirrors nats-server/v2@v2.15.1 server/filestore.go:10188-10198.
func fileStoreMsgSizeRaw(slen, hlen, mlen int) uint64 {
	if hlen == 0 {
		return uint64(22 + slen + mlen + 8)
	}
	return uint64(22 + slen + 4 + hlen + mlen + 8)
}

func TestEncodedFloorNATSFileStoreAccounting(t *testing.T) {
	uri := testnats.URL(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	kv := testnats.CreateKeyValueOn(t, conn, &nats.KeyValueConfig{
		Bucket:  bus.IntakeHeldBucket,
		Storage: nats.FileStorage,
		History: 1,
	})
	storedInline, storedObject := MinimumStoredRecordBytes()
	streamName := "KV_" + bus.IntakeHeldBucket
	streamBytes := func() (uint64, uint64) {
		t.Helper()
		info, err := js.StreamInfo(streamName)
		if err != nil {
			t.Fatal(err)
		}
		return info.State.Msgs, info.State.Bytes
	}

	// 1. 166 B empty-sender Slack inline via headerless Put -> 256 B.
	r1, id1 := smallestHeldRecord(t, delivery.Slack, "", false)
	key1 := Key(id1)
	wire1 := minimalHeldGobWitness(t, r1)
	if len(wire1) != 166 {
		t.Fatalf("wire1 len = %d, want 166", len(wire1))
	}
	subj1 := "$KV." + bus.IntakeHeldBucket + "." + key1
	if len(subj1) != 60 {
		t.Fatalf("subj1 len = %d, want 60", len(subj1))
	}
	if _, err := kv.Put(key1, wire1); err != nil {
		t.Fatal(err)
	}
	msgs, total := streamBytes()
	want1 := fileStoreMsgSizeRaw(len(subj1), 0, len(wire1))
	if msgs != 1 || total != want1 || want1 != storedInline || want1 != 256 {
		t.Fatalf("after 166 B Put: msgs=%d bytes=%d, want msgs=1 bytes=%d (storedInline=%d)", msgs, total, want1, storedInline)
	}

	// 2. 299 B empty-sender Slack object-backed via headerless Put -> +389 B (total 645 B).
	r2, id2 := smallestHeldRecord(t, delivery.Slack, "", true)
	key2 := Key(id2)
	if key2 == key1 {
		t.Fatalf("object key collided with inline key %q", key1)
	}
	wire2 := minimalHeldGobWitness(t, r2)
	if len(wire2) != 299 {
		t.Fatalf("wire2 len = %d, want 299", len(wire2))
	}
	subj2 := "$KV." + bus.IntakeHeldBucket + "." + key2
	if len(subj2) != 60 {
		t.Fatalf("subj2 len = %d, want 60", len(subj2))
	}
	if _, err := kv.Put(key2, wire2); err != nil {
		t.Fatal(err)
	}
	msgs, after2 := streamBytes()
	delta2 := after2 - total
	want2 := fileStoreMsgSizeRaw(len(subj2), 0, len(wire2))
	if msgs != 2 || delta2 != want2 || want2 != storedObject || want2 != 389 {
		t.Fatalf("after 299 B Put: msgs=%d delta=%d total=%d, want msgs=2 delta=%d (storedObject=%d)", msgs, delta2, after2, want2, storedObject)
	}

	// 3. 182 B supplied-ID Slack inline via Create -> +328 B (total 973 B).
	// Create sends "NATS/1.0\r\nNats-Expected-Last-Subject-Sequence: 0\r\n\r\n" (52 B).
	r3, id3 := smallestHeldRecord(t, delivery.Slack, "a", false)
	key3 := Key(id3)
	wire3 := minimalHeldGobWitness(t, r3)
	if len(wire3) != 182 {
		t.Fatalf("wire3 len = %d, want 182", len(wire3))
	}
	subj3 := "$KV." + bus.IntakeHeldBucket + "." + key3
	if len(subj3) != 60 {
		t.Fatalf("subj3 len = %d, want 60", len(subj3))
	}
	if _, err := kv.Create(key3, wire3); err != nil {
		t.Fatal(err)
	}
	msgs, after3 := streamBytes()
	delta3 := after3 - after2
	const createRev0HeaderLen = len("NATS/1.0\r\nNats-Expected-Last-Subject-Sequence: 0\r\n\r\n")
	want3 := fileStoreMsgSizeRaw(len(subj3), createRev0HeaderLen, len(wire3))
	if msgs != 3 || delta3 != want3 || want3 != 328 || after3 != 973 {
		t.Fatalf("after 182 B Create: msgs=%d delta=%d total=%d, want msgs=3 delta=%d total=973", msgs, delta3, after3, want3)
	}

	// Confirm every stored witness reads back through held.decodeRecord.
	for _, tc := range []struct {
		key  string
		want Record
	}{
		{key1, r1},
		{key2, r2},
		{key3, r3},
	} {
		entry, err := kv.Get(tc.key)
		if err != nil {
			t.Fatalf("kv.Get(%q): %v", tc.key, err)
		}
		got, err := decodeRecord(tc.key, entry.Value())
		if err != nil {
			t.Fatalf("decodeRecord(%q): %v", tc.key, err)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("stored witness %q mismatch: got %+v want %+v", tc.key, got, tc.want)
		}
	}
}
