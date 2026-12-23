package cievents

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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

// A batch whose claim on a row lapsed, and which a second batch claimed and published while the
// first was still publishing, changes nothing when the first settles, whether its publish went
// through or failed: the row keeps the second batch's claim and attempts, and the first counts it
// as moved. The second batch's settle then deletes the row. Where both publishes went through, the
// two copies stand for one delivery, so applied in turn the first applies and the second is refused
// as a duplicate. Control: the settle that writes the row by its key alone (the first settle deletes
// the row, or retries it out of the second's claim; fails). Control of the duplicate: copies
// published under a delivery id of their own each (the second copy applies again; fails).
func TestASettleWhoseClaimLapsedLeavesTheNextBatchsRow(t *testing.T) {
	t.Parallel()
	for _, first := range []struct {
		name    string
		publish error
	}{
		{"published", nil},
		{"publish failed", errors.New("the stream did not acknowledge the publish")},
	} {
		t.Run(first.name, func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			fakeRowsTable(t, pool)
			applyCommitted(t, pool, NewRegistry(), deliveryRaw(t, fakeKind, applyEpoch, 7, "delivery-7", `{"object":"run-1"}`))
			calls := &handlerCalls{}
			registry := NewRegistry(orderingHandler(calls))
			now := time.Now().Truncate(time.Microsecond)
			later := now.Add(republishClaim + time.Second)
			var published []contracts.Envelope
			var secondOutcome ReplayOutcome
			secondDone := make(chan error, 1)
			secondPublishing, secondSettles := make(chan struct{}), make(chan struct{})
			letSecondSettle := sync.OnceFunc(func() { close(secondSettles) })
			defer letSecondSettle()
			second := NewReplayer(registry, func(_ context.Context, item contracts.Envelope) error {
				published = append(published, item)
				close(secondPublishing)
				<-secondSettles
				return nil
			})
			firstOutcome, err := NewReplayer(registry, func(_ context.Context, item contracts.Envelope) error {
				published = append(published, item)
				go func() {
					var err error
					secondOutcome, err = second.Batch(context.Background(), pool, "dispatch-ci", later)
					secondDone <- err
				}()
				select {
				case <-secondPublishing:
				case err := <-secondDone:
					secondDone <- err
					return fmt.Errorf("the second batch ended before it published: %w", err)
				}
				return first.publish
			}).Batch(t.Context(), pool, "dispatch-ci", now)
			if err != nil {
				t.Fatalf("the first batch: %v", err)
			}
			row, ok := readParked(t, pool, applyEpoch, 7)
			if !ok || row.reason != ParkedNoHandler || row.attempts != 0 || !row.notBefore.Equal(later.Add(republishClaim)) {
				t.Fatalf("after the first batch settled the row is %+v (parked %t); want it as the second batch's claim left it: "+
					"no_handler, no attempt, not_before %s", row, ok, later.Add(republishClaim))
			}
			if firstOutcome.Moved != 1 || firstOutcome.Republished != 0 || firstOutcome.Retried != 0 || firstOutcome.Poisoned != 0 {
				t.Errorf("the first batch = %+v; want the row counted as moved and nothing else settled", firstOutcome)
			}
			letSecondSettle()
			if err := testwait.Receive(t, "the second batch", secondDone); err != nil || secondOutcome.Republished != 1 {
				t.Fatalf("the second batch = %+v, %v; want the row published again", secondOutcome, err)
			}
			if _, ok := readParked(t, pool, applyEpoch, 7); ok {
				t.Errorf("the row is still parked after the second batch settled its publish")
			}
			if first.publish != nil {
				return
			}
			if len(published) != 2 {
				t.Fatalf("the batches published %d copies, want one each", len(published))
			}
			before := len(calls.all())
			firstCopy := applyCommitted(t, pool, registry, envelopeRaw(t, published[0], applyEpoch, 9000))
			secondCopy := applyCommitted(t, pool, registry, envelopeRaw(t, published[1], applyEpoch, 9001))
			if applied := len(calls.all()) - before; applied != 1 || firstCopy[0].Refused != "" || secondCopy[0].Refused != RefusedDuplicate {
				t.Errorf("the two copies reached the handler %d times, as %+v and %+v; want the first applied and the second refused as a duplicate",
					applied, firstCopy[0], secondCopy[0])
			}
		})
	}
}
