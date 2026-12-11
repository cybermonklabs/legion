//go:build intake_memory_proof

package held

import (
	"context"
	"errors"
	"fmt"
	"runtime"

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
	var errs [2]error
	for route := uint8(1); route <= 2; route++ {
		errs[route-1] = s.refreshRoute(ctx, route)
		if errs[route-1] != nil {
			break
		}
	}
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

// Warm reads the same stored population without creating a Store, index,
// timer, queue or population snapshot. Only the current leader reply survives.
func (ProofBridge) Warm(ctx context.Context, kv bus.KeyValue) error {
	state, err := kv.ReadStreamState(ctx)
	if err != nil {
		return err
	}
	for _, route := range delivery.Routes() {
		err := kv.VisitStoredKeys(ctx, string(route)+".>", state.LastSeq, func(key string) error {
			if _, valid := identify(key); !valid {
				return nil
			}
			entry, err := kv.GetFromLeader(ctx, key)
			if errors.Is(err, nats.ErrKeyNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			r, err := decodeRecord(key, entry.Value())
			if err != nil {
				return fmt.Errorf("baseline record %s: %w", key, err)
			}
			runtime.KeepAlive(entry)
			runtime.KeepAlive(r)
			return nil
		})
		if err != nil {
			return err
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
