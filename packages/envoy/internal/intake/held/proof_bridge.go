//go:build intake_memory_proof

package held

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/delivery"
)

// ProofBridge is linked only into the opt-in resident-memory proof. Methods
// avoid colliding with held's ordinary export_test.go seams in tagged tests.
// All costs still come from DeriveIndexMemory, never a second layout formula.
type ProofBridge struct{}

func (ProofBridge) AfterDecode(s *Store, fn func(uint64, uint64)) { s.afterDecode = fn }
func (ProofBridge) RefreshReads(s *Store, limit int)              { s.refreshReads = limit }

func (ProofBridge) Refresh(ctx context.Context, s *Store) error {
	scanning, cancel := context.WithCancel(ctx)
	defer cancel()
	var errs [2]error
	var routes sync.WaitGroup
	for route := uint8(1); route <= 2; route++ {
		routes.Go(func() {
			errs[route-1] = s.refreshRoute(scanning, route)
			if errs[route-1] != nil {
				cancel()
			}
		})
	}
	routes.Wait()
	return errors.Join(errs[:]...)
}

func (ProofBridge) Layout(s *Store, timer *Timer) IndexMemoryLayout {
	s.mu.Lock()
	defer s.mu.Unlock()
	var slots [indexShards]int
	var heaps [2]int
	for i := range slots {
		slots[i] = cap(s.index.shards[i].slots)
	}
	for i := range heaps {
		heaps[i] = cap(s.index.heaps[i])
	}
	return DeriveIndexMemory(slots[:], heaps, timer != nil)
}

func (ProofBridge) Entries(s *Store) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.index.live
}

// ReadHooks observes the actual leader request, the response before gob decode,
// and the post-decode/pre-merge boundary: the entry's first Revision after its
// Value was read, which decodeEntry makes only after validation, so a marker,
// a scan read past its chunk and a server-written put pass no "decoded" or
// "done" of their own. Each leader read gets a number of its own, counting from
// 1 in request order, and every point of that read passes it as read: two
// reads of one key open at once pass two numbers. A scan's read
// (NextFromLeader) passes its route's filter, such as "github.>", as key at
// "request" and at a "done" that ends it unanswered, and the key it answered at
// every other point; every other read passes its key throughout. No record or
// key is retained by the hook. Restore only after every scan and every other
// reader of the store using it has joined.
func (ProofBridge) ReadHooks(s *Store, hook func(ctx context.Context, read uint64, route delivery.Route, key, point string, encoded uint64)) func() {
	original := s.kv
	wrapper := &bridgeReadHooks{KeyValue: original.Legacy(), kv: original, hook: hook}
	s.kv = bus.NewKeyValue(wrapper, original.WatchHandle(), original.Streams())
	return func() { s.kv = original }
}

type bridgeReadHooks struct {
	nats.KeyValue
	kv bus.KeyValue
	// reads is the number of the latest leader read the hook saw.
	reads atomic.Uint64
	hook  func(context.Context, uint64, delivery.Route, string, string, uint64)
}

func (p *bridgeReadHooks) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	return p.observe(ctx, key, func() (nats.KeyValueEntry, error) { return p.kv.NewestFromLeader(ctx, key) })
}

func (p *bridgeReadHooks) NextFromLeader(ctx context.Context, filter string, seq uint64) (nats.KeyValueEntry, error) {
	return p.observe(ctx, filter, func() (nats.KeyValueEntry, error) { return p.kv.NextFromLeader(ctx, filter, seq) })
}

// observe numbers read, a read of the key or filter named, and brackets it
// with the hook's points.
func (p *bridgeReadHooks) observe(ctx context.Context, named string, read func() (nats.KeyValueEntry, error)) (nats.KeyValueEntry, error) {
	number := p.reads.Add(1)
	route := bridgeRoute(named)
	p.hook(ctx, number, route, named, "request", 0)
	entry, err := read()
	if err != nil {
		p.hook(ctx, number, route, named, "done", 0)
		return nil, err
	}
	encoded := uint64(len(entry.Value()))
	p.hook(ctx, number, route, entry.Key(), "response", encoded)
	return &bridgeReadEntry{KeyValueEntry: entry, ctx: ctx, read: number, encoded: encoded, hook: p.hook}, nil
}

// bridgeReadEntry keeps the read's number and not its route, which Revision finds
// again from the key, so an open read's entry stays in the allocator's 64-byte
// size class. It passes "decoded" and "done" once, at the first Revision after
// Value: a scan reads a message's Revision before it decodes the message, to
// tell whether the message is in its chunk.
type bridgeReadEntry struct {
	nats.KeyValueEntry
	ctx              context.Context
	read, encoded    uint64
	hook             func(context.Context, uint64, delivery.Route, string, string, uint64)
	valued, reported bool
}

func (e *bridgeReadEntry) Value() []byte {
	e.valued = true
	return e.KeyValueEntry.Value()
}

func (e *bridgeReadEntry) Revision() uint64 {
	if e.valued && !e.reported {
		e.reported = true
		key := e.Key()
		route := bridgeRoute(key)
		e.hook(e.ctx, e.read, route, key, "decoded", e.encoded)
		e.hook(e.ctx, e.read, route, key, "done", e.encoded)
	}
	return e.KeyValueEntry.Revision()
}

// bridgeRoute is the route a held key or a route's filter names: its text
// before its first dot.
func bridgeRoute(key string) delivery.Route {
	prefix, _, _ := strings.Cut(key, ".")
	return delivery.Route(prefix)
}

// WarmClient fixes runtime goroutine-cache initialization without constructing
// held components or pre-growing a refresh pool. The yielding workers allocate
// no channel waiters; sudog caches are charged by the pinned-runtime layout.
func (ProofBridge) WarmClient(ctx context.Context, kv bus.KeyValue) error {
	if _, err := kv.ReadStreamState(ctx); err != nil {
		return err
	}
	const goroutines = 32 * RefreshReadsPerRoute
	var arrived atomic.Int64
	var released atomic.Bool
	var workers sync.WaitGroup
	for range goroutines {
		workers.Go(func() {
			arrived.Add(1)
			for !released.Load() {
				runtime.Gosched()
			}
		})
	}
	for arrived.Load() != goroutines {
		runtime.Gosched()
	}
	released.Store(true)
	workers.Wait()
	return ctx.Err()
}

// Warm reads the same stored population without creating a Store, index,
// timer, queue or population snapshot, one message at a time as a refresh
// scan's worker reads it. Only the current leader reply survives.
func (ProofBridge) Warm(ctx context.Context, kv bus.KeyValue) error {
	state, err := kv.ReadStreamState(ctx)
	if err != nil {
		return err
	}
	for _, route := range delivery.Routes() {
		for seq := state.FirstSeq; seq <= state.LastSeq; {
			entry, err := kv.NextFromLeader(ctx, string(route)+".>", seq)
			if errors.Is(err, nats.ErrKeyNotFound) {
				break
			}
			if err != nil {
				return err
			}
			seq = entry.Revision() + 1
			if _, valid := identify(entry.Key()); !valid || entry.Operation() != nats.KeyValuePut || bus.IsServerWritten(entry) {
				continue
			}
			r, err := decodeRecord(entry.Key(), entry.Value())
			if err != nil {
				return fmt.Errorf("baseline record %s: %w", entry.Key(), err)
			}
			runtime.KeepAlive(entry)
			runtime.KeepAlive(r)
		}
	}
	return nil
}

var proofAllocationSink any

// AllocationMeasurements instantiates the actual backing-array and fixed
// object types at the observed capacities. TotalAlloc differences include the
// runtime's allocator rounding, independently of the derivation's rounding.
// Run with the timer stopped, after the aggregate retained measurement; these
// disposable allocation probes must not become part of its held baseline.
func (ProofBridge) AllocationMeasurements(s *Store) map[string]uint64 {
	var slots [indexShards]int
	var heaps [2]int
	s.mu.Lock()
	for i := range slots {
		slots[i] = cap(s.index.shards[i].slots)
	}
	for i := range heaps {
		heaps[i] = cap(s.index.heaps[i])
	}
	s.mu.Unlock()
	out := make(map[string]uint64)
	measure := func(name string, allocate func()) {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		allocate()
		runtime.ReadMemStats(&after)
		out[name] = after.TotalAlloc - before.TotalAlloc
		proofAllocationSink = nil
	}
	measure("Store: index directory, epochs, write locks, fixed claims and slice headers", func() { proofAllocationSink = new(Store) })
	measure("two route wake channels", func() {
		proofAllocationSink = make(chan struct{}, 1)
		proofAllocationSink = make(chan struct{}, 1)
	})
	// The probe's directory is outside the measured interval, like the actual
	// directory already charged as part of Store. Array values escape to it.
	var arrays [indexShards][]indexEntry
	measure("pointer-free hash slots: key, due, revision, reason, scan and heap position", func() {
		for i, capacity := range slots {
			arrays[i] = make([]indexEntry, capacity)
		}
	})
	var queues [2][]handle
	measure("two due heaps of slot handles", func() {
		for i, capacity := range heaps {
			queues[i] = make([]handle, capacity)
		}
	})
	measure("Timer", func() { proofAllocationSink = new(Timer) })
	runtime.KeepAlive(arrays)
	runtime.KeepAlive(queues)
	return out
}
