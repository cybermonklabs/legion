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

// Serving reads the operator's selection for the current activation, not the intake's readiness.
func Serving(ctx context.Context, q store.Queryer) (bool, error) {
	var serving bool
	err := q.QueryRow(ctx, `select serving from ci_lane_serving`).Scan(&serving)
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

// SetServing records on activation generation, once its full backfill is recorded, that its evidence
// serves, or, with serve false, that the latest control's does not, without stopping the CI intake.
// While no evidence serves, the record reads no head whole (GapLaneNotServing). A concurrent
// activation cannot inherit a previous generation's selection. With serve false it also marks
// unread each row of pull_request_window_checks, where the database still holds that table: an
// older server reads it, this release does not write it, and a check that failed since must not
// count there as passed.
func SetServing(ctx context.Context, pool *store.Pool, generation int64, serve bool, wakes ...string) error {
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
	if serve {
		switch {
		case op != contracts.LaneActivate || current != generation:
			return fmt.Errorf("%w: generation %d is not the current activation", ErrServingRefused, generation)
		case !backed:
			return fmt.Errorf("%w: activation %d has no completed full backfill", ErrServingRefused, generation)
		}
	}
	if serving != serve {
		if _, err := tx.Exec(ctx, `update ci_lane_controls set serving = $2 where generation = $1`, current, serve); err != nil {
			return err
		}
		if err := MarkOpenHeadsOwed(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `select pg_notify(channel, '') from unnest($1::text[]) channel`, append(wakes, ServingChannel)); err != nil {
			return err
		}
	}
	if !serve {
		var held bool
		if err := tx.QueryRow(ctx, `select to_regclass('pull_request_window_checks') is not null`).Scan(&held); err != nil {
			return err
		}
		if held {
			if _, err := tx.Exec(ctx, `update pull_request_window_checks set unread = true where not unread`); err != nil {
				return err
			}
		}
	}
	return tx.Commit(ctx)
}
