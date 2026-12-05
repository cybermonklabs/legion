package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
)

// ErrIssueResolvedProgressGone is the progress row 20261205103102 creates for the issue_resolved
// fill not being there to read: the row absent from the table, or the table absent from the
// database. Every read of that row below wraps Postgres's own error in this sentinel so the boot
// loop (api.RunIssueResolvedFill) stops for good rather than retrying forever.
var ErrIssueResolvedProgressGone = errors.New("the issue_resolved fill has no progress row to read")

// IssueResolvedBatch is how many issues one transaction of FillIssueResolved recomputes. Each
// batch takes the advisory transaction lock the triggers take, reads the cursor row for update,
// recomputes issue_resolved for at most this many issues in key order, and advances the cursor, as
// a batch of FillPriorityMembers does: at 500 issues a batch, production's ~17,646 issues finish
// in ~36 short transactions, each holding the lock for milliseconds, so a concurrent writer waits
// at most one batch.
const IssueResolvedBatch = 500

// issueResolvedBatchSize is the batch size FillIssueResolved uses. It is a variable only so a test
// can force multi-batch passes over a small fixture without seeding thousands of issues.
var issueResolvedBatchSize = IssueResolvedBatch

// issueResolvedProgressEvery is how often a running fill logs where it has got to. It is a
// variable only so a test can observe progress lines without seeding a large deployment.
var issueResolvedProgressEvery = 30 * time.Second

// issueResolvedXidPoll is how often the fill checks whether every transaction older than
// migration 20261205103102 has ended before running its first batch.
const issueResolvedXidPoll = 50 * time.Millisecond

const (
	issueResolvedFillBeganLine    = "dispatch: the issue_resolved fill began"
	issueResolvedFillWaitingLine  = "dispatch: the issue_resolved fill is waiting for transactions older than the migration"
	issueResolvedFillFillingLine  = "dispatch: the issue_resolved fill is filling"
	issueResolvedFillFinishedLine = "dispatch: the issue_resolved fill finished"
	issueResolvedFillNothingLine  = "dispatch: the issue_resolved fill has nothing to do: every issue stored before this release has its row"
)

// fillIssueResolvedCursorQuery locks the singleton progress row for the length of one batch
// transaction, after lockPriorityMembersQuery, so two processes running the fill at once
// serialize cleanly and share the remaining keyset without deadlocking.
const fillIssueResolvedCursorQuery = `select cursor, done from issue_resolved_fill for update`

// IssueResolvedFillDone answers whether the issue_resolved boot fill has recorded itself
// finished. It reads the table's one row and takes no lock.
func (s *Store) IssueResolvedFillDone(ctx context.Context) (bool, error) {
	var done bool
	if err := s.Pool.QueryRow(ctx, "select done from issue_resolved_fill").Scan(&done); err != nil {
		return false, fmt.Errorf("read whether the issue_resolved fill is finished: %w",
			progressRowGone(ErrIssueResolvedProgressGone, err))
	}
	return done, nil
}

// FillIssueResolved writes issue_resolved's row of every issue stored before migrations
// 20261205103100 and 20261205103101 installed their triggers, and answers how many issues its own
// batches processed.
//
// It takes no lease, for the reason FillPriorityMembers takes none: each batch is a short
// transaction on the shared pool that takes the triggers' advisory lock (priority_members_lock,
// which issue_resolved_recompute takes too) first and then locks issue_resolved_fill for update,
// so two processes booting together serialize batch by batch, share the remaining cursor range
// without repeating work, and stop as soon as done reads true.
//
// Before its first batch, it waits until pg_snapshot_xmin(pg_current_snapshot()) is past
// issue_resolved_fill.migration_xid (recorded by 20261205103102, strictly after both trigger
// migrations committed), so every transaction that could have written a source row without firing
// the triggers has already ended and its rows are visible to the fill.
func (s *Store) FillIssueResolved(ctx context.Context) (int64, error) {
	fromKey, alreadyDone, err := s.waitForIssueResolvedMigrationXid(ctx)
	if err != nil {
		return 0, err
	}
	if alreadyDone {
		slog.Info(issueResolvedFillNothingLine)
		return 0, nil
	}

	started := time.Now()
	batchSize := issueResolvedBatchSize
	slog.Info(issueResolvedFillBeganLine, "from_key", fromKey, "batch", batchSize)
	var processed, batches int64
	said := started
	for {
		rows, finished, err := s.fillIssueResolvedBatch(ctx, batchSize)
		if err != nil {
			return processed, err
		}
		processed += rows
		batches++
		if finished {
			slog.Info(issueResolvedFillFinishedLine,
				"issues", processed, "batches", batches, "duration", time.Since(started))
			return processed, nil
		}
		if now := time.Now(); now.Sub(said) >= issueResolvedProgressEvery {
			said = now
			slog.Info(issueResolvedFillFillingLine,
				"issues", processed, "batches", batches, "elapsed", now.Sub(started))
		}
	}
}

// waitForIssueResolvedMigrationXid waits until every transaction with an xid at or below
// issue_resolved_fill.migration_xid has ended (pg_snapshot_xmin(pg_current_snapshot()) >
// migration_xid), or until another process records done = true. It answers the cursor its last
// read of the row found, which is where the first batch starts unless another process's batch
// moves it first.
func (s *Store) waitForIssueResolvedMigrationXid(ctx context.Context) (cursor string, alreadyDone bool, err error) {
	loggedWait := false
	for {
		var past, done bool
		if err := s.Pool.QueryRow(ctx, `
			select cursor, pg_snapshot_xmin(pg_current_snapshot()) > migration_xid, done
			from issue_resolved_fill
		`).Scan(&cursor, &past, &done); err != nil {
			return "", false, fmt.Errorf("check whether transactions older than the issue_resolved migration have ended: %w",
				progressRowGone(ErrIssueResolvedProgressGone, err))
		}
		if done {
			return cursor, true, nil
		}
		if past {
			return cursor, false, nil
		}
		if !loggedWait {
			loggedWait = true
			slog.Info(issueResolvedFillWaitingLine)
		}
		if err := clock.Real().Sleep(ctx, issueResolvedXidPoll); err != nil {
			return "", false, err
		}
	}
}

// fillIssueResolvedBatch runs one batch in a short transaction on the shared pool and commits it,
// answering how many issues it recomputed and whether the fill is finished.
func (s *Store) fillIssueResolvedBatch(ctx context.Context, batchSize int) (int64, bool, error) {
	ctx = WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("begin an issue_resolved fill batch: %w", err)
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, lockPriorityMembersQuery); err != nil {
		return 0, false, fmt.Errorf("take the issue_resolved lock: %w", err)
	}
	var cursor string
	var done bool
	if err := tx.QueryRow(ctx, fillIssueResolvedCursorQuery).Scan(&cursor, &done); err != nil {
		return 0, false, fmt.Errorf("take the issue_resolved fill's cursor: %w",
			progressRowGone(ErrIssueResolvedProgressGone, err))
	}
	if done {
		if err := tx.Commit(ctx); err != nil {
			return 0, false, fmt.Errorf("commit an already-finished issue_resolved fill batch: %w", err)
		}
		return 0, true, nil
	}

	rows, err := tx.Query(ctx, fillPriorityMembersNextKeysQuery, cursor, batchSize)
	if err != nil {
		return 0, false, fmt.Errorf("read the next batch of issues for issue_resolved: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, false, fmt.Errorf("read the issue keys for issue_resolved: %w", err)
	}

	finished := len(keys) == 0
	nextCursor := cursor
	if len(keys) > 0 {
		if _, err := tx.Exec(ctx, `select public.issue_resolved_recompute($1::text[], false)`, keys); err != nil {
			return 0, false, fmt.Errorf("recompute issue_resolved for a batch of %d issues: %w", len(keys), err)
		}
		nextCursor = keys[len(keys)-1]
	}
	if _, err := tx.Exec(ctx, `
		update issue_resolved_fill
		set cursor = $1,
		    done = $2,
		    completed_at = case when $2 then now() end
	`, nextCursor, finished); err != nil {
		return 0, false, fmt.Errorf("advance the issue_resolved fill's cursor: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, fmt.Errorf("commit an issue_resolved fill batch: %w", err)
	}
	return int64(len(keys)), finished, nil
}
