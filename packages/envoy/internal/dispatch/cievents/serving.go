package cievents

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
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
//
// Event evidence needs, besides the current activation's completed full backfill, proof that a lane
// gap under it can clear: the activation is above the generation recorded at the receipt-first
// migration (ci_lane_receipt_first) and was published more than 5 minutes after that migration, no
// receipt without the receipt_first mark was stored from 5 minutes before the activation on
// (ci_lane_copy_first), and the receipt ledger can prove a loss range's receipt coverage: the receipt
// durable that receipts reads is the one the topology declares, and the receipt intake's position on
// that stream incarnation and durable has no unproved floor and a ledger that starts before the
// stream's first retained receipt. No gap in the lane may be open, and no head of an open pull request may
// still owe its comparison with GitHub after one. Legacy evidence reads none of it, and receipts may be nil.
func SetServing(ctx context.Context, pool *store.Pool, receipts ReceiptStreams, generation int64, event bool, wakes ...string) error {
	if event && receipts == nil {
		return errors.New("cievents: event serving needs a reader of the receipt stream")
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if event {
		locked, err := advisorystore.TryCILaneControls().Try(ctx, tx)
		if err != nil {
			return err
		}
		if !locked {
			return fmt.Errorf("%w: the lane control is busy. Retry after the current operation finishes", ErrServingRefused)
		}
	} else if err := lockLaneControls(ctx, tx); err != nil {
		return err
	}
	var current int64
	var op string
	var backed, serving, afterMigration bool
	err = tx.QueryRow(ctx, `select c.generation, c.op,
		c.backfill_completed_at is not null and exists (
			select from ci_event_positions p where p.durable = $1 and p.worker = 0 and p.stream_epoch = c.stream_epoch
		), c.serving,
		exists (select from ci_lane_receipt_first f where c.generation > f.generation and c.published_at > f.migrated_at + interval '5 minutes')
		from ci_lane_controls c order by c.generation desc limit 1`,
		cievidence.NotificationsDurable).Scan(&current, &op, &backed, &serving, &afterMigration)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if event {
		switch {
		case op != contracts.LaneActivate || current != generation:
			return fmt.Errorf("%w: generation %d is not the current activation", ErrServingRefused, generation)
		case !backed:
			return fmt.Errorf("%w: activation %d has no completed full backfill", ErrServingRefused, generation)
		case !afterMigration:
			return fmt.Errorf("%w: activation %d was not published more than 5 minutes after the migration to the release that stores each receipt before its copy, "+
				"so no lane gap under it clears: suspend the lane and activate it again", ErrServingRefused, generation)
		}
		ledger, err := receiptLedgerRefusal(ctx, tx, receipts)
		if err != nil {
			return err
		}
		if ledger != "" {
			return fmt.Errorf("%w: the receipt ledger cannot prove a lane gap's receipt coverage: %s", ErrServingRefused, ledger)
		}
		// The receipt intake can commit a copy-first marker while serve reads coverage.
		// Lock the table because an activation with no marker has no row to lock.
		if _, err := tx.Exec(ctx, `lock table ci_lane_copy_first in share mode nowait`); err != nil {
			if store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
				return fmt.Errorf("%w: UNKNOWN: the copy-first receipt record is busy. Retry after the current operation finishes", ErrServingRefused)
			}
			return fmt.Errorf("UNKNOWN: lock the copy-first receipt record: %w", err)
		}
		var copyFirst bool
		if err := tx.QueryRow(ctx, `select exists (select from ci_lane_copy_first s
			join ci_lane_controls c on c.generation = $1 where s.published_at >= c.recorded_at - interval '5 minutes')`,
			generation).Scan(&copyFirst); err != nil {
			return fmt.Errorf("UNKNOWN: read the copy-first receipt record: %w", err)
		}
		if copyFirst {
			return fmt.Errorf("%w: a listener that stores copies before their receipts wrote under activation %d, so no lane gap under it clears: "+
				"suspend the lane and activate it again more than 5 minutes after every such listener has gone", ErrServingRefused, generation)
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
