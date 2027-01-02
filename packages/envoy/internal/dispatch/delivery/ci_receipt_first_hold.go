package delivery

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// recordAppliedReceipts raises the receipt intake's applied_receipt_published_at to newest, the
// newest publish time of the receipts that tx commits, and marks owed the check states at the heads
// of the first receipts (copy_seq 0) whose hold that raise ends. A receipt whose copy the broker never
// accepted holds its context until the intake has applied a receipt published more than a minute
// after it (ci_receipt_uncovered, 20270101091002_ci_receipt_copy_proof). The watch of the intake's
// position records the acknowledgement floor with the broker's clock and writes none of this, so
// only a receipt applied ends such a hold, and the commit that ends it marks its head, as the commit
// of a copy marks the head it changes.
func recordAppliedReceipts(ctx context.Context, tx pgx.Tx, positionKey string, newest time.Time) error {
	if newest.IsZero() {
		return nil
	}
	if _, err := tx.Exec(ctx, `with before as (
			select applied_receipt_published_at as at from ci_event_positions
			where durable = $1 and worker = 0
			for update
		), raised as (
			update ci_event_positions p set applied_receipt_published_at = $2::timestamptz
			from before
			where p.durable = $1 and p.worker = 0 and (before.at is null or before.at < $2::timestamptz)
			returning before.at
		)
		select check_states_owe_commit(h.repo, h.head_sha) from (
			select distinct d.repo, d.head_sha
			from raised
			join ci_receipt_debts d on d.copy_seq = 0 and d.raw_seq > d.answered_through
				and d.received_at < $2::timestamptz - interval '1 minute'
				and d.received_at >= coalesce(raised.at, '-infinity'::timestamptz) - interval '1 minute'
		) h`, positionKey, newest); err != nil {
		return fmt.Errorf("record the newest receipt that the intake applied: %w", err)
	}
	return nil
}
