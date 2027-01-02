package cievents

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
)

// withdrawReceipt applies a receipt marked withdrawn (contracts.GitHubCIReceipt.Withdrawn). The
// listener stored a first receipt of the delivery, whose raw_sequence is a lower bound of its copy's
// sequence in the copy stream of raw_epoch, and then stored no receipt of an accepted copy; main
// stores no receipt at all there. It records the withdrawal in ci_receipt_withdrawals with its own
// place in the receipt stream (the message's epoch and sequence), and ci_receipt_uncovered then holds
// no row of the delivery in that stream whose newest first receipt stands before that place and whose
// lower bound is at or below the withdrawal's while no receipt of the row names an accepted copy. A first receipt of a later attempt stands after the
// withdrawal and holds again. It writes no ci_receipt_debts row: the intake can apply a withdrawal
// before the receipt it withdraws (one handed back and delivered again), and that receipt's row then
// holds nothing from its insert. A withdrawal that ends the hold of a stored row changes the head's
// facts (Changed), so the batch marks the head's check states owed and raises its evidence generation
// once (MarkOwed), as the commit that ends a hold by the one-minute rule does
// (delivery.recordAppliedReceipts); any other changes nothing. It takes the object's lock, as
// applyReceipt's writes of the same object do.
func withdrawReceipt(ctx context.Context, tx pgx.Tx, msg Message, rawStream string, object lanerepair.Object) (Applied, error) {
	r := msg.Receipt
	if rawStream != cievidence.CopiesStream || r.RawEpoch <= 0 {
		return Applied{}, nil // DecodeGitHubCIReceipt refuses such a withdrawal.
	}
	if err := lockReceiptObject(ctx, tx, receiptLockKey(rawStream, r.RawEpoch, object)); err != nil {
		return Applied{}, err
	}
	// The statement reads ci_receipt_uncovered in its own snapshot, which the insert does not change,
	// so ended says whether a row held before this withdrawal and no longer holds.
	var ended bool
	err := tx.QueryRow(ctx, `with withdrawn as (
			insert into ci_receipt_withdrawals (repo, head_sha, kind, object_id, context, attempt, stream_epoch,
				delivery_guid, raw_seq, received_at, receipt_epoch, receipt_seq)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $13, $11)
			on conflict do nothing
			returning 1)
		select exists (select 1 from withdrawn) and exists (
			select 1 from ci_receipt_debts d
			where (d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch, d.delivery_guid) =
					($1, $2, $3, $4, $5, $6, $7, $8)
				and d.raw_stream = $12 and d.copy_seq = 0
				and ($13::bigint, $11::bigint) > (d.first_receipt_epoch, d.first_receipt_seq) and d.raw_seq <= $9
				and exists (select 1 from ci_receipt_uncovered u
					where (u.repo, u.head_sha, u.kind, u.object_id, u.context, u.attempt, u.stream_epoch, u.delivery_guid,
							u.raw_stream, u.raw_seq) =
						(d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch, d.delivery_guid,
							d.raw_stream, d.raw_seq)))`,
		object.Repo, r.HeadSHA, r.Kind, object.ID, r.Context, int32(object.Attempt), r.RawEpoch, r.DeliveryGUID,
		int64(r.RawSequence), msg.PublishedAt, int64(msg.StreamSeq), rawStream, msg.StreamEpoch).Scan(&ended)
	if err != nil {
		return Applied{}, err
	}
	return Applied{Repo: object.Repo, SHA: r.HeadSHA, Changed: ended}, nil
}
