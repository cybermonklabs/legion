package store

import (
	"context"
	"testing"
	"time"
)

const receiptSettlementsVersion = 20261228152813

// An open measured gap of one sequence is a known extent: a loss range that holds that sequence,
// with its receipt coverage proved under a lane activation made after the gap cover migration,
// releases the lane gap it holds. The settlement migration leaves such a row measured, so the
// covered gap still holds no status before it.
// The coverage-removed control shows that the same rows hold the lane while the range's coverage
// is not proved, so the release after the migration comes from the coverage and not from rows
// that never hold.
// Mutant: put back the statement that marks every open one-sequence gap no operator purge recorded
// unmeasured (fails: the row reads unmeasured and the lane gap ends at the gap's end).
func TestTheSettlementMigrationKeepsAnOpenSingleCopyRowMeasured(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, migrationBefore(t, receiptSettlementsVersion))
	var firstGeneration int64
	var migratedAt time.Time
	if err := store.Pool.QueryRow(ctx, `select generation, migrated_at from ci_lane_receipt_first`).Scan(&firstGeneration, &migratedAt); err != nil {
		t.Fatal(err)
	}
	base := migratedAt.Add(time.Hour)
	if _, err := store.Pool.Exec(ctx, `insert into ci_lane_controls
			(generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, published_at)
		values ($1, 'activate', 'settlement-single-copy', 'digest', $2, 1, 1, 'settlement-single-copy', '{}', $3)`,
		firstGeneration+1, migratedAt, migratedAt.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool.Exec(ctx, `insert into ci_event_gaps
			(stream_epoch, first_seq, last_seq, gap_from, gap_to, unmeasured, operator_purge)
		values (1, 6, 6, $1, $2, false, false)`, base, base.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool.Exec(ctx, `insert into ci_loss_recovery
			(stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase, receipt_covered_at, receipt_covered_epoch)
		values (1, 6, 6, 6, $1, $2, 'ready', $3, 2)`,
		base.Add(10*time.Minute), base.Add(time.Hour), base.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	var hold *time.Time
	if err := store.Pool.QueryRow(ctx, `select ci_lane_gap_to()`).Scan(&hold); err != nil {
		t.Fatal(err)
	}
	if hold != nil {
		t.Fatalf("before the migration, the lane gap with the range's coverage proved ends at %s, want none", hold)
	}
	func() {
		tx, err := store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `update ci_loss_recovery set receipt_covered_at = null`); err != nil {
			t.Fatal(err)
		}
		var uncovered *time.Time
		if err := tx.QueryRow(ctx, `select ci_lane_gap_to()`).Scan(&uncovered); err != nil {
			t.Fatal(err)
		}
		if uncovered == nil || !uncovered.Equal(base.Add(time.Hour)) {
			t.Fatalf("with the range's coverage not proved, the lane gap ends at %v, want %s", uncovered, base.Add(time.Hour))
		}
	}()

	if err := store.MigrateThrough(ctx, receiptSettlementsVersion); err != nil {
		t.Fatal(err)
	}
	var unmeasured bool
	if err := store.Pool.QueryRow(ctx, `select unmeasured from ci_event_gaps`).Scan(&unmeasured); err != nil {
		t.Fatal(err)
	}
	if err := store.Pool.QueryRow(ctx, `select ci_lane_gap_to()`).Scan(&hold); err != nil {
		t.Fatal(err)
	}
	if unmeasured || hold != nil {
		t.Fatalf("after the settlement migration, the open one-sequence gap reads unmeasured %t and the lane gap ends at %v, want measured and no lane gap",
			unmeasured, hold)
	}
}
