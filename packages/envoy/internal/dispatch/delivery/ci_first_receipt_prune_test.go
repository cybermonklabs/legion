package delivery

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
)

// The prune deletes a status receipt with no accepted copy (copy_seq 0) 72 hours after its latest
// first receipt, and that receipt may stand for a failing status copy that the broker accepted and lost
// before the intake applied it. Before the prune, the covered-gap rule keeps each loss range the receipt
// can stand for from covering (ci_first_receipt_may_hold); after it, the row is gone, so the prune
// records the rows its delete removed (ci_first_receipts_pruned), each with its own lower bound and
// latest first receipt, and the rule reads them as it reads a stored receipt: main covers none of these
// ranges, also one captured after the prune.
// Controls: before the prune, the first range does not cover and the later one does (the check sees
// both answers); a range whose earliest copy came 29 minutes after the receipt still covers after it; a
// range that neither of two pruned receipts can stand for alone still covers (a lower bound at or below
// the range's last copy from one and a recent enough time from the other are no pair); a first receipt
// whose delivery's copy applied is not recorded.
// Mutants: the prune records nothing (the first range and the one captured after the prune cover once
// the receipt is gone; fails); the record keeps each epoch's lowest bound and latest time in place of
// pairs (the range of the two receipts no longer covers; fails); the record keeps a receipt whose
// delivery's copy applied (four rows; fails).
func TestThePruneOfAFirstReceiptKeepsTheRangesItCanStandForUncovered(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	cieventstest.ActivateLongAgo(t, pool)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	const epoch, pairs, applied = 4242, 4243, 4244
	now := time.Now().UTC()
	earliest := now.Add(-contracts.GitHubCIReceiptTTL - 3*time.Hour)
	addRange := func(epoch, first, last int64, earliest time.Time) {
		t.Helper()
		observed := earliest.Add(10 * time.Minute)
		exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, unmeasured)
			values ($1, $2, $3, $4, $5, $5, false)`, epoch, first, last, earliest, observed)
		exec(`insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase,
			receipt_covered_at, receipt_covered_epoch, receipt_ledger_covered_at) values ($1, $2, $3, $3, $4, $5, 'ready', $6, $7, $6)`,
			epoch, first, last, earliest, observed, observed.Add(time.Minute), epoch+100)
	}
	addReceipt := func(delivery string, epoch, raw int64, received time.Time) {
		t.Helper()
		exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid,
				stream_epoch, raw_seq, received_at, raw_stream, copy_seq)
			values ($1, 1, $2, 'status', 0, 'ci/x', 0, $3, $4, $5, $6, 'ENVOY_CI_COPIES', 0)`,
			repairRepo, repairSHA(96), delivery, epoch, raw, received)
	}
	covered := func(epoch, first int64) bool {
		t.Helper()
		var got bool
		if err := pool.QueryRow(ctx, `select ci_loss_range_covered(l) from ci_loss_recovery l where stream_epoch = $1 and first_seq = $2`,
			epoch, first).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	addRange(epoch, 5, 7, earliest)
	addRange(epoch, 20, 22, earliest.Add(30*time.Minute))
	addReceipt("lost-failure", epoch, 6, earliest.Add(time.Minute))
	addRange(pairs, 5, 7, earliest.Add(30*time.Minute))
	addReceipt("early", pairs, 3, earliest)
	addReceipt("late", pairs, 100, earliest.Add(60*time.Minute))
	addReceipt("applied", applied, 6, earliest)
	exec(`insert into applied_deliveries (delivery_id, effect) values ('applied', 'ci_status')`)
	if covered(epoch, 5) || !covered(epoch, 20) || !covered(pairs, 5) {
		t.Fatalf("control: before the prune the first range covers %t, the later one %t and the range of the two receipts %t; want false, true, true",
			covered(epoch, 5), covered(epoch, 20), covered(pairs, 5))
	}
	if _, err := PruneAppliedDeliveries(ctx, pool, now.Add(-AppliedDeliveriesKept)); err != nil {
		t.Fatal(err)
	}
	if got := count(t, ctx, pool, `select count(*) from ci_receipt_debts`); got != 0 {
		t.Fatalf("the prune kept %d first receipts; want each gone at 72 hours", got)
	}
	if got := count(t, ctx, pool, `select count(*) from ci_first_receipts_pruned`); got != 3 {
		t.Errorf("the prune recorded %d first receipts; want 3, each with no applied copy", got)
	}
	if got := count(t, ctx, pool, `select count(*) from ci_first_receipts_pruned where stream_epoch = $1 and raw_seq = 6 and received_at = $2`,
		epoch, earliest.Add(time.Minute)); got != 1 {
		t.Errorf("the prune recorded the lost failure's receipt %d times at its epoch, lower bound and time; want once", got)
	}
	if covered(epoch, 5) {
		t.Errorf("after the prune deleted the first receipt, the range it can stand for covers; want it kept uncovered, as main covers none")
	}
	if !covered(epoch, 20) {
		t.Errorf("after the prune, the range whose earliest copy came 29 minutes after the first receipt no longer covers")
	}
	if !covered(pairs, 5) {
		t.Errorf("after the prune, a range that neither pruned receipt can stand for alone no longer covers")
	}
	addRange(epoch, 8, 10, earliest.Add(5*time.Minute))
	if covered(epoch, 8) {
		t.Errorf("a range captured after the prune that the pruned receipt can stand for covers; want it uncovered, as main covers none")
	}
}
