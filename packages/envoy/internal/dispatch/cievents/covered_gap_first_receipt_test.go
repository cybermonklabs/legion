package cievents

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
)

// A failing status copy that the broker accepted and then lost before the intake applied it, whose
// listener ended before it stored the receipt of the accepted copy, leaves only its first receipt
// (copy_seq 0). That receipt holds no context, and the receipt ledger proves that the intake committed
// it, so the ledger alone would let the covered loss range clear the lane gap and serve the stored
// success. Main keeps the gap and marks the success status_before_lane_gap, and so does the covered-gap
// rule while such a receipt can stand for a copy of the range: a status receipt of the range's copy
// stream epoch, unanswered, of a delivery that no applied copy covers, whose lower bound is at or below
// the range's last copy, whose latest first receipt was stored no more than 11 minutes before the
// range's earliest copy. The receipt is stored directly, then through the receipt intake as the
// listener stores it: a first attempt whose copy publish failed 20 minutes before the range's earliest
// copy, then a redelivery whose copy the broker accepted and lost in the range. The row keeps the first
// attempt's lower bound and takes the redelivery's publish as its received_at. The receipt of an accepted
// copy published before the redelivery's first receipt and applied after it gives the row its exact
// copy and its own publish, the time of the row's first applied exact receipt.
// Controls (the gap clears): no receipt; a receipt of another copy stream epoch; one whose lower bound
// is past the range; one stored 12 minutes before the range's earliest copy; one answered; one whose
// delivery's copy applied (a redelivery's); a check run's first receipt; a status receipt whose copy
// the stream accepted, which holds its context itself (ci_copy_not_applied) in place of the gap.
// Mutants: the guard left out (the first receipt leaves the success served; fails); the lower bound
// not compared (the receipt past the range keeps the gap; fails); the time bound not compared (the
// early receipt keeps the gap; fails); the applied delivery not read (fails); the guard on every kind
// (the check run's first receipt keeps the gap; fails); a redelivery's first receipt leaves received_at
// at the first attempt's (the redelivery's lost copy leaves the success served; fails); no
// ci_receipt_debts_first_only (the rule reads no index; fails).
func TestALostStatusCopyWithOnlyItsFirstReceiptKeepsTheLaneGap(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	var seq sequence
	sha := readerSHA
	insertPullRequest(t, pool, 1, sha, "open")
	applyEach(t, pool, testStatus{sha, "ci/x", "success", 101, stamp(10), botA}.delivery(t, seq.take()))
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	earliest := at(100)
	exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, unmeasured) values ($1, 5, 7, $2, $3, $3, false)`,
		testEpoch, earliest, at(200))
	exec(`insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase,
		receipt_covered_at, receipt_covered_epoch, receipt_ledger_covered_at) values ($1, 5, 7, 7, $2, $3, 'ready', $4, $5, $4)`,
		testEpoch, earliest, at(200), at(260), testEpoch+1)
	marked := func() bool {
		t.Helper()
		gap, ok := readHead(t, pool, testRepo, sha).Touched("ci/x")
		return ok && gap.Reason == GapStatusBeforeLaneGap
	}
	if marked() {
		t.Fatalf("control: the covered gap marks ci/x with no first receipt")
	}
	type firstReceipt struct {
		name       string
		kind       string
		epoch, raw int64
		received   time.Time
		answered   int64
		applied    bool
		keeps      bool
	}
	for _, row := range []firstReceipt{
		{"the failing status's first receipt in the range", "status", testEpoch, 6, at(150), 0, false, true},
		{"a first receipt below the range, stored within 11 minutes of its earliest copy", "status", testEpoch, 3,
			earliest.Add(-10 * time.Minute), 0, false, true},
		{"a first receipt of another copy stream epoch", "status", testEpoch + 2, 6, at(150), 0, false, false},
		{"a first receipt past the range", "status", testEpoch, 8, at(150), 0, false, false},
		{"a first receipt stored 12 minutes before the range's earliest copy", "status", testEpoch, 3,
			earliest.Add(-12 * time.Minute), 0, false, false},
		{"an answered first receipt", "status", testEpoch, 6, at(150), 6, false, false},
		{"a first receipt whose delivery's copy applied", "status", testEpoch, 6, at(150), 0, true, false},
		{"a check run's first receipt", "check_run", testEpoch, 6, at(150), 0, false, false},
	} {
		objectID, context, effect := int64(0), "ci/x", statusEffect
		if row.kind == "check_run" {
			objectID, context, effect = 7, "", "ci_check_run"
		}
		exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid,
			stream_epoch, raw_seq, received_at, answered_through, raw_stream, copy_seq) values (lower($1), 1, $2, $3, $4, $5, 0,
			'lost-failure', $6, $7, $8, $9, $10, 0)`,
			testRepo, sha, row.kind, objectID, context, row.epoch, row.raw, row.received, row.answered, cievidence.CopiesStream)
		if row.applied {
			exec(`insert into applied_deliveries (delivery_id, effect) values ('lost-failure', $1)`, effect)
		}
		if got := marked(); got != row.keeps {
			t.Errorf("with %s, ci/x is marked %s: %t, want %t", row.name, GapStatusBeforeLaneGap, got, row.keeps)
		}
		exec(`delete from ci_receipt_debts`)
		exec(`delete from applied_deliveries where delivery_id = 'lost-failure'`)
	}

	registry := NewRegistry()
	first := statusReceiptRaw(t, "lost-failure", testEpoch, 3, 1, stamp(20), 102, false)
	first.PublishedAt = earliest.Add(-20 * time.Minute)
	applyReceipts(t, pool, registry, first)
	if marked() {
		t.Errorf("control: with the first attempt's first receipt alone, stored 20 minutes before the range's earliest copy, ci/x is marked")
	}
	redelivered := statusReceiptRaw(t, "lost-failure", testEpoch, 6, 2, stamp(20), 102, false)
	redelivered.PublishedAt = at(150)
	applyReceipts(t, pool, registry, redelivered)
	var raw int64
	var received time.Time
	if err := pool.QueryRow(ctx, `select raw_seq, received_at from ci_receipt_debts where delivery_guid = 'lost-failure'`).Scan(&raw, &received); err != nil {
		t.Fatal(err)
	}
	if raw != 3 || !received.Equal(at(150)) {
		t.Errorf("after the redelivery's first receipt the row holds lower bound %d received at %s; want 3 at %s", raw, received, at(150))
	}
	if !marked() {
		t.Errorf("with the redelivery's first receipt of the failing status from the intake, ci/x is not marked %s; main keeps the gap", GapStatusBeforeLaneGap)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, setting := range []string{"enable_seqscan", "enable_bitmapscan"} {
		if _, err := tx.Exec(ctx, `set local `+setting+` = off`); err != nil {
			t.Fatalf("turn %s off: %v", setting, err)
		}
	}
	var end *time.Time
	var scans int64
	if err := tx.QueryRow(ctx, `select ci_lane_gap_to()`).Scan(&end); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `select pg_stat_get_xact_numscans('ci_receipt_debts_first_only'::regclass)`).Scan(&scans); err != nil {
		t.Fatal(err)
	}
	_ = tx.Rollback(ctx)
	if end == nil || scans == 0 {
		t.Errorf("the lane gap's end is %v after %d scans of ci_receipt_debts_first_only; want the gap's end, read through the index", end, scans)
	}
	accepted := statusReceiptRaw(t, "lost-failure", testEpoch, 6, 3, stamp(20), 102, true)
	accepted.PublishedAt = at(120)
	applyReceipts(t, pool, registry, accepted)
	var exact int64
	if err := pool.QueryRow(ctx, `select raw_seq, received_at from ci_receipt_debts where delivery_guid = 'lost-failure'`).Scan(&exact, &received); err != nil {
		t.Fatal(err)
	}
	if exact != 6 || !received.Equal(at(120)) {
		t.Errorf("after the accepted copy's receipt, published before the redelivery's first receipt, the row holds copy %d received at %s; want 6 at %s",
			exact, received, at(120))
	}
	head := readHead(t, pool, testRepo, sha)
	if gap, ok := head.Touched("ci/x"); !ok || gap.Reason != GapCICopyNotApplied {
		t.Errorf("control: with the failing status's copy accepted, ci/x reads %+v, %t; want %s", gap, ok, GapCICopyNotApplied)
	}
}
