package delivery

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// recordAppliedReceipts raises the receipt intake's applied_receipt_published_at to newest, the
// newest publish time of the receipts that tx applies (a receipt the batch refused or parked gives
// none), and marks owed the check states at the heads of the first receipts (copy_seq 0) whose hold
// that raise ends. A receipt whose copy the broker never accepted holds its context until the intake
// has applied a receipt published more than a minute after it (ci_receipt_uncovered,
// 20270101091002_ci_receipt_copy_proof), or a withdrawal published after it. The watch of the
// intake's position records the acknowledgement floor with the broker's clock and writes none of
// this, so only a receipt applied ends such a hold, and the commit that ends it marks its head, as
// the commit of a copy marks the head it changes. A row that a withdrawal already ended marks nothing
// here: the commit of the withdrawal marked its head (cievents.withdrawReceipt).
func recordAppliedReceipts(ctx context.Context, tx pgx.Tx, positionKey string, newest time.Time) error {
	if newest.IsZero() {
		return nil
	}
	if _, err := tx.Exec(ctx, recordAppliedReceiptsSQL, positionKey, newest); err != nil {
		return fmt.Errorf("record the newest receipt that the intake applied: %w", err)
	}
	return nil
}

// recordAppliedReceiptsSQL raises the position's applied_receipt_published_at ($1 the position, $2
// the newest receipt the batch applied) and marks the heads of the rows with no accepted copy whose
// hold that raise ends. It reads those rows as a range of ci_receipt_debts_first_receipts
// (20270101091006), the rows with no accepted copy by first_receipt_at.
const recordAppliedReceiptsSQL = `with before as (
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
				and d.first_receipt_at < $2::timestamptz - interval '1 minute'
				and d.first_receipt_at >= coalesce(raised.at, '-infinity'::timestamptz) - interval '1 minute'
				and not exists (select 1 from ci_receipt_withdrawals w
					where (w.repo, w.head_sha, w.kind, w.object_id, w.context, w.attempt, w.stream_epoch, w.delivery_guid) =
							(d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch, d.delivery_guid)
						and (w.receipt_epoch, w.receipt_seq) > (d.first_receipt_epoch, d.first_receipt_seq)
						and w.raw_seq >= d.raw_seq)
		) h`
