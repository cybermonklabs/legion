package cievents

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
)

// RecordParkedRead records a repair answer the intake parked as a read of the object it names, so it
// counts as a read for the repair's wait (plan D6, D7): the object's read_at (the answer's read
// time, or publishedAt where it names none), read_status 0 and read_phase, where this build holds
// the kind's table (check_run alone in this build) and the record holds the object. A newer read
// already recorded stays. It writes nothing for a replay, which reads nothing, for a kind whose table
// this build lacks, or for an object the record does not hold (a stub row records such a read from
// W2-E4 on).
func RecordParkedRead(ctx context.Context, tx pgx.Tx, r *contracts.CIRepair, publishedAt time.Time) error {
	if r == nil || !r.IsRead() || r.Kind != contracts.GithubCheckRun || r.ObjectID <= 0 {
		return nil
	}
	readAt := r.ReadAt
	if readAt.IsZero() {
		readAt = publishedAt
	}
	if _, err := tx.Exec(ctx, `update ci_check_runs set read_at = $2, read_status = 0, read_phase = $3
		where check_run_id = $1 and (read_at is null or read_at <= $2)`,
		r.ObjectID, readAt, nullText(clean(r.Phase))); err != nil {
		return fmt.Errorf("cievents: record the parked read of check run %d: %w", r.ObjectID, err)
	}
	return nil
}
