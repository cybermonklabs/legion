package cievents

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A replay that publishes a parked row's replay message holds no transaction while it publishes: the
// publish waits until another connection has taken the row FOR UPDATE NOWAIT and the durable's key at
// transaction level, both of which a replay transaction still open would hold, and once the publish
// answers the row is deleted. Mutant: the publish inside the replay's transaction (the NOWAIT is
// refused with 55P03; fails).
func TestAReplaysPublishHoldsNoTransactionOpen(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	fakeRowsTable(t, pool)
	applyCommitted(t, pool, NewRegistry(), deliveryRaw(t, fakeKind, applyEpoch, 7, "delivery-7", `{"object":"run-1"}`))
	key := DurableKey("dispatch-ci")
	var seenFree error
	replayer := NewReplayer(NewRegistry(orderingHandler(&handlerCalls{})), func(ctx context.Context, _ contracts.Envelope) error {
		tx, err := pool.Begin(ctx)
		if err != nil {
			seenFree = err
			return nil
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if _, err := tx.Exec(ctx, `set local lock_timeout = '1ms'`); err != nil {
			seenFree = err
			return nil
		}
		if _, err := tx.Exec(ctx, `select 1 from ci_event_parked where stream_epoch = $1 and stream_seq = 7 for update nowait`, applyEpoch); err != nil {
			seenFree = err
			return nil
		}
		_, seenFree = tx.Exec(ctx, key.Xact, key.Args...)
		return nil
	})
	outcome, err := replayer.Batch(t.Context(), pool, "dispatch-ci", time.Now())
	if err != nil || outcome.Republished != 1 {
		t.Fatalf("the replay = %+v, %v; want the row published again", outcome, err)
	}
	if seenFree != nil {
		t.Fatalf("while the replay published, the parked row or the durable's key was still held: %v", seenFree)
	}
	if _, ok := readParked(t, pool, applyEpoch, 7); ok {
		t.Errorf("the row is still parked after its replay message was published")
	}
}

// A replay whose publish went through and whose delete of the row then failed, as a crash between
// the two leaves it, publishes the row again at a later batch once its claim lapses; the two copies
// carry one replay id, so the second applied is refused as a duplicate and the delivery applies once.
func TestAReplayPublishedTwiceAppliesOnce(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	fakeRowsTable(t, pool)
	applyCommitted(t, pool, NewRegistry(), deliveryRaw(t, fakeKind, applyEpoch, 7, "delivery-7", `{"object":"run-1"}`))
	calls := &handlerCalls{}
	registry := NewRegistry(orderingHandler(calls))
	var published []contracts.Envelope
	ctx, crash := context.WithCancel(t.Context())
	replayer := NewReplayer(registry, func(_ context.Context, item contracts.Envelope) error {
		published = append(published, item)
		crash()
		return nil
	})
	now := time.Now()
	if _, err := replayer.Batch(ctx, pool, "dispatch-ci", now); !errors.Is(err, context.Canceled) {
		t.Fatalf("the replay whose delete the crash stopped = %v, want the context's end", err)
	}
	if _, ok := readParked(t, pool, applyEpoch, 7); !ok {
		t.Fatal("the crash between the publish and the delete left no parked row")
	}
	replayer = NewReplayer(registry, func(_ context.Context, item contracts.Envelope) error {
		published = append(published, item)
		return nil
	})
	if outcome, err := replayer.Batch(t.Context(), pool, "dispatch-ci", now.Add(republishClaim+time.Second)); err != nil || outcome.Republished != 1 {
		t.Fatalf("the replay after the claim lapsed = %+v, %v; want the row published again", outcome, err)
	}
	if len(published) != 2 || published[0].SourceEventID != published[1].SourceEventID {
		t.Fatalf("published %d copies with ids %v, want two of one replay id", len(published), published)
	}
	first := applyCommitted(t, pool, registry, envelopeRaw(t, published[0], applyEpoch, 9000))
	second := applyCommitted(t, pool, registry, envelopeRaw(t, published[1], applyEpoch, 9001))
	if !first[0].Replay || first[0].Refused != "" || second[0].Refused != RefusedDuplicate {
		t.Fatalf("the two copies applied as %+v and %+v; want the first applied and the second refused as a duplicate", first[0], second[0])
	}
}
