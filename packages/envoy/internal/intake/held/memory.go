package held

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/metrics"
)

// MemoryTerm is an allocation term including allocator rounding, not an
// allocator measurement. Calibration compares the SUM with total HeapAlloc
// less the identical-population, warmed, no-held baseline.
type MemoryTerm struct {
	Name  string
	Bytes uint64
}

// IndexMemoryLayout is shared by unit calibration and the later resident proof.
// Slots include key recovery/lookup, occupancy slack and empty slots; heaps
// contain handles only. Claims/epochs/directories live inside Store. Growth
// covers old storage while one shard or heap of each route grows. There are no
// count-scaled dead lists, journals, record caches or scheduling snapshots.
type IndexMemoryLayout struct {
	Terms        []MemoryTerm
	Growth       uint64
	RunningFixed uint64
}

func (l IndexMemoryLayout) Retained() uint64 {
	var n uint64
	for _, term := range l.Terms {
		n += term.Bytes
	}
	return n
}

var allocator struct {
	sync.Once
	sizes [68]uint32
}

// allocationRound uses the runtime's size classes, not allocation deltas.
// MemStats omits the final seven classes for compatibility; complete those
// from the pinned Go 1.27 internal/runtime/gc/sizeclasses.go table. Large
// allocations round to its 8-KiB heap page. Pointerful small allocations above
// MinSizeForMallocHeader include the eight-byte header (runtime/msize.go).
func allocationRound(bytes uint64, pointers bool) uint64 {
	if bytes == 0 {
		return 0
	}
	allocator.Do(func() {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		for i, class := range m.BySize {
			allocator.sizes[i] = class.Size
		}
		copy(allocator.sizes[len(m.BySize):], []uint32{19072, 20480, 21760, 24576, 27264, 28672, 32768})
	})
	const maxSmall = 32768
	if bytes <= maxSmall-8 {
		if pointers && bytes > uint64(unsafe.Sizeof(uintptr(0))*8*unsafe.Sizeof(uintptr(0))) {
			bytes += 8
		}
		for _, size := range allocator.sizes {
			if uint64(size) >= bytes {
				return uint64(size)
			}
		}
	}
	return (bytes + 8191) &^ uint64(8191)
}

// Fixed layouts follow Go 1.27 runtime/chan.go:hchan (lock ranking off) and
// metrics.gaugeSet. None is copied per live held record. No production endpoint,
// setting, metric or observer is added for the derivation.
type channelLayout struct {
	count, capacity    uint
	buffer             unsafe.Pointer
	elementSize        uint16
	closed             uint32
	timer, elementType unsafe.Pointer
	send, receive      uint
	receivers, senders [2]unsafe.Pointer
	bubble             unsafe.Pointer
	lock               uintptr
}
type gaugeLayout struct {
	name, help string
	fn         func() []metrics.GaugeSample
}
type methodLayout struct {
	code     uintptr
	receiver unsafe.Pointer
}

// These follow context.cancelCtx/timerCtx and runtime.timeTimer on the same Go.
type cancelContextLayout struct {
	context.Context
	mu       sync.Mutex
	done     atomic.Value
	children map[any]struct{}
	err      atomic.Value
	cause    error
}
type deadlineContextLayout struct {
	cancelContextLayout
	timer    *time.Timer
	deadline time.Time
}
type runtimeTimerLayout struct {
	mu                 uintptr
	atomicState, state uint8
	isChannel, isFake  bool
	blocked, random    uint32
	when, period       int64
	function           func(any, uintptr, int64)
	argument           any
	sequence           uintptr
	timers             unsafe.Pointer
	sendLock           uintptr
	sending            atomic.Int32
}
type timeTimerLayout struct {
	channel     unsafe.Pointer
	initialized bool
	runtimeTimerLayout
}
type workerClosureLayout struct {
	code     uintptr
	captures [7]uintptr
}
type waitGroupGoClosureLayout struct {
	code  uintptr
	group *sync.WaitGroup
	fn    func()
}
type leaderStoredMsgLayout struct {
	subject  string
	sequence uint64
	header   []byte
	data     []byte
	created  time.Time
}
type leaderEntryLayout struct {
	bucket   string
	key      string
	value    []byte
	revision uint64
	created  time.Time
	op       nats.KeyValueOp
	header   nats.Header
}
type swissMapHeaderLayout struct {
	used     uint64
	seed     uintptr
	dirPtr   unsafe.Pointer
	dirLen   int
	globalD  uint8
	globalS  uint8
	writing  uint8
	tomb     bool
	clearSeq uint64
}
type headerGroupLayout struct {
	controls uint64
	slots    [8]struct {
		key   string
		value []string
	}
}
type respMapGroupLayout struct {
	controls uint64
	slots    [8]struct {
		token string
		ch    chan *nats.Msg
	}
}

// refreshWorkerStackBytes bounds one refresh worker goroutine stack.
// Go 1.27 starts goroutines at runtime.stackMin (2 KiB, fixedStack on Linux;
// runtime/stack.go) and caches four power-of-two small-stack orders up to
// fixedStack<<(_NumStackOrders-1) = 16 KiB (_StackCacheSize = 32 KiB,
// _NumStackOrders = 4; runtime/malloc.go). Charging 16 KiB per worker covers
// the JSON + gob decode and NATS leader request call stack.
const refreshWorkerStackBytes uint64 = 16 << 10

// DeriveIndexMemory uses ACTUAL capacities, not an assumed corpus/population.
// slots describes the fixed 512 shards; nil describes an empty index.
// includeTimer includes its registrations in an initially empty registry and
// the configured fixed pools' heap upper bound. Unit calibration starts those
// real pools. Runtime stacks, client caches, GC and non-heap are separate terms
// for the resident proof, never implicitly included in a count-scaled term.
func DeriveIndexMemory(slots []int, heaps [2]int, includeTimer bool) IndexMemoryLayout {
	l := IndexMemoryLayout{Terms: []MemoryTerm{
		{Name: "Store: index directory, epochs, write locks, fixed claims and slice headers", Bytes: allocationRound(uint64(unsafe.Sizeof(Store{})), true)},
		{Name: "two route wake channels", Bytes: 2 * allocationRound(uint64(unsafe.Sizeof(channelLayout{})), false)},
	}}
	var slotBytes, heapBytes uint64
	var shardGrowth [2]uint64
	for shard, capacity := range slots {
		bytes := allocationRound(uint64(capacity)*uint64(unsafe.Sizeof(indexEntry{})), false)
		slotBytes += bytes
		shardGrowth[shard/256] = max(shardGrowth[shard/256], bytes)
	}
	for _, capacity := range heaps {
		heapBytes += allocationRound(uint64(capacity)*uint64(unsafe.Sizeof(handle(0))), false)
	}
	l.Terms = append(l.Terms,
		MemoryTerm{Name: "pointer-free hash slots: key, due, revision, reason, scan and heap position", Bytes: slotBytes},
		MemoryTerm{Name: "two due heaps of slot handles", Bytes: heapBytes},
		MemoryTerm{Name: "extra key lookup, snapshots, dead state and journals", Bytes: 0})
	l.Growth = shardGrowth[0] + shardGrowth[1] + heapBytes
	if includeTimer {
		l.Terms = append(l.Terms,
			MemoryTerm{Name: "Timer", Bytes: allocationRound(uint64(unsafe.Sizeof(Timer{})), true)},
			MemoryTerm{Name: "two metric gauge registrations, method values and registry backing array", Bytes: 2*allocationRound(uint64(unsafe.Sizeof(gaugeLayout{})), true) +
				2*allocationRound(uint64(unsafe.Sizeof(methodLayout{})), true) +
				allocationRound(2*uint64(unsafe.Sizeof(uintptr(0))), true)})
	}
	header := allocationRound(uint64(unsafe.Sizeof(channelLayout{})), true)
	// Pointerful channel buffers are separate allocations from hchan.
	l.RunningFixed = 2*(3*header+
		allocationRound(ConcurrentTriesPerRoute*uint64(unsafe.Sizeof(attemptJob{})), true)+
		allocationRound(ConcurrentTriesPerRoute*uint64(unsafe.Sizeof(tryResult{})), true)+
		allocationRound(uint64(unsafe.Sizeof(error(nil))), true)) +
		header + allocationRound(2*uint64(unsafe.Sizeof(error(nil))), true)
	// Count configured workers/dispatchers/refreshers plus lease/root state,
	// independently of N. Charge the fixed context population a full small
	// child map/group, done channel, timer and cancellation closure even when
	// lazy/shared; no sampled context bytes/record are used.
	fixedContexts := uint64(2*(ConcurrentTriesPerRoute+2) + 4)
	childGroup := uint64(unsafe.Sizeof(struct {
		controls uint64
		keys     [8]any
	}{}))
	contextBytes := allocationRound(uint64(unsafe.Sizeof(deadlineContextLayout{})), true) +
		allocationRound(uint64(unsafe.Sizeof(timeTimerLayout{})), true) + header +
		allocationRound(uint64(unsafe.Sizeof(methodLayout{})), true) +
		allocationRound(6*uint64(unsafe.Sizeof(uintptr(0))), true) + allocationRound(childGroup, true)
	closureBytes := allocationRound(uint64(unsafe.Sizeof(workerClosureLayout{})), true) +
		allocationRound(uint64(unsafe.Sizeof(waitGroupGoClosureLayout{})), true)
	l.RunningFixed += fixedContexts*(contextBytes+closureBytes) + 3*allocationRound(uint64(unsafe.Sizeof(sync.WaitGroup{})), true)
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
	return fixed + uint64(records)*(allocationRound(8*uint64(unsafe.Sizeof(indexEntry{})), false)+allocationRound(4*uint64(unsafe.Sizeof(handle(0))), false))
}

// RefreshBound covers two concurrent bounded page walks, the per-route refresh
// worker pools (on both direct Store.refreshRoute and Timer paths), up to
// RefreshReadsPerRoute concurrent leader reads and failed-scan late replies per
// route, plus old shard/heap storage during growth. Encoded is the actual
// complete gob length; materialized includes rounded strings/body.
func (l IndexMemoryLayout) RefreshBound(listed int, encoded, materialized uint64) uint64 {
	return l.Retained() + l.Growth + 2*refreshRouteBytes(listed, encoded, materialized)
}

func refreshRouteBytes(listed int, encoded, materialized uint64) uint64 {
	var total uint64
	for _, term := range refreshRouteTerms(listed, encoded, materialized) {
		total += term.Bytes
	}
	return total
}

// refreshRouteTerms accounts for every allocation held by one route's bounded
// refresh scan at concurrency RefreshReadsPerRoute.
func refreshRouteTerms(listed int, encoded, materialized uint64) []MemoryTerm {
	reads := uint64(RefreshReadsPerRoute)
	header := allocationRound(uint64(unsafe.Sizeof(channelLayout{})), true)
	rawReply := allocationRound((encoded*4+2)/3+4096, false)
	childGroup := uint64(unsafe.Sizeof(struct {
		controls uint64
		keys     [8]any
	}{}))
	workerClosure := allocationRound(uint64(unsafe.Sizeof(workerClosureLayout{})), true)
	goClosure := allocationRound(uint64(unsafe.Sizeof(waitGroupGoClosureLayout{})), true)

	// Per-call pool fixed state: unbuffered keys channel header, child
	// cancelCtx (with done channel, cancel func and parent child-map entry),
	// WaitGroup, first-error mutex/interface + recordErr closure, visit
	// callback closure, and RefreshReadsPerRoute worker closures.
	cancelCtxBytes := allocationRound(uint64(unsafe.Sizeof(cancelContextLayout{})), true) +
		header + allocationRound(uint64(unsafe.Sizeof(methodLayout{})), true) +
		allocationRound(childGroup, true)
	firstErrBytes := allocationRound(uint64(unsafe.Sizeof(sync.Mutex{})+unsafe.Sizeof(error(nil))), true) + workerClosure
	poolFixed := header + cancelCtxBytes +
		allocationRound(uint64(unsafe.Sizeof(sync.WaitGroup{})), true) +
		firstErrBytes + workerClosure + reads*(workerClosure+goClosure)

	// Leader reply and headers structs per concurrent read: nats.Msg,
	// nats.RawStreamMsg, storedMsg, bus leaderEntry, nats.Header map/group +
	// header backing, per-read JSON request body and JetStream wrapper.
	leaderStructs := allocationRound(uint64(unsafe.Sizeof(nats.Msg{})), true) +
		allocationRound(uint64(unsafe.Sizeof(nats.RawStreamMsg{})), true) +
		allocationRound(uint64(unsafe.Sizeof(leaderStoredMsgLayout{})), true) +
		allocationRound(uint64(unsafe.Sizeof(leaderEntryLayout{})), true) +
		allocationRound(uint64(unsafe.Sizeof(swissMapHeaderLayout{})), true) +
		allocationRound(uint64(unsafe.Sizeof(headerGroupLayout{})), true) +
		allocationRound(256, false) +
		allocationRound(uint64(unsafe.Sizeof([]string(nil))), true) +
		allocationRound(128, false) + allocationRound(128, true)

	// NATS client request bookkeeping (nats.go@v1.55.0 createNewRequestAndSend):
	// each in-flight request creates make(chan *nats.Msg, nats.RequestChanLen)
	// (RequestChanLen = 8), an inbox/token string (_INBOX.<22>.<8>, reserve
	// 64 B), and an entry in Conn.respMap (map[string]chan *nats.Msg).
	respChan := header + allocationRound(nats.RequestChanLen*uint64(unsafe.Sizeof((*nats.Msg)(nil))), true)
	inboxString := allocationRound(64, false)
	respGroups := uint64(1)
	for respGroups*7 < reads {
		respGroups *= 2
	}
	respMap := allocationRound(uint64(unsafe.Sizeof(swissMapHeaderLayout{})), true) +
		2*respGroups*allocationRound(uint64(unsafe.Sizeof(respMapGroupLayout{})), true)
	natsRequestBookkeeping := reads*(respChan+inboxString) + respMap

	// Receipt identity representation held by a worker: compact identity
	// ([16]byte + route + body) inside refreshKey plus key string, public
	// delivery.Identity struct and its route/token/digest strings during
	// checkRecord, and storedRecord/indexEntry merge state.
	keyBytes := allocationRound(uint64(len(delivery.GitHub)+1+2*len(identity{}.token)), false)
	publicIdentity := allocationRound(uint64(unsafe.Sizeof(delivery.Identity{})), true) +
		allocationRound(uint64(len(delivery.GitHub)), false) +
		allocationRound(uint64(2*len(identity{}.token)), false) +
		allocationRound(64, false)
	receiptIdentity := allocationRound(uint64(unsafe.Sizeof(refreshKey{})), true) + keyBytes +
		publicIdentity +
		allocationRound(uint64(unsafe.Sizeof(storedRecord{})), true) +
		allocationRound(uint64(unsafe.Sizeof(indexEntry{})), false)

	// Failed-scan late replies: each cancelled worker leaves at most one
	// request in flight on the wire, so at most RefreshReadsPerRoute late
	// replies per route can arrive transiently after cancellation.
	lateReply := allocationRound(uint64(unsafe.Sizeof(nats.Msg{})), true) + rawReply + inboxString

	return []MemoryTerm{
		{Name: "stored-key page walk", Bytes: StoredKeyPageMemoryBound(min(listed, 100000))},
		{Name: "refresh pool fixed state: closures, WaitGroup, child context, unbuffered channel and first-error", Bytes: poolFixed},
		{Name: "concurrent raw base64 JSON replies", Bytes: reads * rawReply},
		{Name: "concurrent decoded gob bytes", Bytes: reads * allocationRound(encoded, false)},
		{Name: "concurrent materialized records", Bytes: reads * materialized},
		{Name: "concurrent leader reply and header structs", Bytes: reads * leaderStructs},
		{Name: "concurrent NATS client request bookkeeping", Bytes: natsRequestBookkeeping},
		{Name: "concurrent receipt identity representations", Bytes: reads * receiptIdentity},
		{Name: "refresh worker goroutine stacks", Bytes: reads * refreshWorkerStackBytes},
		{Name: "failed-scan late replies", Bytes: reads * lateReply},
	}
}

// This page bound is for valid held-key subjects, not arbitrary legacy keys.
// The decoder streams names into an explicitly doubled sorting slice; it never
// builds a Subjects map, whose term is zero. 4096 reserves fixed response and
// decoder framing. A resident proof must also count its server's actual cluster
// metadata and any invalid/legacy subject lengths, rather than assume this
// valid-held-record workload covers them.
func StoredKeyPageMemoryBound(subjects int) uint64 {
	n := uint64(subjects)
	const subjectBytes uint64 = uint64(len("$KV.") + len(bus.IntakeHeldBucket) + 1 + len(delivery.GitHub) + 1 + 2*len(identity{}.token))
	raw := allocationRound(n*(subjectBytes+24)+4096, false)
	keys := n * allocationRound(subjectBytes, false)
	// Both old and new sorting arrays can be live at a growth boundary.
	sorted := allocationRound(3*max(n, 4)*uint64(unsafe.Sizeof("")), true)
	last := allocationRound(subjectBytes, false)
	return raw + keys + sorted + last
}

func materializedBytes(r Record) uint64 {
	n := allocationRound(uint64(len(r.Delivery.Body)), false)
	for _, s := range [...]string{string(r.Delivery.Route), r.Delivery.Attempt, r.Delivery.Hook, r.Delivery.Event, r.Delivery.SenderID, r.Delivery.Digest, r.Delivery.Object, r.Reason} {
		n += allocationRound(uint64(len(s)), false)
	}
	return n + allocationRound(uint64(unsafe.Sizeof(Record{})), true)
}

// MinimumEncodedRecordBytes counts only mandatory value bytes accepted by
// checkRecord, not an encoder example or the writer's full struct descriptors.
// Gob matches fields by name: wire structs may omit unused fields, have other
// names, or share a recursive descriptor. No descriptor bytes are charged.
//
// Both forms require the shortest route ("slack", 5 bytes), a one-byte attempt,
// a received time (time.Time.UnmarshalBinary accepts at least 15 bytes), and a
// 64-byte lowercase-hex digest. Empty inline bodies and empty Slack senders are
// valid, so neither contributes bytes. This gives 5 + 1 + 15 + 64 = 85.
//
// A bodyless object additionally requires its complete ObjectName (at least
// 5 + 1 + 32 + 1 + 64 + 1 + 1 = 105 bytes) and Size > InlineLimit. Gob's signed
// integer maps that smallest size to 2*(InlineLimit+1): three magnitude bytes
// and one length byte. The object floor is therefore 85 + 105 + 4 = 194.
//
// All descriptor, field-delta, string/byte-length, value-type, terminator and
// message framing bytes are omitted conservatively, as are KV keys, headers
// and stream-message overhead. These deliberately loose floors cover trimmed
// and renamed wire types independently of process-global type IDs; they prove
// no resident-memory fit and impose no new input or storage limit.
func MinimumEncodedRecordBytes() (inline, object uint64) {
	const receivedBytes = 15
	inline = uint64(len(delivery.Slack) + 1 + receivedBytes + 64)
	const objectNameBytes = uint64(len(delivery.Slack) + 1 + 32 + 1 + 64 + 1 + 1)
	const sizeBytes = 4
	return inline, inline + objectNameBytes + sizeBytes
}

// MaximumHeldPopulation uses only required gob fields and the existing byte
// limit. It is neither a memory-fit claim nor a new store/record cap.
func MaximumHeldPopulation(bucketBytes uint64) uint64 {
	inline, object := MinimumEncodedRecordBytes()
	return bucketBytes / min(inline, object)
}
