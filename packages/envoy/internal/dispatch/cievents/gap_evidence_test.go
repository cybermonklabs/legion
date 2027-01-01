package cievents

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEachDiscontinuityOfTheFetchLedgerKeepsItsOwnCutoff checks InsertCIGap's identity for a row of
// the reason fetch_ledger_unverified, which a later release writes once for each discontinuity of
// its fetch ledger: the row is opaque, so its gap_to is a cutoff of the lane hold. A second
// discontinuity that discards a copy of the same extent, with the same first publish time, is a new
// observation with a later cutoff, and its row is stored. The same row again is a repeat, and a
// replay of any other reason with a later gap_to stays a repeat.
func TestEachDiscontinuityOfTheFetchLedgerKeepsItsOwnCutoff(t *testing.T) {
	pool := storetest.Open(t).Pool
	from := time.Date(2026, 12, 29, 1, 0, 0, 0, time.UTC)
	first := from.Add(10 * time.Minute)
	second := from.Add(40 * time.Minute)
	insert := func(t *testing.T, ctx context.Context, tx pgx.Tx, row CIGapRow) bool {
		t.Helper()
		if err := LockCILane(ctx, tx); err != nil {
			t.Fatal(err)
		}
		_, inserted, err := InsertCIGap(ctx, tx, row)
		if err != nil {
			t.Fatal(err)
		}
		return inserted
	}
	begin := func(t *testing.T) (context.Context, pgx.Tx) {
		t.Helper()
		ctx := t.Context()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(ctx)) })
		return ctx, tx
	}
	ledger := func(to time.Time) CIGapRow {
		return CIGapRow{Epoch: 1, First: 7, Last: 7, From: from, To: to, Unmeasured: true, Reason: "fetch_ledger_unverified"}
	}

	t.Run("a second discontinuity of one extent is stored and moves the cutoff", func(t *testing.T) {
		ctx, tx := begin(t)
		if !insert(t, ctx, tx, ledger(first)) {
			t.Fatal("the first discontinuity's row of copy 7 was not stored")
		}
		if insert(t, ctx, tx, ledger(first)) {
			t.Fatal("the first discontinuity's row was stored twice")
		}
		if !insert(t, ctx, tx, ledger(second)) {
			t.Fatalf("the second discontinuity's row of copy 7, cutoff %s, was not stored: the row of the first, cutoff %s, matched it",
				second.Format(time.RFC3339), first.Format(time.RFC3339))
		}
		var rows int
		var cutoff *time.Time
		if err := tx.QueryRow(ctx, `select (select count(*) from ci_event_gaps where reason = 'fetch_ledger_unverified'), ci_lane_gap_to()`).
			Scan(&rows, &cutoff); err != nil {
			t.Fatal(err)
		}
		if rows != 2 {
			t.Fatalf("ci_event_gaps holds %d fetch_ledger_unverified rows, want 2", rows)
		}
		if cutoff == nil || !cutoff.Equal(second) {
			t.Fatalf("ci_lane_gap_to() is %v, want the second discontinuity's cutoff %s", cutoff, second.Format(time.RFC3339))
		}
	})

	t.Run("a stream_recreated replay with a later gap_to is a repeat", func(t *testing.T) {
		ctx, tx := begin(t)
		replaced := CIGapRow{Epoch: 2, First: 1, Last: 5, From: from, To: first, Unmeasured: true, Reason: CIGapStreamRecreated}
		if !insert(t, ctx, tx, replaced) {
			t.Fatal("the stream_recreated row was not stored")
		}
		replaced.To = second
		if insert(t, ctx, tx, replaced) {
			t.Fatal("a replay of the stream_recreated row with a later gap_to was stored again")
		}
	})
}
