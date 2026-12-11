package held

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/metrics"
)

// MemoryTerm is an allocation term including allocator rounding, not an
// allocator measurement. Calibration compares the SUM with total HeapAlloc
// less the identical-population, warmed, no-held baseline.
type MemoryTerm struct { Name string; Bytes uint64 }

// IndexMemoryLayout is shared by unit calibration and the later resident proof.
// Slots include key recovery/lookup, occupancy slack and empty slots; heaps
// contain handles only. Claims/epochs/directories live inside Store. Growth
// covers old storage while one shard or heap of each route grows. There are no
// count-scaled dead lists, journals, record caches or scheduling snapshots.
type IndexMemoryLayout struct {
	Terms []MemoryTerm
	Growth uint64
	RunningFixed uint64
}
func (l IndexMemoryLayout) Retained() uint64 {
	var n uint64
	for _, term := range l.Terms { n += term.Bytes }
	return n
}

var allocator struct { sync.Once; sizes [len((runtime.MemStats{}).BySize)]uint32 }

// allocationRound uses this runtime's reported size CLASSES, not allocation
// deltas. Large spans round to Go 1.27's 8-KiB heap page
// (internal/runtime/gc.PageShift). Pointerful small allocations above
// MinSizeForMallocHeader include its eight-byte malloc header. Classes omitted
// by MemStats's compatibility table conservatively round to a whole heap page.
// The module pins Go; an allocator change requires calibration, not an old
// bytes/record claim.
func allocationRound(bytes uint64, pointers bool) uint64 {
	if bytes == 0 { return 0 }
	allocator.Do(func() {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		for i, class := range m.BySize { allocator.sizes[i] = class.Size }
	})
	const maxSmall = 32768
	if bytes <= maxSmall {
		if pointers && bytes > uint64(unsafe.Sizeof(uintptr(0))*8*unsafe.Sizeof(uintptr(0))) { bytes += 8 }
		for _, size := range allocator.sizes { if uint64(size) >= bytes { return uint64(size) } }
	}
	return (bytes+8191)&^uint64(8191)
}

// Fixed layouts follow Go 1.27 runtime/chan.go:hchan (lock ranking off) and
// metrics.gaugeSet. None is copied per live held record. No production endpoint,
// setting, metric or observer is added for the derivation.
type channelLayout struct {
	count, capacity uint
	buffer unsafe.Pointer
	elementSize uint16
	closed uint32
	timer, elementType unsafe.Pointer
	send, receive uint
	receivers, senders [2]unsafe.Pointer
	bubble unsafe.Pointer
	lock uintptr
}
type gaugeLayout struct { name, help string; fn func() []metrics.GaugeSample }
type methodLayout struct { code uintptr; receiver unsafe.Pointer }

// These follow context.cancelCtx/timerCtx and runtime.timeTimer on the same Go.
type cancelContextLayout struct {
	context.Context
	mu sync.Mutex
	done atomic.Value
	children map[any]struct{}
	err atomic.Value
	cause error
}
type deadlineContextLayout struct { cancelContextLayout; timer *time.Timer; deadline time.Time }
type runtimeTimerLayout struct {
	mu uintptr
	atomicState, state uint8
	isChannel, isFake bool
	blocked, random uint32
	when, period int64
	function func(any, uintptr, int64)
	argument any
	sequence uintptr
	timers unsafe.Pointer
	sendLock uintptr
	sending atomic.Int32
}
type timeTimerLayout struct { channel unsafe.Pointer; initialized bool; runtimeTimerLayout }
type workerClosureLayout struct { code uintptr; captures [7]uintptr }

// DeriveIndexMemory uses ACTUAL capacities, not an assumed corpus/population.
// slots describes the fixed 512 shards; nil describes an empty index.
// includeTimer includes its registrations in an initially empty registry and
// the configured fixed pools' heap upper bound. Unit calibration starts those
// real pools. Runtime stacks, client caches, GC and non-heap are separate terms
// for the resident proof, never implicitly included in a count-scaled term.
func DeriveIndexMemory(slots []int, heaps [2]int, includeTimer bool) IndexMemoryLayout {
	l := IndexMemoryLayout{Terms: []MemoryTerm{
		{Name: "Store: index directory, epochs, write locks, fixed claims and slice headers", Bytes: allocationRound(uint64(unsafe.Sizeof(Store{})), true)},
		{Name: "two route wake channels", Bytes: 2*allocationRound(uint64(unsafe.Sizeof(channelLayout{})), false)},
	}}
	var slotBytes, heapBytes uint64
	var shardGrowth [2]uint64
	for shard, capacity := range slots {
		bytes := allocationRound(uint64(capacity)*uint64(unsafe.Sizeof(indexEntry{})), false)
		slotBytes += bytes
		shardGrowth[shard/256] = max(shardGrowth[shard/256], bytes)
	}
	for _, capacity := range heaps { heapBytes += allocationRound(uint64(capacity)*uint64(unsafe.Sizeof(handle(0))), false) }
	l.Terms = append(l.Terms,
		MemoryTerm{Name: "pointer-free hash slots: key, due, revision, reason, scan and heap position", Bytes: slotBytes},
		MemoryTerm{Name: "two due heaps of slot handles", Bytes: heapBytes},
		MemoryTerm{Name: "extra key lookup, snapshots, dead state and journals", Bytes: 0})
	l.Growth = shardGrowth[0]+shardGrowth[1]+heapBytes
	if includeTimer {
		l.Terms = append(l.Terms,
			MemoryTerm{Name: "Timer", Bytes: allocationRound(uint64(unsafe.Sizeof(Timer{})), true)},
			MemoryTerm{Name: "two metric gauge registrations, method values and registry backing array", Bytes:
				2*allocationRound(uint64(unsafe.Sizeof(gaugeLayout{})), true)+
				2*allocationRound(uint64(unsafe.Sizeof(methodLayout{})), true)+
				allocationRound(2*uint64(unsafe.Sizeof(uintptr(0))), true)})
	}
	header := allocationRound(uint64(unsafe.Sizeof(channelLayout{})), true)
	// Pointerful channel buffers are separate allocations from hchan.
	l.RunningFixed = 2*(3*header+
		allocationRound(ConcurrentTriesPerRoute*uint64(unsafe.Sizeof(attemptJob{})), true)+
		allocationRound(ConcurrentTriesPerRoute*uint64(unsafe.Sizeof(tryResult{})), true)+
		allocationRound(uint64(unsafe.Sizeof(error(nil))), true))+
		header+allocationRound(2*uint64(unsafe.Sizeof(error(nil))), true)
	// Count configured workers/dispatchers/refreshers plus lease/root state,
	// independently of N. Charge the fixed context population a full small
	// child map/group, done channel, timer and cancellation closure even when
	// lazy/shared; no sampled context bytes/record are used.
	fixedContexts := uint64(2*(ConcurrentTriesPerRoute+2)+4)
	childGroup := uint64(unsafe.Sizeof(struct { controls uint64; keys [8]any }{}))
	contextBytes := allocationRound(uint64(unsafe.Sizeof(deadlineContextLayout{})), true)+
		allocationRound(uint64(unsafe.Sizeof(timeTimerLayout{})), true)+header+
		allocationRound(uint64(unsafe.Sizeof(methodLayout{})), true)+
		allocationRound(6*uint64(unsafe.Sizeof(uintptr(0))), true)+allocationRound(childGroup, true)
	closureBytes := allocationRound(uint64(unsafe.Sizeof(workerClosureLayout{})), true)+
		allocationRound(uint64(unsafe.Sizeof(struct { code uintptr; group *sync.WaitGroup; fn func() }{})), true)
	l.RunningFixed += fixedContexts*(contextBytes+closureBytes)+3*allocationRound(uint64(unsafe.Sizeof(sync.WaitGroup{})), true)
	if includeTimer {
		l.Terms = append(l.Terms, MemoryTerm{Name: "configured route pools, channel buffers, closures, contexts and timers (fixed upper bound)", Bytes: l.RunningFixed})
	}
	return l
}

// IndexMemoryUpperBound is the ONE-SIDED churn bound at independently known
// live records PLUS at most this round's changes. Shrink hysteresis allows at
// most eight slots per live entry and four handles per queued entry. Rounding
// each allowance separately covers fragmentation across shards. Never use
// lifetime writes or a past maximum instead of that live-plus-current count.
func IndexMemoryUpperBound(records int) uint64 {
	fixed := DeriveIndexMemory(nil, [2]int{}, true).Retained()
	return fixed+uint64(records)*(allocationRound(8*uint64(unsafe.Sizeof(indexEntry{})), false)+allocationRound(4*uint64(unsafe.Sizeof(handle(0))), false))
}

// RefreshBound covers two concurrent bounded page walks and current decoded
// records, plus old shard/heap storage during growth. Encoded is the actual
// complete gob length; materialized includes rounded strings/body. Page raw
// bytes, names, sorting storage/growth and last-subject retention are separate.
func (l IndexMemoryLayout) RefreshBound(listed int, encoded, materialized uint64) uint64 {
	page := StoredKeyPageMemoryBound(min(listed, 100000))
	// Leader replies carry base64 JSON as well as decoded gob bytes. At most
	// one read and decoded record per route survive the paused-decode seam.
	decode := allocationRound((encoded*4+2)/3+4096, false)+allocationRound(encoded, false)+materialized
	return l.Retained()+l.Growth+l.RunningFixed+2*(page+decode)
}

// This page bound is for valid held-key subjects, not arbitrary legacy keys.
// The decoder streams names into an explicitly doubled sorting slice; it never
// builds a Subjects map, whose term is zero. 4096 reserves fixed response and
// decoder framing. A resident proof must also count its server's actual cluster
// metadata and any invalid/legacy subject lengths, rather than assume this
// valid-held-record workload covers them.
func StoredKeyPageMemoryBound(subjects int) uint64 {
	n := uint64(subjects)
	const subjectBytes = len("$KV.")+len(bus.IntakeHeldBucket)+1+len(delivery.GitHub)+1+2*len(identity{}.token)
	raw := allocationRound(n*(subjectBytes+24)+4096, false)
	keys := n*allocationRound(subjectBytes, false)
	// Both old and new sorting arrays can be live at a growth boundary.
	sorted := allocationRound(3*max(n, 4)*uint64(unsafe.Sizeof("")), true)
	last := allocationRound(subjectBytes, false)
	return raw+keys+sorted+last
}

func materializedBytes(r Record) uint64 {
	n := allocationRound(uint64(len(r.Delivery.Body)), false)
	for _, s := range [...]string{string(r.Delivery.Route), r.Delivery.Attempt, r.Delivery.Hook, r.Delivery.Event, r.Delivery.SenderID, r.Delivery.Digest, r.Delivery.Object, r.Reason} {
		n += allocationRound(uint64(len(s)), false)
	}
	return n+allocationRound(uint64(unsafe.Sizeof(Record{})), true)
}

var minimumRecord struct { sync.Once; inline, object uint64 }

// Derive a conservative VALID-stored-delivery floor from required fields, not
// a corpus or 36-byte IDs. An empty inline body is valid storage even though a
// processor acknowledges malformed JSON instead of holding it; permitting it
// only lowers the floor. Object metadata is evaluated separately, with the
// shortest permitted attempt/id and first object-backed size. Optional reason,
// event/hook, tries and NextTry are empty/zero; SetNextTry permits zero.
// Headers, keys and per-message overhead are omitted, conservatively.
func MinimumEncodedRecordBytes() (inline, object uint64) {
	minimumRecord.Do(func() {
		sum := sha256.Sum256(nil)
		d := delivery.Delivery{Route: delivery.Slack, Attempt: "a", SenderID: "a",
			Received: time.Date(1, 1, 1, 0, 0, 0, 1, time.UTC), Digest: hex.EncodeToString(sum[:])}
		if _, err := d.Message(); err != nil { panic(err) }
		data, err := encode(Record{Delivery: d})
		if err != nil { panic(err) }
		minimumRecord.inline = uint64(len(data))
		// Hash a known valid JSON object of the first object-backed size
		// with fixed scratch, not a resident body or generated population.
		hash := sha256.New()
		_, _ = hash.Write([]byte("{}"))
		var spaces [4096]byte
		for i := range spaces { spaces[i] = ' ' }
		for left := delivery.InlineLimit+1-2; left > 0; {
			n := min(left, len(spaces))
			_, _ = hash.Write(spaces[:n])
			left -= n
		}
		d.Size = delivery.InlineLimit+1
		d.Digest = hex.EncodeToString(hash.Sum(nil))
		d.Object = delivery.ObjectName(d.Route, d.SenderID, d.Digest, d.Attempt)
		data, err = encode(Record{Delivery: d})
		if err != nil { panic(err) }
		minimumRecord.object = uint64(len(data))
	})
	return minimumRecord.inline, minimumRecord.object
}

// MaximumHeldPopulation uses only required gob fields and the existing byte
// limit. It is neither a memory-fit claim nor a new store/record cap.
func MaximumHeldPopulation(bucketBytes uint64) uint64 {
	inline, object := MinimumEncodedRecordBytes()
	return bucketBytes/min(inline, object)
}
