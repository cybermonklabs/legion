package held

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/delivery"
)

// These seams are linked into this package's test binary only. They must not
// perform extra index cleanup that could hide a production failed-scan defect.
// The layout derivation itself is shared with the later tagged resident proof.
func ProofRefresh(ctx context.Context, store *Store) error {
	scanning, cancel := context.WithCancel(ctx)
	defer cancel()
	var errs [2]error
	var routes sync.WaitGroup
	for route := uint8(1); route <= 2; route++ {
		routes.Go(func() {
			errs[route-1] = store.refreshRoute(scanning, route)
			if errs[route-1] != nil {
				cancel()
			}
		})
	}
	routes.Wait()
	return errors.Join(errs[:]...)
}
func ProofIndexEntries(store *Store) int {
	store.mu.Lock()
	defer store.mu.Unlock()
	return store.index.live
}
func ProofAfterDecode(store *Store, fn func(uint64, uint64)) { store.afterDecode = fn }
func ProofRefreshReads(store *Store, limit int)              { store.refreshReads = limit }
func ProofCheckRecord(r Record, key string) error            { return checkRecord(r.Delivery, key) }
func ProofMarkRefreshed(timer *Timer, now time.Time) {
	timer.lastScan = [2]time.Time{now, now}
	timer.wasLeased = true
}
func ProofLayout(store *Store, timer *Timer) IndexMemoryLayout {
	store.mu.Lock()
	var slots [indexShards]int
	var heaps [2]int
	for i := range slots {
		slots[i] = cap(store.index.shards[i].slots)
	}
	for i := range heaps {
		heaps[i] = cap(store.index.heaps[i])
	}
	store.mu.Unlock()
	return DeriveIndexMemory(slots[:], heaps, timer != nil)
}

// ProofReadHooks wraps actual leader reads. Revision is evaluated by read only
// after gob validation and afterDecode, with both the decoded record and encoded
// entry still live, immediately before returning the record for index merge.
// Hooks must honor ctx; restoring is safe only after every scan has joined.
func ProofReadHooks(store *Store, hook func(context.Context, delivery.Route, string, uint64)) func() {
	original := store.kv
	wrapper := &proofReadHooks{KeyValue: original.Legacy(), kv: original, hook: hook}
	store.kv = bus.NewKeyValue(wrapper, original.WatchHandle(), original.Streams())
	return func() { store.kv = original }
}

type proofReadHooks struct {
	nats.KeyValue
	kv   bus.KeyValue
	hook func(context.Context, delivery.Route, string, uint64)
}

func (p *proofReadHooks) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	prefix, _, _ := strings.Cut(key, ".")
	route := delivery.Route(prefix)
	p.hook(ctx, route, "request", 0)
	entry, err := p.kv.NewestFromLeader(ctx, key)
	if err != nil {
		p.hook(ctx, route, "done", 0)
		return nil, err
	}
	encoded := uint64(len(entry.Value()))
	p.hook(ctx, route, "response", encoded)
	return &proofReadEntry{KeyValueEntry: entry, ctx: ctx, route: route, encoded: encoded, hook: p.hook}, nil
}

type proofReadEntry struct {
	nats.KeyValueEntry
	ctx     context.Context
	route   delivery.Route
	encoded uint64
	hook    func(context.Context, delivery.Route, string, uint64)
}

func (e *proofReadEntry) Revision() uint64 {
	e.hook(e.ctx, e.route, "decoded", e.encoded)
	e.hook(e.ctx, e.route, "done", e.encoded)
	return e.KeyValueEntry.Revision()
}

// ProofWarmClient warms client metadata and a fixed runtime goroutine high-water
// mark without a Store, Timer or refresh executor. Yielding rather than blocking
// on channels avoids moving variable per-P sudog cache state into the baseline;
// live select waiters and those bounded caches have explicit layout terms.
func ProofWarmClient(ctx context.Context, kv bus.KeyValue) error {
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

// ProofMaterialize reads and validates one record without creating held state.
// Its pause independently measures overlapping reply/decoded-record transients.
func ProofMaterialize(ctx context.Context, kv bus.KeyValue, key string, pause func(uint64, uint64)) error {
	entry, err := kv.GetFromLeader(ctx, key)
	if err != nil {
		return err
	}
	r, err := decodeRecord(key, entry.Value())
	if err != nil {
		return err
	}
	pause(uint64(len(entry.Value())), materializedBytes(r))
	runtime.KeepAlive(entry)
	runtime.KeepAlive(r)
	return nil
}

// The no-held baseline warms real leader/client/decoder state without even
// constructing a Store. It retains one page/record, exactly as refresh does.
// A paused baseline measures page/read transients independently so generous
// decode bounds cannot conceal a second population-sized index.
func ProofWarm(ctx context.Context, kv bus.KeyValue, pauses ...func(uint64, uint64)) error {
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
			if len(pauses) != 0 {
				pauses[0](uint64(len(entry.Value())), materializedBytes(r))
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
