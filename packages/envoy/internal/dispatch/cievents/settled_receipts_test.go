package cievents

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
