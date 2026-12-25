package cievents

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ServingChannel wakes the release before this one, whose CI polling loops reread the operator's
// serving selection when a lane control applies.
const ServingChannel = "dispatch_ci_serving" // kept for one release: ci-polling-loops

const recordBackfill = `with prior as (select backfill_completed_at is null as unrecorded from ci_lane_controls where generation = $1)
	update ci_lane_controls c set backfill_completed_at = clock_timestamp()
	where generation = $1 and generation = (select max(generation) from ci_lane_controls) and op = 'activate'
		and exists (select from ci_event_positions p where p.durable = $2 and p.worker = 0 and p.stream_epoch = c.stream_epoch)
	returning (select unrecorded from prior)`

const staleWindowViews = `insert into ci_head_evidence (repo, head_sha, generation)
	select distinct lower(repo), head_sha, 1 from pull_request_event_window_checks order by 1, 2
	on conflict (repo, head_sha) do update set generation = ci_head_evidence.generation + 1`

// RecordFullBackfill records that a full backfill run of the CI lane's activation generation
// completed, which ends the lane's gap of that activation (GapLaneNotBackfilled). It records
// nothing, and answers an error, unless generation is the latest control, an activation, and the
// intake's position at durable (worker 0) is on the stream epoch the activation came on: the run
// read the activation it began on. Where this is the activation's first recorded completion, the
// same transaction, under the lane controls' lock, advances the evidence generation of every head
// the merge window holds a view of (ci_head_evidence), so no view read before it stays current
// (ci_window_evidence_current); records a gap of every window repository (merge_window_event_gaps),
// so the window's next repair pass reads each repository whole again; marks owed the check states
// of every issue that holds an open pull request (MarkOpenHeadsOwed); and notifies each channel of
// wakes.
func RecordFullBackfill(ctx context.Context, pool *store.Pool, generation int64, durable string, wakes ...string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockLaneControls(ctx, tx); err != nil {
		return err
	}
	var first bool
	switch err := tx.QueryRow(ctx, recordBackfill, generation, durable).Scan(&first); {
	case errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("activation %d or its stream changed during the full backfill", generation)
	case err != nil:
		return err
	}
	if first {
		if _, err := tx.Exec(ctx, staleWindowViews); err != nil {
			return fmt.Errorf("advance the evidence generation of each head the merge window holds a view of: %w", err)
		}
		if _, err := tx.Exec(ctx, `insert into merge_window_event_gaps (repo, reason, recorded_at) values (null, $1, clock_timestamp())`,
			fmt.Sprintf("the full backfill of CI lane activation %d was recorded", generation)); err != nil {
			return fmt.Errorf("record a merge window gap of every repository: %w", err)
		}
		if err := MarkOpenHeadsOwed(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `select pg_notify(channel, '') from unnest($1::text[]) channel`, wakes); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
