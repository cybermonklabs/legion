package cievents

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReadChecksOrFirstReceipts is Read's head of repo at sha as the check selection reads it
// (Head.Checks), and, where that view is not whole at a head the record knows (Head.Known), whether
// first receipts alone hold it: each of its gaps is a receipt's (GapCICopyNotApplied), and every
// receipt of another kind than status that holds a context at the head (ci_receipt_uncovered) is a
// first receipt with no accepted copy (copy_seq 0), a receipt the listener stored before it published
// the copy. generation is then the head's evidence
// generation (ci_head_evidence), which each applied receipt or copy that changes the head raises
// (MarkOwed). It reads all of it in one snapshot, as ReadHeads does: its own where q is a store.Pool,
// and otherwise the caller's transaction, which must be REPEATABLE READ or SERIALIZABLE.
//
// Such a receipt holds the view as main's receipt holds it at the same position of the receipt stream,
// so a reader that chooses between the record and GitHub reads GitHub there as main's does. It can
// stay where the listener ended between its two receipts (20270101091002_ci_receipt_copy_proof names
// the ends of its hold), so such a reader keeps GitHub's answer while the generation stands, and such
// a receipt costs it one read (githubfacts.Store.HeadOrRevision). A status receipt's gap is no gap of
// the view (Gap.FromStatus), so a status receipt of any kind changes nothing here.
func ReadChecksOrFirstReceipts(ctx context.Context, q store.Queryer, repo, sha string) (view Head, held bool, generation int64, err error) {
	pool, opens := q.(snapshots)
	if !opens {
		return readChecksOrFirstReceipts(ctx, q, repo, sha)
	}
	err = pool.InSnapshot(ctx, func(tx pgx.Tx) (err error) {
		view, held, generation, err = readChecksOrFirstReceipts(ctx, tx, repo, sha)
		return err
	})
	return view, held, generation, err
}

func readChecksOrFirstReceipts(ctx context.Context, q store.Queryer, repo, sha string) (Head, bool, int64, error) {
	record, err := Read(ctx, q, repo, sha)
	if err != nil {
		return Head{}, false, 0, err
	}
	view := record.Checks()
	if !view.Known || view.Whole() || slices.ContainsFunc(view.Missing, func(gap Gap) bool { return gap.Reason != GapCICopyNotApplied }) {
		return view, false, 0, nil
	}
	var held bool
	var generation int64
	if err := q.QueryRow(ctx, `select not exists (select 1 from ci_receipt_uncovered
			where repo = lower($1) and head_sha = $2 and kind <> 'status' and coalesce(copy_seq, 1) <> 0),
		(select coalesce(max(generation), 0) from ci_head_evidence where repo = lower($1) and head_sha = $2)`,
		repo, sha).Scan(&held, &generation); err != nil {
		return Head{}, false, 0, fmt.Errorf("cievents: read the receipts that hold %s@%s: %w", repo, sha, err)
	}
	if !held {
		return view, false, 0, nil
	}
	return view, true, generation, nil
}
