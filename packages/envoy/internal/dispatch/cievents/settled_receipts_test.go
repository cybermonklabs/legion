package cievents

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (r awaitedRig) applied(guid string, ago time.Duration) {
	r.t.Helper()
	r.exec(`insert into applied_deliveries (delivery_id, effect, applied_at) values ($1, 'ci_check_run', now() - $2::interval)`, guid, ago)
}

func (r awaitedRig) receipts() []string {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), `select delivery_guid from ci_receipt_debts order by object_id`)
	if err != nil {
		r.t.Fatal(err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatal(err)
	}
	return left
}

func (r awaitedRig) discard(pages, most int64) int64 {
	r.t.Helper()
	discarded, err := discardSettledReceipts(r.t.Context(), r.pool, time.Now().Add(-settledFor), pages, most)
	if err != nil {
		r.t.Fatal(err)
	}
	return discarded
}

const settledFor = 4 * 24 * time.Hour

func TestASettledReceiptIsDiscardedAtOnceUnlessALaterOneNeedsIt(t *testing.T) {
	t.Parallel()
	rig := awaitedRig{t, storetest.Open(t).Pool}
	for i, guid := range []string{"applied", "waits", "applied-and-held", "applied-and-claimed", "applied-and-answered", "applied-too-long-ago"} {
		rig.store(guid, int64(i+1), awaitedStream, int64(i+1), "ENVOY_CI_COPIES", 2*time.Minute)
		switch guid {
		case "waits":
		case "applied-too-long-ago":
			rig.applied(guid, settledFor+time.Hour)
		default:
			rig.applied(guid, time.Minute)
		}
	}
	rig.exec(`insert into ci_event_held (delivery_id, effect) values ('applied-and-held', 'ci_check_run')`)
	rig.exec(`update ci_receipt_debts set claimed_through = raw_seq where delivery_guid in ('applied-and-claimed', 'applied-and-answered')`)
	rig.exec(`update ci_receipt_debts set answered_through = raw_seq where delivery_guid = 'applied-and-answered'`)
	if got := rig.discard(1, 100); got != 1 {
		t.Errorf("discarded %d receipts, want 1", got)
	}
	if got, want := rig.receipts(), []string{"waits", "applied-and-held", "applied-and-claimed", "applied-and-answered", "applied-too-long-ago"}; !slices.Equal(got, want) {
		t.Errorf("kept %v, want %v", got, want)
	}
}

func TestADiscardedReceiptThatComesAgainIsNotStored(t *testing.T) {
	t.Parallel()
	rig := awaitedRig{t, storetest.Open(t).Pool}
	raw := splitReceipt(t, 91, "comes-again", awaitedStream, 33, 1, 900)
	if r := applyCommitted(t, rig.pool, NewRegistry(), raw)[0]; r.Refused != "" || len(r.Applied) != 1 {
		t.Fatalf("store the receipt: %+v", r)
	}
	rig.applied("comes-again", time.Minute)
	if got := rig.discard(1, 100); got != 1 {
		t.Fatalf("discarded %d receipts, want 1", got)
	}
	again := splitReceipt(t, 91, "comes-again", awaitedStream, 33, 2, 900)
	if r := applyCommitted(t, rig.pool, NewRegistry(), again)[0]; r.Refused != "" {
		t.Fatalf("apply the receipt again: %+v", r)
	}
	if got := rig.receipts(); len(got) != 0 {
		t.Errorf("the receipt was stored again: %v", got)
	}
}

func TestALostStatusVersionEndsTheSameWithoutTheSettledReceipts(t *testing.T) {
	t.Parallel()
	for _, discards := range []bool{false, true} {
		t.Run(fmt.Sprintf("discards %t", discards), func(t *testing.T) {
			t.Parallel()
			rig := newVersionRig(t)
			ctx := t.Context()
			rig.graphQLAt = func(context string) string {
				t.Errorf("unexpected GraphQL read of %s", context)
				return "{}"
			}
			rig.restList = func(string) string {
				body, err := json.Marshal([]map[string]any{restStatus(102, "ci/x", "failure", stamp(20)), restStatus(101, "ci/x", "success", stamp(10))})
				if err != nil {
					t.Fatal(err)
				}
				return string(body)
			}
			awaited := awaitedRig{t, rig.pool}
			var discarded int64
			discard := func() {
				if discards {
					discarded += awaited.discard(settledReceiptPages, settledReceiptsMost)
				}
			}
			receipt := func(delivery, context string, rawSeq uint64, created time.Time, id int64) {
				rig.receipt(delivery, context, rawSeq, created, id, id != 0)
				discard()
			}
			applied := func(delivery string) {
				awaited.exec(`insert into applied_deliveries (delivery_id, effect) values ($1, 'ci_status')`, delivery)
				discard()
			}
			pass := func(wantReads int32) {
				t.Helper()
				page, err := rig.step.receiptPage(ctx, rig.copyEpoch, 1, 6, lossPosition{}, 100)
				if err != nil {
					t.Fatal(err)
				}
				if _, _, err := rig.step.processLossReceipts(githubreads.WithBudget(ctx, rig.step.readsPerPass()), page,
					rig.step.readsPerPass(), make(map[lanerepair.Object]bool), 0); err != nil {
					t.Fatal(err)
				}
				rig.finish()
				discard()
				if reads := rig.rest.Load(); reads != wantReads {
					t.Fatalf("the repair read the status list %d times, want %d", reads, wantReads)
				}
			}

			receipt("older", "ci/x", 3, stamp(10), 101)
			applied("older")
			receipt("learned", "ci/y", 6, time.Time{}, 0)
			applied("learned")
			receipt("newer", "ci/x", 5, stamp(20), 102)

			receipt("older", "ci/x", 2, stamp(10), 101)
			receipt("learned", "ci/y", 4, stamp(15), 201)
			rig.copyEpoch++
			receipt("older", "ci/x", 3, stamp(10), 101)
			rig.copyEpoch--

			pass(1)
			if r := rig.row("newer"); r.answered < r.raw {
				t.Fatalf("the lost status 102 stays unanswered: %+v", r)
			}
			applied("newer")
			receipt("newer-again", "ci/x", 6, stamp(20), 102)
			pass(1)

			var uncovered int
			if err := rig.pool.QueryRow(ctx, `select count(*) from ci_receipt_uncovered`).Scan(&uncovered); err != nil || uncovered != 0 {
				t.Errorf("%d receipts are uncovered at the end, %v; want none", uncovered, err)
			}
			left := awaited.receipts()
			slices.Sort(left)
			want, wantDiscarded := []string{"learned", "newer", "newer-again", "older"}, int64(0)
			if discards {
				want, wantDiscarded = []string{"newer", "newer-again"}, 2
			}
			if !slices.Equal(left, want) || discarded != wantDiscarded {
				t.Errorf("%v are left after %d discards, want %v after %d", left, discarded, want, wantDiscarded)
			}
		})
	}
}

func TestADiscardStopsAtItsLimitAndTheNextOneGoesOn(t *testing.T) {
	t.Parallel()
	rig := awaitedRig{t, storetest.Open(t).Pool}
	const receipts, most = 1000, 300
	rig.exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq, raw_stream, received_at)
		select 'octo-org/octo-repo', 1, $1, 'check_run', n, '', 0, 'settled-' || n, $2, n, 'ENVOY_CI_COPIES', now() from generate_series(1, $3::int) n`, readerSHA, awaitedStream, receipts)
	rig.exec(`insert into applied_deliveries (delivery_id, effect) select 'settled-' || n, 'ci_check_run' from generate_series(1, $1::int) n`, receipts)
	left := int64(receipts)
	for left > 0 {
		discarded := rig.discard(1, most)
		if atEnd := discarded == left; discarded < min(most, left) || !atEnd && discarded >= 2*most {
			t.Fatalf("a pass over %d settled receipts discarded %d, want it to stop at %d and a page", left, discarded, most)
		}
		left -= discarded
		if got := int64(len(rig.receipts())); got != left {
			t.Fatalf("%d receipts are left, want %d", got, left)
		}
		if left == receipts-discarded && left == 0 {
			t.Fatal("the first pass discarded every receipt, so the limit was never met")
		}
	}
}

func TestAReceiptThatARepairClaimsDuringTheDiscardStays(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := awaitedRig{t, storetest.Open(t).Pool}
	rig.store("claimed-meanwhile", 1, awaitedStream, 1, "ENVOY_CI_COPIES", time.Minute)
	rig.applied("claimed-meanwhile", time.Minute)
	claim, err := rig.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = claim.Rollback(ctx) }()
	if _, err := claim.Exec(ctx, `update ci_receipt_debts set claimed_through = raw_seq`); err != nil {
		t.Fatal(err)
	}
	type answer struct {
		discarded int64
		err       error
	}
	answered := make(chan answer, 1)
	go func() {
		discarded, err := discardSettledReceipts(ctx, rig.pool, time.Now().Add(-settledFor), 1, 100)
		answered <- answer{discarded, err}
	}()
	storetest.WaitForLockWaiters(t, claim, 1)
	if err := claim.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the discard to answer", answered); got.err != nil || got.discarded != 0 {
		t.Errorf("the discard answered %d, %v; want the claimed receipt left", got.discarded, got.err)
	}
	if got := rig.receipts(); !slices.Equal(got, []string{"claimed-meanwhile"}) {
		t.Errorf("kept %v, want the claimed receipt", got)
	}
}
