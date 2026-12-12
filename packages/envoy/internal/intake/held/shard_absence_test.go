//go:build unix

package held

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// shardAbsenceBarrier holds the first leader reply for the live key until the
// test releases it, and the deleted key's read until the live key's read has
// begun, so the deleted key's absence is accepted while the live read is in
// flight. Every later read of either key passes through.
type shardAbsenceBarrier struct {
	nats.KeyValue
	kv            bus.KeyValue
	live, deleted string
	liveBegan     chan struct{}
	releaseLive   chan struct{}
	liveReads     atomic.Int32
}

func (b *shardAbsenceBarrier) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	switch key {
	case b.live:
		if b.liveReads.Add(1) == 1 {
			close(b.liveBegan)
			entry, err := b.kv.NewestFromLeader(ctx, key)
			select {
			case <-b.releaseLive:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return entry, err
		}
	case b.deleted:
		select {
		case <-b.liveBegan:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return b.kv.NewestFromLeader(ctx, key)
}

// An accepted absence advances its shard's epoch, which voids every read of
// that shard already in flight. A live key whose read it voided, and which
// nothing indexed, must be read again within the same scan, not left out of
// the index until the next one.
func TestAnAbsenceInAShardKeepsAConcurrentLiveKeyIndexed(t *testing.T) {
	rig := intaketest.NewRig(t)
	client := bustest.HeldClient(t, rig.URL, bus.WithStreamMessageReads(),
		bus.WithEnvironment(func(string) (string, bool) { return "", false }))
	kv, err := bus.OpenKeyValue(t.Context(), client.Connection(), client.JS(), bus.IntakeHeldBucket)
	if err != nil {
		t.Fatal(err)
	}
	clk := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	keyOf := func(d delivery.Delivery) string {
		return Key(intaketest.Identity(t, d.Route, d.SenderID, d.Digest))
	}
	live := intaketest.Delivery(delivery.GitHub, "shard-absence-live", nil)
	liveKey := keyOf(live)
	liveID, _ := identify(liveKey)
	var gone delivery.Delivery
	for n := 0; ; n++ {
		if n == 100000 {
			t.Fatal("no sender id shares the live key's shard")
		}
		gone = intaketest.Delivery(delivery.GitHub, fmt.Sprintf("shard-absence-deleted-%d", n), nil)
		if id, _ := identify(keyOf(gone)); id.shard() == liveID.shard() {
			break
		}
	}
	goneKey := keyOf(gone)
	goneID, _ := identify(goneKey)

	// A peer writes both records and then deletes one, leaving its marker in
	// the subject listing; the store under test makes no local write.
	peer, err := Open(kv, clk)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []delivery.Delivery{live, gone} {
		if written, err := peer.Hold(t.Context(), d, ReasonRefused); err != nil || !written {
			t.Fatalf("peer hold of %s: written=%v, %v", d.SenderID, written, err)
		}
	}
	stored, err := peer.read(t.Context(), goneKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := kv.DeleteExact(goneKey, stored.revision); err != nil {
		t.Fatal(err)
	}

	barrier := &shardAbsenceBarrier{KeyValue: kv.Legacy(), kv: kv, live: liveKey, deleted: goneKey,
		liveBegan: make(chan struct{}), releaseLive: make(chan struct{})}
	store, err := Open(bus.NewKeyValue(barrier, kv.WatchHandle(), kv.Streams()), clk)
	if err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	before := store.epoch[liveID.shard()]
	store.mu.Unlock()
	scanned := make(chan error, 1)
	go func() { scanned <- store.refreshRoute(t.Context(), routeNumber(delivery.GitHub)) }()
	testwait.Until(t, "the deleted key's absence accepted while the live read is held", func() (uint64, bool) {
		store.mu.Lock()
		defer store.mu.Unlock()
		return store.epoch[liveID.shard()], store.epoch[liveID.shard()] != before
	})
	close(barrier.releaseLive)
	if err := testwait.Receive(t, "the scan", scanned); err != nil {
		t.Fatal(err)
	}

	store.mu.Lock()
	_, liveIndexed := store.index.find(liveID)
	_, goneIndexed := store.index.find(goneID)
	store.mu.Unlock()
	if !liveIndexed {
		t.Fatalf("the live record %s is missing from the index after a scan in which another key of its shard read as absent (%d leader reads of it)", liveKey, barrier.liveReads.Load())
	}
	if goneIndexed {
		t.Fatalf("the deleted record %s is indexed", goneKey)
	}
	if got := barrier.liveReads.Load(); got != 2 {
		t.Fatalf("the live record was read %d times, want 2: the voided read and the reread", got)
	}
}
