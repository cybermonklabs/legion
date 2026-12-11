package held

import (
	"context"
	"errors"
	"fmt"
	"runtime"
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
	for route := uint8(1); route <= 2; route++ {
		errs[route-1] = store.refreshRoute(scanning, route)
		if errs[route-1] != nil {
			cancel()
		}
	}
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
