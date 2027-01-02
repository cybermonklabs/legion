package cievents

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// receiptDebtKey is ci_receipt_debts' primary key, which ci_receipt_uncovered keeps for each row.
const receiptDebtKey = `repo, head_sha, kind, object_id, context, attempt, stream_epoch, delivery_guid`

// readersHold is true for a row d of ci_receipt_debts at which a reader that chooses between the
// record and GitHub holds, once ci_receipt_uncovered holds the row: a receipt that names a copy (a
// receipt of an accepted copy, or one receipt of the release before, copy_seq not 0), or a first
// receipt with no accepted copy (copy_seq 0) in its first minute in the record
// (first_receipt_stored_at, its newest first receipt's).
//
// The listener stores a first receipt before it publishes the copy, and within 11 seconds it stores
// the receipt of the accepted copy or a withdrawal (internal/webhook: its store deadline,
// githubHandleDeadline less githubRecordReserve, then ciReceiptWithdrawWait), each after it in the
// receipt stream, so the intake applies that receipt within the minute unless it stalls between them. In that minute the row holds a reader as main's
// receipt holds it at the same position of the receipt stream, and the reader reads GitHub on each
// ask as main's does. After it the listener is known to have ended between its two receipts; main
// stores no receipt then (its one receipt follows the accepted copy), so the reader answers past the
// row from the record as main does, with no request to GitHub. The check selection holds the row's
// context until its hold ends (20270101091002_ci_receipt_copy_proof). A row with no first receipt time
// holds: only a row this release's intake stored names copy_seq 0, and it stores that time with it.
const readersHold = `(coalesce(d.copy_seq, 1) <> 0 or d.first_receipt_stored_at is null
		or d.first_receipt_stored_at > now() - interval '1 minute')`

// ReadPastStuckFirstReceipts is Read's head of repo at sha as the check selection reads it
// (Head.Checks), and whether that view is whole but for stuck first receipts: each of its gaps is a
// receipt's (GapCICopyNotApplied), and no receipt of another kind than status that holds a context at
// the head (ci_receipt_uncovered) holds a reader (readersHold), so each is a first receipt with no
// accepted copy that the intake stored more than a minute ago. It reads both in one snapshot, as
// ReadHeads does: its own where q is a store.Pool, and otherwise the caller's transaction, which must
// be REPEATABLE READ or SERIALIZABLE.
//
// A reader that only chooses between the record and GitHub answers past such a receipt from the
// record, as main does where it stores no receipt, and so sends main's requests
// (githubfacts.Store.Head). A status receipt's gap is no gap of the view (Gap.FromStatus), so a status
// receipt of any kind changes nothing here.
func ReadPastStuckFirstReceipts(ctx context.Context, q store.Queryer, repo, sha string) (view Head, whole bool, err error) {
	pool, opens := q.(snapshots)
	if !opens {
		return readPastStuckFirstReceipts(ctx, q, repo, sha)
	}
	err = pool.InSnapshot(ctx, func(tx pgx.Tx) (err error) {
		view, whole, err = readPastStuckFirstReceipts(ctx, tx, repo, sha)
		return err
	})
	return view, whole, err
}

func readPastStuckFirstReceipts(ctx context.Context, q store.Queryer, repo, sha string) (Head, bool, error) {
	record, err := Read(ctx, q, repo, sha)
	if err != nil {
		return Head{}, false, err
	}
	view := record.Checks()
	if view.Whole() {
		return view, true, nil
	}
	if slices.ContainsFunc(view.Missing, func(gap Gap) bool { return gap.Reason != GapCICopyNotApplied }) {
		return view, false, nil
	}
	var past bool
	if err := q.QueryRow(ctx, `select not exists (select 1 from ci_receipt_uncovered u
		join ci_receipt_debts d using (`+receiptDebtKey+`)
		where u.repo = lower($1) and u.head_sha = $2 and u.kind <> 'status' and `+readersHold+`)`,
		repo, sha).Scan(&past); err != nil {
		return Head{}, false, fmt.Errorf("cievents: read the receipts that hold %s@%s: %w", repo, sha, err)
	}
	return view, past, nil
}
