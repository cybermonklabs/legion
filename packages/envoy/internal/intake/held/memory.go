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
	"github.com/sjawhar/envoy/internal/intake/admission"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/metrics"
)

// MemoryTerm is an allocation term including allocator rounding, not an
// allocator measurement. Calibration compares the sum of a layout's Terms with
// total HeapAlloc less the identical-population, warmed, no-held baseline.
type MemoryTerm struct {
	Name  string
	Bytes uint64
}

// Calibration measures a running timer without an admission function, due
// records or in-flight requests, so attempt-only and active-concurrency
// allocations are reserves rather than retained terms. Every one-sided bound
// includes those reserves.
type IndexMemoryLayout struct {
	Terms    []MemoryTerm
	Reserves []MemoryTerm
	Growth   uint64
}

func (l IndexMemoryLayout) Retained() uint64 { return memoryTermBytes(l.Terms) }

func (l IndexMemoryLayout) UpperBound() uint64 {
	return l.Retained() + memoryTermBytes(l.Reserves)
}

func memoryTermBytes(terms []MemoryTerm) uint64 {
	var n uint64
	for _, term := range terms {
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

// Go 1.27 runtime/runtime2.go:sudog. The channel element and channel fields are
// maybeTraceablePtr values (pointer plus uintptr), not single machine words.
// On amd64/arm64 this is 104 bytes, rounded to the 112-byte pointerful class.
type sudogLayout struct {
	g, next, previous unsafe.Pointer
	element           struct {
		pointer unsafe.Pointer
		address uintptr
	}
	acquired, released         int64
	ticket                     uint32
	isSelect, success          bool
	waiters                    uint16
	parent, waitLink, waitTail unsafe.Pointer
	channel                    struct {
		pointer unsafe.Pointer
		address uintptr
	}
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
type swissTableLayout struct {
	used, capacity, growthLeft uint16
	localDepth                 uint8
	index                      int
	groups                     struct {
		data       unsafe.Pointer
		lengthMask uint64
	}
}
type childMapGroupLayout struct {
	controls uint64
	keys     [8]any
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
type subscriptionMapGroupLayout struct {
	controls uint64
	slots    [8]struct {
		sid          int64
		subscription *nats.Subscription
	}
}

// Go 1.27 time/zoneinfo.go:zone and zoneTrans, allocated as one-element
// backing arrays alongside time.Location by time.fixedZone.
type timeZoneLayout struct {
	name   string
	offset int
	isDST  bool
}
type timeZoneTransLayout struct {
	when         int64
	index        uint8
	isstd, isutc bool
}

// refreshWorkerStackBytes charges the top cached small-stack class, NOT a
// maximum goroutine stack. Go can grow beyond it. The resident proof retains
// an additional conservative stack reserve for refresh workers and their
// bounded I/O children, and reports actual StackInuse separately from HeapAlloc.
const refreshWorkerStackBytes uint64 = 16 << 10

type IndexCapacities struct {
	Shards          [indexShards]int
	Slabs           [2]int
	SlabDirectories [2]int
}

func (x *heldIndex) capacities() IndexCapacities {
	var c IndexCapacities
	for shard := range c.Shards {
		c.Shards[shard] = cap(x.shards[shard].slots)
	}
	for route := range c.Slabs {
		c.Slabs[route] = len(x.slabs[route])
		c.SlabDirectories[route] = cap(x.slabs[route])
	}
	return c
}

// Calibration uses actual capacities, not a population-based bound. A nil
// capacities value describes an empty index. Stacks and non-heap memory remain
// separate resident-proof terms.
func DeriveIndexMemory(capacities *IndexCapacities, heaps [2]int, includeTimer bool) IndexMemoryLayout {
	l := IndexMemoryLayout{Terms: []MemoryTerm{
		{Name: "Store: index directory, epochs, write locks, fixed claims and slice headers", Bytes: allocationRound(uint64(unsafe.Sizeof(Store{})), true)},
		{Name: "two route wake channels", Bytes: 2 * allocationRound(uint64(unsafe.Sizeof(channelLayout{})), false)},
	}}
	var slabBytes, directoryBytes, slotBytes, heapBytes uint64
	var shardGrowth [2]uint64
	if capacities != nil {
		for route, slabs := range capacities.Slabs {
			slabBytes += uint64(slabs) * allocationRound(uint64(unsafe.Sizeof(entrySlab{})), false)
			directoryBytes += allocationRound(uint64(capacities.SlabDirectories[route])*uint64(unsafe.Sizeof((*entrySlab)(nil))), true)
		}
		for shard, capacity := range capacities.Shards {
			bytes := allocationRound(uint64(capacity)*uint64(unsafe.Sizeof(uint32(0))), false)
			slotBytes += bytes
			shardGrowth[shard/256] = max(shardGrowth[shard/256], bytes)
		}
	}
	for _, capacity := range heaps {
		heapBytes += allocationRound(uint64(capacity)*uint64(unsafe.Sizeof(handle(0))), false)
	}
	l.Terms = append(l.Terms,
		MemoryTerm{Name: "pointer-free entry slabs: key, due, revision, reason, scan and heap position", Bytes: slabBytes},
		MemoryTerm{Name: "two slab directories", Bytes: directoryBytes},
		MemoryTerm{Name: "pointer-free hash slots of slab handles", Bytes: slotBytes},
		MemoryTerm{Name: "two due heaps of slab handles", Bytes: heapBytes},
		MemoryTerm{Name: "extra key lookup, snapshots, dead state and journals", Bytes: 0})
	l.Growth = shardGrowth[0] + shardGrowth[1] + heapBytes + directoryBytes
	if includeTimer {
		l.Terms = append(l.Terms,
			MemoryTerm{Name: "Timer", Bytes: allocationRound(uint64(unsafe.Sizeof(Timer{})), true)},
			MemoryTerm{Name: "two metric gauge registrations, method values and registry backing array", Bytes: 2*allocationRound(uint64(unsafe.Sizeof(gaugeLayout{})), true) +
				2*allocationRound(uint64(unsafe.Sizeof(methodLayout{})), true) +
				allocationRound(2*uint64(unsafe.Sizeof(uintptr(0))), true)})
		header := allocationRound(uint64(unsafe.Sizeof(channelLayout{})), true)
		method := allocationRound(uint64(unsafe.Sizeof(methodLayout{})), true)
		// Pointerful channel buffers are separate allocations from hchan.
		pools := 2*(3*header+
			allocationRound(ConcurrentTriesPerRoute*uint64(unsafe.Sizeof(attemptJob{})), true)+
			allocationRound(ConcurrentTriesPerRoute*uint64(unsafe.Sizeof(tryResult{})), true)+
			allocationRound(uint64(unsafe.Sizeof(error(nil))), true)) +
			header + allocationRound(2*uint64(unsafe.Sizeof(error(nil))), true)
		// Count configured workers/dispatchers/refreshers plus lease/root state,
		// independently of N. Charge each context a full small child map/group,
		// done channel, timer and cancellation closure even when lazy/shared; no
		// sampled context bytes/record are used. Dispatchers, refreshers, lease
		// and root build theirs while running. A worker builds its attempt
		// context only inside try, after its dispatcher claims a due record, so
		// the workers' contexts are reserves.
		goroutines := uint64(2*(ConcurrentTriesPerRoute+2) + 4)
		attempts := uint64(2 * ConcurrentTriesPerRoute)
		childGroup := uint64(unsafe.Sizeof(childMapGroupLayout{}))
		contextBytes := allocationRound(uint64(unsafe.Sizeof(deadlineContextLayout{})), true) +
			allocationRound(uint64(unsafe.Sizeof(timeTimerLayout{})), true) + header + method +
			allocationRound(6*uint64(unsafe.Sizeof(uintptr(0))), true) + allocationRound(childGroup, true)
		closureBytes := allocationRound(uint64(unsafe.Sizeof(workerClosureLayout{})), true) +
			allocationRound(uint64(unsafe.Sizeof(waitGroupGoClosureLayout{})), true)
		pools += goroutines*closureBytes + (goroutines-attempts)*contextBytes +
			3*allocationRound(uint64(unsafe.Sizeof(sync.WaitGroup{})), true) +
			2*allocationRound(uint64(unsafe.Sizeof([ConcurrentTriesPerRoute]pendingAttempt{})), true)
		// Idle workers select on two channels and dispatchers on five. A
		// dispatcher's sixth case, admission readiness, stays a nil channel
		// without an admission function, and selectgo takes no waiter for a
		// nil channel (runtime/select.go). Refreshers and the lease renewal
		// sleep on two. The root waits on one route result. These live
		// waiters are distinct from runtime P.sudogbuf's 128 cached objects
		// per actual GOMAXPROCS. GC clears only the CENTRAL cache
		// (runtime/mgc.go:clearpools); the per-P caches survive it.
		waiter := allocationRound(uint64(unsafe.Sizeof(sudogLayout{})), true)
		live := uint64(2*(2*ConcurrentTriesPerRoute+5+2) + 3)
		l.Terms = append(l.Terms,
			MemoryTerm{Name: "configured route pools, channel buffers, closures, contexts and timers (fixed upper bound)", Bytes: pools},
			MemoryTerm{Name: "live configured pool/root/lease select waiters", Bytes: live * waiter},
			MemoryTerm{Name: "runtime per-P sudog caches (128 entries per actual P)", Bytes: uint64(runtime.GOMAXPROCS(0)) * 128 * waiter})
		// With an admission function, each route registers at most eight
		// claims, each with a Ticket, ready channel and release method; each
		// held gate keeps a bounded waiter heap, and the dispatcher also waits
		// on readiness. Incoming gates remain a processor-stage term. The client
		// response and subscription registries are reserves because the pinned
		// nats.go fork releases empty maps and rebases after churn, leaving no
		// historical growth above the warmed calibration baseline once requests
		// join and flush, while active concurrency owns both backing maps
		// during registryRebase.
		l.Reserves = []MemoryTerm{
			{Name: "worker attempt contexts and timers", Bytes: attempts * contextBytes},
			{Name: "registered admission tickets, ready channels, release methods, waiter heaps and held gates", Bytes: 2 * (ConcurrentTriesPerRoute*(allocationRound(uint64(unsafe.Sizeof(admission.Ticket{})), true)+header+method) +
				allocationRound(ConcurrentTriesPerRoute*uint64(unsafe.Sizeof(uintptr(0))), true) +
				allocationRound(uint64(unsafe.Sizeof(admission.Gate{})), true))},
			{Name: "dispatcher admission-readiness select waiters", Bytes: 2 * waiter},
			{Name: "client response map active and rebase backing at bounded refresh/page/control concurrency", Bytes: responseMapBytes(2*RefreshReadsPerRoute + 4)},
			{Name: "client subscription map active and rebase backing at bounded refresh concurrency", Bytes: subscriptionMapBytes(2*RefreshReadsPerRoute + 4)},
		}
	}
	return l
}

// Each route can retain one partial slab. Hash and heap hysteresis each retain
// at most four uint32 handles per live record, regardless of shard skew.
// Eight directory pointers per slab cover old and new directories during a
// shrink; two heap pages cover their allocator rounding. Entry slabs never copy.
func IndexMemoryUpperBound(records int) uint64 {
	fixed := DeriveIndexMemory(nil, [2]int{}, true).UpperBound()
	if records == 0 {
		return fixed
	}
	slabs := (uint64(records)+511)/512 + 1
	directories := 8*slabs*uint64(unsafe.Sizeof((*entrySlab)(nil))) + 2*8192
	return fixed + slabs*allocationRound(uint64(unsafe.Sizeof(entrySlab{})), false) +
		directories + uint64(records)*(4*4+4*4)
}

// records bounds simultaneous live entries throughout the capacity history,
// including only the current round's changes, up to the proof's 10,241,000.
// Growth's old and new arrays already fit four handles per record. A shrink
// needs its new array as well as the at-rest storage. Store.mu serializes hash
// and heap resizes, so their additional allocations need a maximum, not a sum.
// Directory resize overlap is already in IndexMemoryUpperBound. Unreachable
// storage after a mutation returns belongs to the separate GC allowance.
func IndexResizeTransientUpperBound(records int) uint64 {
	if records <= 0 {
		return 0
	}
	live := uint64(records)
	slotBytes := uint64(unsafe.Sizeof(uint32(0)))
	handleBytes := uint64(unsafe.Sizeof(handle(0)))
	slotCapacity, heapCapacity := uint64(4), uint64(4)
	for slotCapacity/4*3 < live {
		slotCapacity *= 2
	}
	for heapCapacity < live {
		heapCapacity *= 2
	}
	var slotShrink, heapShrink uint64
	if slotCapacity >= 8 {
		slotShrink = allocationRound(slotCapacity/2*slotBytes, false)
	}
	if heapCapacity >= 8 {
		remaining := heapCapacity/4 - 1
		capacity := uint64(4)
		for capacity < remaining {
			capacity *= 2
		}
		heapShrink = allocationRound(capacity*handleBytes, false)
	}
	return max(slotShrink, heapShrink)
}

// RefreshBound covers both routes' refresh scans, each with its worker pool (on
// both direct Store.refreshRoute and Timer paths), RefreshReadsPerRoute
// concurrent leader reads with their confirmed-request bookkeeping, and
// failed-scan late replies, plus old shard/heap storage during growth, above
// the layout's UpperBound. No term scales with the population: each worker
// holds one message at a time and the scan holds no listing. Encoded is the
// actual complete gob length; materialized includes rounded strings, body and
// owned decoded time locations.
func (l IndexMemoryLayout) RefreshBound(encoded, materialized uint64) uint64 {
	return l.UpperBound() + l.Growth + 2*refreshRouteBytesAt(RefreshReadsPerRoute, encoded, materialized)
}

func refreshRouteBytesAt(reads, encoded, materialized uint64) uint64 {
	return memoryTermBytes(refreshRouteTermsAt(reads, encoded, materialized))
}

// refreshRouteTermsAt accounts for every allocation held by one route's bounded
// refresh scan at the given read concurrency.
func refreshRouteTermsAt(reads, encoded, materialized uint64) []MemoryTerm {
	header := allocationRound(uint64(unsafe.Sizeof(channelLayout{})), true)
	signal := allocationRound(uint64(unsafe.Sizeof(channelLayout{})), false)
	method := allocationRound(uint64(unsafe.Sizeof(methodLayout{})), true)
	timer := allocationRound(uint64(unsafe.Sizeof(timeTimerLayout{})), true)
	rawReply := allocationRound((encoded*4+2)/3+4096, false)
	childGroup := allocationRound(uint64(unsafe.Sizeof(childMapGroupLayout{})), true)
	closure := allocationRound(uint64(unsafe.Sizeof(workerClosureLayout{})), true)
	goClosure := allocationRound(uint64(unsafe.Sizeof(waitGroupGoClosureLayout{})), true)
	// A cancelCtx with its done channel, cancel func and its parent's
	// child-map entry.
	cancelContext := allocationRound(uint64(unsafe.Sizeof(cancelContextLayout{})), true) + header + method + childGroup
	deadlineContext := allocationRound(uint64(unsafe.Sizeof(deadlineContextLayout{})), true) + timer + header + method + childGroup

	// The scan's state and the one pool that runs at a time (the walk, the
	// tail's walk, then the reconcile): its child context, WaitGroup, mutex
	// and first error, each captured on its own, its work closure, chunk or
	// shard cursor, the probe's read with its epochs, and each worker's
	// closures.
	poolFixed := allocationRound(uint64(unsafe.Sizeof(refreshScan{})), true) +
		allocationRound(uint64(unsafe.Sizeof(routeRead{})), true) +
		allocationRound(uint64(unsafe.Sizeof(chunkCursor{})), false) +
		cancelContext +
		allocationRound(uint64(unsafe.Sizeof(sync.WaitGroup{})), true) +
		allocationRound(uint64(unsafe.Sizeof(sync.Mutex{})), false) +
		allocationRound(uint64(unsafe.Sizeof(error(nil))), true) +
		closure + reads*(closure+goClosure)

	// Leader reply and headers structs per concurrent read: the reply's
	// nats.Msg, the decoded answer and its message, subject and header block,
	// nats.Header map/group and value backing, nats.RawStreamMsg and the boxed
	// bus leaderEntry.
	leaderStructs := allocationRound(uint64(unsafe.Sizeof(nats.Msg{})), true) +
		allocationRound(uint64(unsafe.Sizeof(nats.RawStreamMsg{})), true) +
		allocationRound(uint64(unsafe.Sizeof(leaderStoredMsgLayout{})), true) +
		allocationRound(uint64(unsafe.Sizeof(leaderEntryLayout{})), true) +
		allocationRound(uint64(unsafe.Sizeof(swissMapHeaderLayout{})), true) +
		allocationRound(uint64(unsafe.Sizeof(headerGroupLayout{})), true) +
		allocationRound(256, false) +
		allocationRound(uint64(unsafe.Sizeof([]string(nil))), true) +
		allocationRound(128, false) + allocationRound(128, true)

	// The bus's confirmed request of each concurrent read
	// (requestConfirmedBounded): its inbox string (reserve 64 B), its
	// nats.Subscription and reply channel of nats.RequestChanLen slots, the
	// JSON request body, request subject, the two outgoing nats.Msg values and
	// the SUB and UNSUB protocol lines, the read's deadline context, the
	// connection watch's context and goroutine closure, the flush's channel and
	// timer, the two bounded reads of the connection's state with their
	// channels and closures, and the raw send's count. The map of the
	// connection's subscriptions it grows is DeriveIndexMemory's.
	inboxString := allocationRound(64, false)
	replyChannel := header + allocationRound(nats.RequestChanLen*uint64(unsafe.Sizeof((*nats.Msg)(nil))), true)
	stateRead := header + allocationRound(64, true) + closure
	confirmedRequest := inboxString + replyChannel +
		allocationRound(uint64(unsafe.Sizeof(nats.Subscription{})), true) +
		2*allocationRound(128, false) + allocationRound(64, false) +
		2*allocationRound(uint64(unsafe.Sizeof(nats.Msg{})), true) +
		2*allocationRound(128, false) +
		deadlineContext + cancelContext + closure +
		signal + timer +
		2*stateRead +
		allocationRound(64, true)

	// Receipt identity representation held by a worker: the key string a
	// reread builds from the compact identity, the public delivery.Identity
	// struct and its route/token/digest strings during checkRecord, and
	// storedRecord/indexEntry merge state.
	keyBytes := allocationRound(uint64(len(delivery.GitHub)+1+2*len(identity{}.token)), false)
	publicIdentity := allocationRound(uint64(unsafe.Sizeof(delivery.Identity{})), true) +
		allocationRound(uint64(len(delivery.GitHub)), false) +
		allocationRound(uint64(2*len(identity{}.token)), false) +
		allocationRound(64, false)
	receiptIdentity := keyBytes + publicIdentity +
		allocationRound(uint64(unsafe.Sizeof(storedRecord{})), true) +
		allocationRound(uint64(unsafe.Sizeof(indexEntry{})), false)

	// Failed-scan late replies: each cancelled worker leaves at most one
	// request in flight on the wire, so at most RefreshReadsPerRoute late
	// replies per route can arrive transiently after cancellation.
	lateReply := allocationRound(uint64(unsafe.Sizeof(nats.Msg{})), true) + rawReply + inboxString

	return []MemoryTerm{
		{Name: "refresh pool fixed state: scan, probe read, cursor, closures, WaitGroup, child context and first-error", Bytes: poolFixed},
		{Name: "concurrent raw base64 JSON replies", Bytes: reads * rawReply},
		{Name: "concurrent decoded gob bytes", Bytes: reads * allocationRound(encoded, false)},
		{Name: "concurrent materialized records", Bytes: reads * materialized},
		{Name: "concurrent leader reply and header structs", Bytes: reads * leaderStructs},
		{Name: "concurrent NATS client request bookkeeping", Bytes: reads * confirmedRequest},
		{Name: "concurrent receipt identity representations", Bytes: reads * receiptIdentity},
		{Name: "refresh worker goroutine stacks", Bytes: reads * refreshWorkerStackBytes},
		{Name: "connection-watch goroutine stacks", Bytes: reads * refreshWorkerStackBytes},
		{Name: "failed-scan late replies", Bytes: reads * lateReply},
		{Name: "refresh worker/request select waiters", Bytes: (4*reads + 5) * allocationRound(uint64(unsafe.Sizeof(sudogLayout{})), true)},
	}
}

// responseMapBytes charges nats.Conn's respMap (map[string]chan *nats.Msg)
// under the pinned nats.go fork's registryInsert/registryRemove/registryRebase
// lifecycle (request_ownership.go). Each request inserts in
// createNewRequestAndSendContext and removes on reply (respHandler), failed
// publish, timeout or cancellation (cancelResponse); when empty,
// registryRebase sets respMap to nil.
func responseMapBytes(reads uint64) uint64 {
	return registryMapBytes(reads, uint64(unsafe.Sizeof(respMapGroupLayout{})))
}

// subscriptionMapBytes charges nats.Conn's subs (map[int64]*nats.Subscription)
// under the pinned nats.go fork's registryInsert/registryRemove/registryRebase
// lifecycle (subscribeLockedContext, detachSubscription, removeSub). Each
// confirmed refresh read subscribes an inbox and detaches it once its wait
// ends; after churn, registryRebase shrinks subs back to live entries (only
// the warmed connection's respMux at rest in calibration).
func subscriptionMapBytes(subscriptions uint64) uint64 {
	return registryMapBytes(subscriptions, uint64(unsafe.Sizeof(subscriptionMapGroupLayout{})))
}

// registryMapBytes is the peak live backing of a single-table Go 1.27 SwissMap
// (at most 1024 slots, entries <= 448) under registryRebase, in groups of
// groupBytes. Maintaining inserts-len <= len caps used+tombstones at
// 2*entries-1 < 7*(2*groups), so one map never grows past 2*groups groups
// (internal/runtime/maps/table.go). Rebuilding in registryRebase temporarily
// owns both the outgoing map (at most 2*groups) and fresh := make(map, len)
// (at most groups), which strictly dominates Go runtime table.grow overlap.
func registryMapBytes(entries, groupBytes uint64) uint64 {
	groups := uint64(1)
	for groups*7 < entries {
		groups *= 2
	}
	return swissMapTableBytes(2*groups, groupBytes) + swissMapTableBytes(groups, groupBytes)
}

func swissMapTableBytes(groups, groupBytes uint64) uint64 {
	return allocationRound(uint64(unsafe.Sizeof(swissMapHeaderLayout{})), true) +
		allocationRound(uint64(unsafe.Sizeof(swissTableLayout{})), true) +
		allocationRound(uint64(unsafe.Sizeof(uintptr(0))), true) +
		allocationRound(groups*groupBytes, true)
}

// StoredKeyPageMemoryBound is the conservative heap allowance for one
// VisitStoredKeys STREAM.INFO subject page of subjects entries.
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
	for _, s := range [...]string{string(r.Delivery.Route), r.Delivery.Attempt, r.Delivery.Hook, r.Delivery.TargetType, r.Delivery.Event, r.Delivery.SenderID, r.Delivery.Digest, r.Delivery.Object, r.Reason} {
		n += allocationRound(uint64(len(s)), false)
	}
	for _, t := range [...]time.Time{r.Delivery.Received, r.NextTry} {
		n += decodedTimeLocationBytes(t)
	}
	return n + allocationRound(uint64(unsafe.Sizeof(Record{})), true)
}

// Go 1.27 time.Time.UnmarshalBinary reuses time.UTC, time.Local or the shared
// unnamed whole-hour FixedZone cache ([-12h, +14h]); every other offset
// allocates an owned time.Location with one-element zone and zoneTrans slices.
func decodedTimeLocationBytes(t time.Time) uint64 {
	loc := t.Location()
	if loc == time.UTC || loc == time.Local {
		return 0
	}
	name, offset := t.Zone()
	const (
		hoursBeforeUTC = 12
		hoursAfterUTC  = 14
	)
	hour := offset / 3600
	if name == "" && -hoursBeforeUTC <= hour && hour <= hoursAfterUTC && hour*3600 == offset && loc == time.FixedZone("", offset) {
		return 0
	}
	return allocationRound(uint64(unsafe.Sizeof(time.Location{})), true) +
		allocationRound(uint64(unsafe.Sizeof(timeZoneLayout{})), true) +
		allocationRound(uint64(unsafe.Sizeof(timeZoneTransLayout{})), false)
}

// MinimumEncodedRecordBytes returns the exact encoded gob size floors for the
// smallest records that held.decodeRecord / checkRecord accepts under Go 1.27.3
// encoding/gob:
//
//   - Empty-sender Slack inline (166 bytes): 69-byte minimal wire descriptors
//     (3-byte GobEncoderT descriptor for time.Time + 66-byte recursive shared
//     struct descriptor defining Delivery, Route, Attempt, Received, Digest
//     with no CommonType and no redundant trailing terminators) plus 97-byte
//     value message (1-byte length, 2-byte type ID, Delivery delta, Route
//     "slack" [7 B], 1-byte Attempt [3 B], 15-byte binary Time [17 B], 64-byte
//     lowercase-hex Digest [66 B]; empty Body and Size 0 omitted).
//   - Empty-sender Slack object-backed (299 bytes): 89-byte descriptors (+9 B
//     Size field, +11 B Object field) plus 210-byte value message (+5 B signed
//     Size > delivery.InlineLimit [524289], +107 B 105-byte ObjectName
//     "slack.<32-char>.<64-hex>.<1-char>", and +1 B because the value message
//     payload crosses 127 bytes into a 2-byte length prefix).
//
// Other accepted classes are strictly larger: supplied-ID Slack inline/object
// are 182/315 bytes; GitHub inline/object are 183/317 bytes.
func MinimumEncodedRecordBytes() (inline, object uint64) {
	const (
		// 3-byte GobEncoderT (time.Time) + 66-byte recursive shared StructT.
		inlineDescriptorBytes = 69
		// 1-byte len + 2-byte type ID + 1-byte Delivery delta +
		// Route (7) + Attempt (3) + Received (17) + Digest (66).
		inlineValueBytes = 97
		// +9-byte Size field + 11-byte Object field.
		objectDescriptorBytes = inlineDescriptorBytes + 20
		// +5-byte Size (> InlineLimit) + 107-byte ObjectName (105 chars) +
		// 1-byte length-prefix growth (> 127 bytes).
		objectValueBytes = inlineValueBytes + 5 + 107 + 1
	)
	return inlineDescriptorBytes + inlineValueBytes, objectDescriptorBytes + objectValueBytes
}

// MinimumStoredRecordBytes returns the exact nats-server v2.15.1 FileStorage
// per-message byte charges (server/filestore.go:10188-10198,
// fileStoreMsgSizeRaw) for the smallest accepted inline and object-backed held
// records:
//
//	fileStoreMsgSizeRaw(slen, hlen, mlen) =
//	    22 + slen + mlen + 8             when hlen == 0 (headerless Put)
//	    22 + slen + 4 + hlen + mlen + 8  when hlen > 0  (Create / CAS headers)
//
// On bucket envoy_intake_held, the shortest accepted KV subject is a Slack key
// "$KV.envoy_intake_held.slack.<32-char>" (60 bytes; GitHub is 61 bytes).
//
// Because held.decodeRecord validates decoded record metadata and not publish
// headers, a reader must admit records written via headerless KV Put (hlen=0):
//
//   - Reader-wide headerless Put inline:        166 + 60 + 30 = 256 bytes
//   - Reader-wide headerless Put object-backed: 299 + 60 + 30 = 389 bytes
//
// By contrast, the processor's Hold writer uses KV Create, which sends
// "NATS/1.0\r\nNats-Expected-Last-Subject-Sequence: <rev>\r\n\r\n"
// (hlen = 51 + digits(rev) >= 52 bytes, adding 4 + 52 = 56 bytes over Put, or
// 146 bytes total above the encoded value: 166 + 146 = 312 bytes inline).
// Reader-wide population bounds use the smaller headerless-Put floor (256 B).
func MinimumStoredRecordBytes() (inline, object uint64) {
	encInline, encObject := MinimumEncodedRecordBytes()
	const (
		// "$KV." + "envoy_intake_held" + "." + "slack" + "." + 32-char token = 60.
		minSubjectBytes = uint64(len("$KV.") + len(bus.IntakeHeldBucket) + 1 + len(delivery.Slack) + 1 + 2*len(identity{}.token))
		// fileStoreMsgSizeRaw headerless overhead: 22 (len+seq+ts+slen) + 8 (hash) = 30.
		fileStoreHeaderlessOverhead = 30
	)
	return encInline + minSubjectBytes + fileStoreHeaderlessOverhead, encObject + minSubjectBytes + fileStoreHeaderlessOverhead
}

// MaximumHeldPopulation derives the largest number of accepted held records
// that can fit inside a FileStorage KV bucket of bucketBytes under nats-server
// v2.15.1 per-message byte accounting. For stores.HeldBytes (2500 MiB =
// 2,621,440,000 B), floor(2,621,440,000 / 256) = 10,240,000.
// It is neither a memory-fit claim nor a new store/record cap.
func MaximumHeldPopulation(bucketBytes uint64) uint64 {
	inline, object := MinimumStoredRecordBytes()
	return bucketBytes / min(inline, object)
}
