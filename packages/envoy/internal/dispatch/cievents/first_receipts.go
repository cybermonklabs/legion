package cievents

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReadPastFirstReceipts is Read's head of repo at sha as the check selection reads it (Head.Checks),
// and whether that view is whole but for first receipts: each of its gaps is a receipt's
// (GapCICopyNotApplied), and every receipt of another kind than status that holds a context at the
// head (ci_receipt_uncovered) is a first receipt with no accepted copy (copy_seq 0). It reads both in
// one snapshot, as ReadHeads does: its own where q is a store.Pool, and otherwise the caller's
// transaction, which must be REPEATABLE READ or SERIALIZABLE.
//
// Main stores no receipt before the broker accepts the copy, so a first receipt with no accepted copy
// stands where main holds nothing. The check selection reads its context as unread, as the release
// holds it; a reader that only chooses between the record and GitHub answers past it from the record,
// as main does, and so sends main's requests (githubfacts.Store.Head). A status receipt's gap is no gap
// of the view (Gap.FromStatus), so a status receipt of any kind changes nothing here.
func ReadPastFirstReceipts(ctx context.Context, q store.Queryer, repo, sha string) (view Head, whole bool, err error) {
	pool, opens := q.(snapshots)
	if !opens {
		return readPastFirstReceipts(ctx, q, repo, sha)
	}
	err = pool.InSnapshot(ctx, func(tx pgx.Tx) (err error) {
		view, whole, err = readPastFirstReceipts(ctx, tx, repo, sha)
		return err
	})
	return view, whole, err
}

func readPastFirstReceipts(ctx context.Context, q store.Queryer, repo, sha string) (Head, bool, error) {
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
	var alone bool
	if err := q.QueryRow(ctx, `select not exists (select 1 from ci_receipt_uncovered
		where repo = lower($1) and head_sha = $2 and kind <> 'status' and coalesce(copy_seq, 1) <> 0)`,
		repo, sha).Scan(&alone); err != nil {
		return Head{}, false, fmt.Errorf("cievents: read the receipts that hold %s@%s: %w", repo, sha, err)
	}
	return view, alone, nil
}
