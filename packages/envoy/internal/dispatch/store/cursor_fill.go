package store

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/poolguard"
)

type CursorFill struct {
	name, table, article                                           string
	gone                                                           error
	doneField                                                      func(PriorityFillStates) *bool
	recompute                                                      string
	last                                                           string
	beganLine, waitingLine, fillingLine, finishedLine, nothingLine string
	batchSize                                                      int
	progressEvery                                                  time.Duration
}

const cursorFillProgressEvery = 30 * time.Second

const cursorFillXidPoll = 50 * time.Millisecond

const lockPriorityMembersQuery = `select public.priority_members_lock()`

const fillNextKeysQuery = `
	select key
	from issues
	where key > $1
	order by key
	limit $2`

func (f *CursorFill) Name() string { return f.name }

func (f *CursorFill) Table() string { return f.table }

func (f *CursorFill) Gone() error { return f.gone }

func (f *CursorFill) cursorQuery() string {
	return `select cursor, done from ` + f.table + ` for update`
}

func (f *CursorFill) Done(ctx context.Context, s *Store) (bool, error) {
	state, err := s.PriorityFillsDone(ctx)
	if err != nil {
		return false, fmt.Errorf("read whether the %s fill is finished: %w", f.name, progressRowGone(f.gone, err))
	}
	done := f.doneField(state)
	if done == nil {
		return false, fmt.Errorf("read whether the %s fill is finished: %w", f.name, progressRowGone(f.gone, pgx.ErrNoRows))
	}
	return *done, nil
}

func (f *CursorFill) Run(ctx context.Context, s *Store) (int64, error) {
	if size := s.CursorFillBatchSize; size > 0 && size < f.batchSize {
		tuned := *f
		tuned.batchSize = size
		f = &tuned
	}
	return f.runWithPoll(ctx, s, clock.Real())
}

func (f *CursorFill) runWithPoll(ctx context.Context, s *Store, poll clock.Clock) (int64, error) {
	fromKey, alreadyDone, err := f.waitForMigrationXid(ctx, s, poll)
	if err != nil {
		return 0, err
	}
	if alreadyDone {
		slog.Info(f.nothingLine)
		return 0, nil
	}

	started := time.Now()
	slog.Info(f.beganLine, "from_key", fromKey, "batch", f.batchSize)
	var processed, batches int64
	said := started
	for {
		rows, finished, err := f.batch(ctx, s)
		if err != nil {
			return processed, err
		}
		processed += rows
		batches++
		if finished {
			slog.Info(f.finishedLine, "issues", processed, "batches", batches, "duration", time.Since(started))
			return processed, nil
		}
		if now := time.Now(); now.Sub(said) >= f.progressEvery {
			said = now
			slog.Info(f.fillingLine, "issues", processed, "batches", batches, "elapsed", now.Sub(started))
		}
	}
}

func (f *CursorFill) waitForMigrationXid(ctx context.Context, s *Store, poll clock.Clock) (cursor string, alreadyDone bool, err error) {
	loggedWait := false
	for {
		var past, done bool
		if err := s.Pool.QueryRow(ctx, `
			select cursor, pg_snapshot_xmin(pg_current_snapshot()) > migration_xid, done
			from `+f.table+`
		`).Scan(&cursor, &past, &done); err != nil {
			return "", false, fmt.Errorf("check whether transactions older than the %s migration have ended: %w",
				f.name, progressRowGone(f.gone, err))
		}
		if done {
			return cursor, true, nil
		}
		if past {
			return cursor, false, nil
		}
		if !loggedWait {
			loggedWait = true
			slog.Info(f.waitingLine)
		}
		if err := poll.Sleep(ctx, cursorFillXidPoll); err != nil {
			return "", false, err
		}
	}
}

func (f *CursorFill) batch(ctx context.Context, s *Store) (int64, bool, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("begin %s %s fill batch: %w", f.article, f.name, err)
	}
	defer tx.Rollback(ctx)

	if err := lockPriorityMembers(ctx, tx); err != nil {
		return 0, false, err
	}
	var cursor string
	var done bool
	if err := tx.QueryRow(ctx, f.cursorQuery()).Scan(&cursor, &done); err != nil {
		return 0, false, fmt.Errorf("take the %s fill's cursor: %w", f.name, progressRowGone(f.gone, err))
	}
	if done {
		if err := tx.Commit(ctx); err != nil {
			return 0, false, fmt.Errorf("commit an already-finished %s fill batch: %w", f.name, err)
		}
		return 0, true, nil
	}

	rows, err := tx.Query(ctx, fillNextKeysQuery, cursor, f.batchSize)
	if err != nil {
		return 0, false, fmt.Errorf("read the next batch of issues for %s: %w", f.name, err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, false, fmt.Errorf("read the issue keys for %s: %w", f.name, err)
	}

	finished := len(keys) == 0
	nextCursor := cursor
	if len(keys) > 0 {
		if _, err := tx.Exec(ctx, f.recompute, keys); err != nil {
			return 0, false, fmt.Errorf("recompute %s for a batch of %d issues: %w", f.name, len(keys), err)
		}
		nextCursor = keys[len(keys)-1]
	}
	if finished && f.last != "" {
		if _, err := tx.Exec(ctx, f.last); err != nil {
			return 0, false, fmt.Errorf("run the last statement of the %s fill: %w", f.name, err)
		}
	}
	if _, err := tx.Exec(ctx, `
		update `+f.table+`
		set cursor = $1,
		    done = $2,
		    completed_at = case when $2 then now() end
	`, nextCursor, finished); err != nil {
		return 0, false, fmt.Errorf("advance the %s fill's cursor: %w", f.name, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, fmt.Errorf("commit %s %s fill batch: %w", f.article, f.name, err)
	}
	return int64(len(keys)), finished, nil
}

func lockPriorityMembers(ctx context.Context, tx pgx.Tx) error {
	if err := ExecLockWait(ctx, tx, lockPriorityMembersQuery); err != nil {
		return fmt.Errorf("take the priority_members lock: %w", err)
	}
	return nil
}
