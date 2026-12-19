package delivery

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAnOlderHeadClaimHeldPastFiveSecondsKeepsNoEffectTransactionOpen is the long-holder control
// of the delivery claim's wait (UpsertPullRequestHead's claim of its head effect, claimEffect): a
// writer of the build before this one claims a delivery's head effect and writes the head row,
// and keeps that transaction open for storetest.HeldWaitSpan once a duplicate of the same
// delivery waits behind it; then it commits or rolls back. Every transaction of the duplicate, the
// effect transaction and any probe alike, stays under storetest.HeldWaitTransactionBound. Where
// the older claim rolls back, the duplicate's waiting claim request and its protected head write
// carry different virtualtransactions in pg_locks, and the duplicate writes the head once; where
// it commits, the duplicate writes nothing. A build whose effect transaction waits for the claim
// inside itself keeps that transaction open for the whole hold, longer than 5 s, and waits and
// writes in one virtualtransaction, and fails both.
func TestAnOlderHeadClaimHeldPastFiveSecondsKeepsNoEffectTransactionOpen(t *testing.T) {
	// Not parallel: it checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold.
	for _, commits := range []bool{true, false} {
		t.Run(fmt.Sprintf("older-commits-%t", commits), func(t *testing.T) {
			database := storetest.Open(t)
			pool, ctx := database.Pool, t.Context()
			const name = "dispatch-long-held-head-claim"
			const delivery = "long-held-head-delivery"
			stop := sampleNamed(t, pool, name)
			old, _ := beginOn(t, pool)
			if _, err := old.Exec(ctx, beforeClaimEffect, delivery, effectPullRequestHead); err != nil {
				t.Fatal(err)
			}
			oldHead := attributedHeadRow(197, nil, sourceNone)
			oldHead.HeadSHA = "older-writer"
			if _, err := upsertHeadRow(ctx, old, oldHead); err != nil {
				t.Fatal(err)
			}
			// The pause holds the duplicate's protected head write, once it runs, until the samples
			// have seen it: a write the older claim's commit leaves undone never runs.
			trace := newHeadWriteTrace("insert into pull_request_heads")
			release := sync.OnceFunc(func() { close(trace.release) })
			defer release()
			writer := headWriterPool(t, pool, trace, name)
			head := attributedHeadRow(197, nil, sourceNone)
			head.HeadSHA = "this-writer"
			written := make(chan error, 1)
			go func() {
				written <- UpsertPullRequestHead(withDeliveryID(ctx, delivery), writer, nil, head)
			}()
			testwait.Until(t, "the duplicate to wait behind the older claim", func() (bool, bool) {
				var queued bool
				if err := pool.QueryRow(ctx, `
					select exists (select from pg_stat_activity
					where datname = current_database() and application_name = $1
					  and cardinality(pg_blocking_pids(pid)) > 0)`, name).Scan(&queued); err != nil {
					t.Fatal(err)
				}
				return queued, queued
			})
			held := time.Now()
			testwait.Quiet(t, "the duplicate's answer before the older claim ended", written, storetest.HeldWaitSpan,
				"the older claim is held this long, past a transaction's bound, while the duplicate waits; an answer is the one sign it stopped waiting, and nothing reports a wait that goes on")
			end, wantSHA := old.Rollback, "this-writer"
			if commits {
				end, wantSHA = old.Commit, "older-writer"
			}
			if err := end(ctx); err != nil {
				t.Fatal(err)
			}
			heldFor := time.Since(held)
			var seen namedSamples
			if !commits {
				testwait.Receive(t, "the duplicate's protected head write", trace.paused)
				seen = stop()
				release()
			}
			if err := testwait.Receive(t, "the duplicate head delivery", written); err != nil {
				t.Fatalf("the duplicate after the older claim ended: %v", err)
			}
			if commits {
				seen = stop()
			}
			t.Logf("the older claim was held %s after the duplicate queued; the duplicate's longest transaction was open %s; claim requests in virtualtransactions %v; head writes in %v",
				heldFor, seen.longest, seen.waiting, seen.writing)
			if !seen.waited {
				t.Fatal("the duplicate never waited behind the older claim, so this test proves nothing")
			}
			if seen.longest >= storetest.HeldWaitTransactionBound {
				t.Errorf("a transaction of the duplicate was open %s while the older claim was held %s, want under %s", seen.longest, heldFor, storetest.HeldWaitTransactionBound)
			}
			if commits {
				if len(seen.writing) != 0 {
					t.Errorf("the duplicate wrote head rows in %v after the older claim committed", seen.writing)
				}
			} else {
				if len(seen.waiting) == 0 || len(seen.writing) == 0 {
					t.Errorf("missing pg_locks evidence: claim requests %v, head writes %v", seen.waiting, seen.writing)
				}
				for _, id := range seen.writing {
					if slices.Contains(seen.waiting, id) {
						t.Errorf("the waiting claim request and the protected head write share virtualtransaction %s", id)
					}
				}
			}
			var claims int
			if err := pool.QueryRow(ctx, `select count(*) from applied_deliveries where delivery_id = $1 and effect = $2`,
				delivery, effectPullRequestHead).Scan(&claims); err != nil || claims != 1 {
				t.Errorf("committed head claims = %d, error %v; want one", claims, err)
			}
			if got := readHead(t, ctx, pool, "acme/widgets", 197); got.HeadSHA != wantSHA {
				t.Errorf("stored head SHA %q, want %q", got.HeadSHA, wantSHA)
			}
		})
	}
}
