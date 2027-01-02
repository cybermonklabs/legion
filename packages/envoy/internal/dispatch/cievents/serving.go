package cievents

import (
	"context"
	"errors"
	"fmt"
	"time"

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
// Event evidence needs a reader of the receipt stream, so SetServing returns to legacy only, and
// ReadingReceipts(receipts).SetServing selects either.
func SetServing(ctx context.Context, pool *store.Pool, generation int64, event bool, wakes ...string) error {
	return setServing(ctx, pool, nil, generation, event, wakes)
}

// ReceiptServing is SetServing with the reader of the receipt stream that event evidence needs.
type ReceiptServing struct{ receipts ReceiptStreams }

// ReadingReceipts gives SetServing the reader of the receipt stream that event evidence needs.
func ReadingReceipts(receipts ReceiptStreams) ReceiptServing {
	return ReceiptServing{receipts: receipts}
}

// SetServing is the package's SetServing, reading the receipt stream through r. Event evidence
// needs, besides the current activation's completed full backfill, proof that a lane gap under it
// can clear: the activation was published more than 5 minutes after the receipt-first
// migration (20270101091000 in schema_migrations), no receipt without the receipt_first mark was
// stored from 5 minutes before the activation on (copy_first_at of the receipt intake's position),
// and the receipt ledger can prove a loss range's receipt coverage: the receipt durable that
// receipts reads is the one the topology declares, and the receipt intake's position on that stream
// incarnation and durable has no unproved floor and a ledger that starts before the stream's first
// retained receipt. Legacy evidence reads none of it, and receipts may be nil.
func (r ReceiptServing) SetServing(ctx context.Context, pool *store.Pool, generation int64, event bool, wakes ...string) error {
	return setServing(ctx, pool, r.receipts, generation, event, wakes)
}

func setServing(ctx context.Context, pool *store.Pool, receipts ReceiptStreams, generation int64, event bool, wakes []string) error {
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
		exists (select from public.schema_migrations m where m.version = 20270101091000
			and c.published_at > m.applied_at + interval '5 minutes')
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
		// The receipt intake writes its position row in each batch it commits, copy_first_at
		// included, so serve reads the ledger and the copy-first time under that row's lock.
		if _, err := tx.Exec(ctx, `lock table ci_event_positions in share row exclusive mode nowait`); err != nil {
			return fmt.Errorf("%w: planted fault: ci_event_positions is busy: %v", ErrServingRefused, err)
		}
		var copyFirstAt *time.Time
		err = tx.QueryRow(ctx, `select copy_first_at from ci_event_positions where durable = $1 and worker = 0 for update nowait`,
			cievidence.ReceiptsDurable).Scan(&copyFirstAt)
		switch {
		case store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable):
			return fmt.Errorf("%w: UNKNOWN: the receipt intake's position is busy. Retry after the current operation finishes", ErrServingRefused)
		case errors.Is(err, pgx.ErrNoRows):
			return fmt.Errorf("%w: UNKNOWN: the receipt intake holds no position. Wait for it to watch %s", ErrServingRefused, cievidence.ReceiptsDurable)
		case err != nil:
			return fmt.Errorf("UNKNOWN: lock the receipt intake's position: %w", err)
		}
		ledger, err := receiptLedgerRefusal(ctx, tx, receipts)
		if err != nil {
			return err
		}
		if ledger != "" {
			return fmt.Errorf("%w: the receipt ledger cannot prove a lane gap's receipt coverage: %s", ErrServingRefused, ledger)
		}
		var copyFirst bool
		if err := tx.QueryRow(ctx, `select coalesce($2::timestamptz >= c.recorded_at - interval '5 minutes', false)
			from ci_lane_controls c where c.generation = $1`, generation, copyFirstAt).Scan(&copyFirst); err != nil {
			return fmt.Errorf("UNKNOWN: read the activation's record time: %w", err)
		}
		if copyFirst {
			return fmt.Errorf("%w: a listener that stores copies before their receipts wrote under activation %d, so no lane gap under it clears: "+
				"suspend the lane and activate it again more than 5 minutes after every such listener has gone", ErrServingRefused, generation)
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
