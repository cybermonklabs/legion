package cievents

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const ServingChannel = "dispatch_ci_serving"

// ServingSelect ends a statement that reads the operator's selection (Serving) as its last value:
// `select ` + ServingSelect reads it alone, and a statement that reads other values in the same
// round trip names them first.
const ServingSelect = `serving from ci_lane_serving`

// Serving reads the operator's selection for the current activation, not the intake's readiness.
func Serving(ctx context.Context, q store.Queryer) (bool, error) {
	var serving bool
	err := q.QueryRow(ctx, `select `+ServingSelect).Scan(&serving)
	return serving, err
}

// RecordFullBackfill records completion only for the activation the full run began on.
func RecordFullBackfill(ctx context.Context, q execer, generation int64, durable string) error {
	tag, err := q.Exec(ctx, `update ci_lane_controls c set backfill_completed_at = clock_timestamp()
		where generation = $1 and generation = (select max(generation) from ci_lane_controls) and op = 'activate'
		and exists (select from ci_event_positions p where p.durable = $2 and p.worker = 0 and p.stream_epoch = c.stream_epoch)`, generation, durable)
	if err == nil && tag.RowsAffected() != 1 {
		return fmt.Errorf("activation %d or its stream changed during the full backfill", generation)
	}
	return err
}

var ErrServingRefused = errors.New("CI serving mode refused")

// SetServing selects event evidence after a full backfill, or returns to legacy without stopping
// the CI intake. A concurrent activation cannot inherit a previous generation's selection.
func SetServing(ctx context.Context, pool *store.Pool, generation int64, event bool, wakes ...string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockLaneControls(ctx, tx); err != nil {
		return err
	}
	var current int64
	var op string
	var backed, serving bool
	err = tx.QueryRow(ctx, `select c.generation, c.op,
		c.backfill_completed_at is not null and exists (
			select from ci_event_positions p where p.durable = $1 and p.worker = 0 and p.stream_epoch = c.stream_epoch
		), c.serving from ci_lane_controls c order by c.generation desc limit 1`,
		cievidence.NotificationsDurable).Scan(&current, &op, &backed, &serving)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if event {
		switch {
		case op != contracts.LaneActivate || current != generation:
			return fmt.Errorf("%w: generation %d is not the current activation", ErrServingRefused, generation)
		case !backed:
			return fmt.Errorf("%w: activation %d has no completed full backfill", ErrServingRefused, generation)
		}
		if err := comparisonRefusal(ctx, tx); err != nil {
			return err
		}
	}
	if serving != event {
		if _, err := tx.Exec(ctx, `update ci_lane_controls set serving = $2 where generation = $1`, current, event); err != nil {
			return err
		}
		if err := MarkOpenHeadsOwed(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `select pg_notify(channel, '') from unnest($1::text[]) channel`, append(wakes, ServingChannel)); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func comparisonRefusal(ctx context.Context, tx pgx.Tx) error {
	var gapOpen bool
	var owed int64
	if err := tx.QueryRow(ctx, `select `+gapCanGrow+`, `+comparisonsOwed).Scan(&gapOpen, &owed); err != nil {
		return fmt.Errorf("UNKNOWN: read what a lane gap still owes: %w", err)
	}
	switch {
	case gapOpen:
		return fmt.Errorf("%w: a gap in the lane is still open. Retry after the CI intake has passed it", ErrServingRefused)
	case owed > 0:
		return fmt.Errorf("%w: %d heads of open pull requests still wait for their comparison with GitHub after a gap in the lane. "+
			"The repair compares them by itself, each within 24 hours: ci-lane status shows how many are left", ErrServingRefused, owed)
	}
	return nil
}
