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

// ErrPriorityMembersProgressGone is the progress row 20261203101734 creates for the
// priority_members fill not being there to read: the row absent from the table, or the table
// absent from the database. Every read of that row below wraps Postgres's own error in this
// sentinel so the boot loop (api.RunPriorityMembersFill) stops for good rather than retrying
// forever.
var ErrPriorityMembersProgressGone = errors.New("the priority_members fill has no progress row to read")

// PriorityMembersBatch is how many issues one transaction of FillPriorityMembers recomputes.
// Each batch takes the shared advisory transaction lock, reads the cursor row for update,
// recomputes priority_members for at most this many issues in key order, and advances the cursor.
// At 500 issues per batch, production's ~17,646 issues finish in ~36 short transactions, each
// holding the advisory lock for milliseconds so concurrent writers wait at most one batch.
const PriorityMembersBatch = 500

// priorityMembersBatchSize is the batch size FillPriorityMembers uses. It is a variable only so a
// test can force multi-batch passes over a small fixture without seeding thousands of issues.
var priorityMembersBatchSize = PriorityMembersBatch

// priorityMembersProgressEvery is how often a running fill logs where it has got to. It is a
// variable only so a test can observe progress lines without seeding a large deployment.
var priorityMembersProgressEvery = 30 * time.Second

// priorityMembersXidPoll is how often the fill checks whether every transaction older than
// migration 20261203101734 has ended before running its first batch.
const priorityMembersXidPoll = 50 * time.Millisecond

const (
	priorityMembersFillBeganLine    = "dispatch: the priority_members fill began"
	priorityMembersFillWaitingLine  = "dispatch: the priority_members fill is waiting for transactions older than the migration"
	priorityMembersFillFillingLine  = "dispatch: the priority_members fill is filling"
	priorityMembersFillFinishedLine = "dispatch: the priority_members fill finished"
	priorityMembersFillNothingLine  = "dispatch: the priority_members fill has nothing to do: every issue stored before this release has its membership"
)

// lockPriorityMembersQuery takes the one transaction-scoped advisory lock shared by the
// priority_members triggers and the boot fill's batches, so every recompute runs serially after
// every writer committed before it. Migration 20261203101732's priority_members_lock spells the
// key, which priority_members_recompute takes through the same function.
const lockPriorityMembersQuery = `select public.priority_members_lock()`

// fillPriorityMembersCursorQuery locks the singleton progress row for the length of one batch
// transaction, after lockPriorityMembersQuery, so two processes running the fill at once
// serialize cleanly and share the remaining keyset without deadlocking.
const fillPriorityMembersCursorQuery = `select cursor, done from priority_members_fill for update`

// fillPriorityMembersNextKeysQuery reads the next keyset page of issues above the cursor.
const fillPriorityMembersNextKeysQuery = `
	select key
	from issues
	where key > $1
	order by key
	limit $2`

// PriorityMembersFillDone answers whether the priority_members boot fill has recorded itself
// finished. It reads the table's one row and takes no lock.
func (s *Store) PriorityMembersFillDone(ctx context.Context) (bool, error) {
	var done bool
	if err := s.Pool.QueryRow(ctx, "select done from priority_members_fill").Scan(&done); err != nil {
		return false, fmt.Errorf("read whether the priority_members fill is finished: %w",
			progressRowGone(ErrPriorityMembersProgressGone, err))
	}
	return done, nil
}

// FillPriorityMembers populates priority_members for every issue stored before migrations
// 20261203101732 and 20261203101733 installed their triggers, and answers how many issues its own
// batches processed.
//
// Why it takes no lease: each batch is a short transaction on the shared pool that acquires
// lockPriorityMembersQuery first and then locks priority_members_fill for update. Two processes
// booting together therefore serialize batch by batch, share the remaining cursor range without
// repeating work, and stop as soon as done reads true.
//
// Before its first batch, it waits until pg_snapshot_xmin(pg_current_snapshot()) is past
// priority_members_fill.migration_xid (recorded by 20261203101734, strictly after both trigger
// migrations committed), so every transaction that could have written a source row without firing
// the triggers has already ended and its rows are visible to the fill.
func (s *Store) FillPriorityMembers(ctx context.Context) (int64, error) {
	fromKey, alreadyDone, err := s.waitForPriorityMembersMigrationXid(ctx)
	if err != nil {
		return 0, err
	}
	if alreadyDone {
		slog.Info(priorityMembersFillNothingLine)
		return 0, nil
	}

	started := time.Now()
	batchSize := priorityMembersBatchSize
	slog.Info(priorityMembersFillBeganLine, "from_key", fromKey, "batch", batchSize)
	var processed, batches int64
	said := started
	for {
		rows, finished, err := s.fillPriorityMembersBatch(ctx, batchSize)
		if err != nil {
			return processed, err
		}
		processed += rows
		batches++
		if finished {
			slog.Info(priorityMembersFillFinishedLine,
				"issues", processed, "batches", batches, "duration", time.Since(started))
			return processed, nil
		}
		if now := time.Now(); now.Sub(said) >= priorityMembersProgressEvery {
			said = now
			slog.Info(priorityMembersFillFillingLine,
				"issues", processed, "batches", batches, "elapsed", now.Sub(started))
		}
	}
}

// waitForPriorityMembersMigrationXid waits until every transaction with an xid at or below
// priority_members_fill.migration_xid has ended (pg_snapshot_xmin(pg_current_snapshot()) >
// migration_xid), or until another process records done = true. It answers the cursor its last
// read of the row found, which is where the first batch starts unless another process's batch
// moves it first.
func (s *Store) waitForPriorityMembersMigrationXid(ctx context.Context) (cursor string, alreadyDone bool, err error) {
	loggedWait := false
	for {
		var past, done bool
		if err := s.Pool.QueryRow(ctx, `
			select cursor, pg_snapshot_xmin(pg_current_snapshot()) > migration_xid, done
			from priority_members_fill
		`).Scan(&cursor, &past, &done); err != nil {
			return "", false, fmt.Errorf("check whether transactions older than the priority_members migration have ended: %w",
				progressRowGone(ErrPriorityMembersProgressGone, err))
		}
		if done {
			return cursor, true, nil
		}
		if past {
			return cursor, false, nil
		}
		if !loggedWait {
			loggedWait = true
			slog.Info(priorityMembersFillWaitingLine)
		}
		if err := clock.Real().Sleep(ctx, priorityMembersXidPoll); err != nil {
			return "", false, err
		}
	}
}

// fillPriorityMembersBatch runs one batch in a short transaction on the shared pool and commits
// it, answering how many issues it recomputed and whether the fill is finished.
func (s *Store) fillPriorityMembersBatch(ctx context.Context, batchSize int) (int64, bool, error) {
	ctx = WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("begin a priority_members fill batch: %w", err)
	}
	defer tx.Rollback(ctx)

	if err := lockPriorityMembers(ctx, tx); err != nil {
		return 0, false, err
	}
	var cursor string
	var done bool
	if err := tx.QueryRow(ctx, fillPriorityMembersCursorQuery).Scan(&cursor, &done); err != nil {
		return 0, false, fmt.Errorf("take the priority_members fill's cursor: %w",
			progressRowGone(ErrPriorityMembersProgressGone, err))
	}
	if done {
		if err := tx.Commit(ctx); err != nil {
			return 0, false, fmt.Errorf("commit an already-finished priority_members fill batch: %w", err)
		}
		return 0, true, nil
	}

	rows, err := tx.Query(ctx, fillPriorityMembersNextKeysQuery, cursor, batchSize)
	if err != nil {
		return 0, false, fmt.Errorf("read the next batch of issues for priority_members: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, false, fmt.Errorf("read the issue keys for priority_members: %w", err)
	}

	finished := len(keys) == 0
	nextCursor := cursor
	if len(keys) > 0 {
		if _, err := tx.Exec(ctx, `select public.priority_members_recompute($1::text[], null, false)`, keys); err != nil {
			return 0, false, fmt.Errorf("recompute priority_members for a batch of %d issues: %w", len(keys), err)
		}
		nextCursor = keys[len(keys)-1]
	}
	if _, err := tx.Exec(ctx, `
		update priority_members_fill
		set cursor = $1,
		    done = $2,
		    completed_at = case when $2 then now() end
	`, nextCursor, finished); err != nil {
		return 0, false, fmt.Errorf("advance the priority_members fill's cursor: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, fmt.Errorf("commit a priority_members fill batch: %w", err)
	}
	return int64(len(keys)), finished, nil
}

// lockPriorityMembers takes the priority_members lock (lockPriorityMembersQuery) in tx, a wait
// that lifts only the session's default statement_timeout and keeps any bound the transaction set
// of its own (ExecLockWait): the priority_members triggers' recompute, at the commit of a writer
// of a source row, and another fill batch hold it through their whole transaction.
func lockPriorityMembers(ctx context.Context, tx pgx.Tx) error {
	if err := ExecLockWait(ctx, tx, lockPriorityMembersQuery); err != nil {
		return fmt.Errorf("take the priority_members lock: %w", err)
	}
	return nil
}
