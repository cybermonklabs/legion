package cievents

import (
	"context"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	settledReceiptPages = 500
	settledReceiptsMost = 1_000_000
)

// DiscardSettledReceipts deletes the receipts that no reader needs any more, so that the table holds
// what is owed and little else: those whose own message the intake applied and holds no part of, at
// appliedSince or later. A receipt stays where a repair claimed or answered its object, since a later
// receipt of the object takes over that claim, and where its applied delivery is older than
// appliedSince, since the prune of the applied deliveries could remove that row before the stream
// stops redelivering the receipt, which would then be stored again as uncovered.
//
// It walks the table in transactions of settledReceiptPages pages each, so none holds back the
// events horizon, and stops after settledReceiptsMost receipts. The next pass goes on from there,
// since those are gone.
//
// The conditions on the claim stand in the delete itself, so a delete that waits for a claim of the
// row sees it. Its `offset 0` keeps the read of applied_deliveries by key.
func DiscardSettledReceipts(ctx context.Context, pool *store.Pool, appliedSince time.Time) (int64, error) {
	return discardSettledReceipts(ctx, pool, appliedSince, settledReceiptPages, settledReceiptsMost)
}

func discardSettledReceipts(ctx context.Context, pool *store.Pool, appliedSince time.Time, pages, most int64) (int64, error) {
	var size, discarded int64
	if err := pool.QueryRow(ctx, `select pg_relation_size('ci_receipt_debts') / current_setting('block_size')::bigint`).Scan(&size); err != nil {
		return 0, fmt.Errorf("read the size of the CI receipts: %w", err)
	}
	for first := int64(0); first < size && discarded < most; first += pages {
		tag, err := pool.Exec(ctx, settledReceiptsDelete, first, first+pages, appliedSince)
		if err != nil {
			return discarded, fmt.Errorf("discard the settled CI receipts of pages %d to %d: %w", first, first+pages-1, err)
		}
		discarded += tag.RowsAffected()
	}
	return discarded, nil
}

const settledReceiptsDelete = `
	delete from ci_receipt_debts d
	where d.ctid >= format('(%s,0)', $1::bigint)::tid and d.ctid < format('(%s,0)', $2::bigint)::tid
		and d.claimed_through = 0 and d.answered_through = 0
		and exists (
			select 1 from applied_deliveries a
			where a.delivery_id = d.delivery_guid and a.effect = 'ci_' || d.kind and a.applied_at >= $3
				and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect)
			offset 0)`
