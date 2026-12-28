package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/poolguard"
)

const issueOrderBatchSize = 500

// IssueOrderFillDone reads the system store's receipt, without reading any issues.
func (s *Store) IssueOrderFillDone(ctx context.Context) (bool, error) {
	var done bool
	err := s.Pool.QueryRow(ctx, `select done from public.issue_order_fill where singleton`).Scan(&done)
	return done, err
}

// FillIssueOrder resumes a leased boot repair. No batch starts until transactions
// old enough to have missed the trigger have ended. Boot retries an unfinished pass.
func (s *Store) FillIssueOrder(ctx context.Context) (int64, error) {
	var ready, done bool
	if err := s.Pool.QueryRow(ctx, `select pg_snapshot_xmin(pg_current_snapshot()) > migration_xid, done
		from public.issue_order_fill where singleton`).Scan(&ready, &done); err != nil {
		return 0, fmt.Errorf("read issue order migration horizon: %w", err)
	}
	if done {
		return 0, nil
	}
	if !ready {
		return 0, errors.New("transactions older than the issue order migration are still open")
	}
	var filled int64
	for {
		n, err := s.fillIssueOrderBatch(ctx)
		if err != nil {
			return filled, fmt.Errorf("fill issue order batch: %w", err)
		}
		if n == 0 {
			return filled, nil
		}
		filled += int64(n)
	}
}

func (s *Store) fillIssueOrderBatch(ctx context.Context) (int, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if err := ExecLockWait(ctx, tx, `select public.priority_members_lock()`); err != nil {
		return 0, fmt.Errorf("serialize with issue priority changes: %w", err)
	}
	if err := ExecLockWait(ctx, tx, `select 1 from public.issue_order_fill where singleton for update`); err != nil {
		return 0, fmt.Errorf("lock the issue order cursor: %w", err)
	}
	var cursor string
	var done bool
	if err := tx.QueryRow(ctx, `select cursor, done from public.issue_order_fill where singleton`).Scan(&cursor, &done); err != nil {
		return 0, err
	}
	if done {
		return 0, nil
	}
	var keys []string
	if err := tx.QueryRow(ctx, `select array(select key from public.issues where key > $1 order by key limit $2)`,
		cursor, issueOrderBatchSize).Scan(&keys); err != nil {
		return 0, err
	}
	if len(keys) > 0 {
		if _, err := tx.Exec(ctx, `select public.issue_order_refresh($1::text[])`, keys); err != nil {
			return 0, err
		}
		cursor = keys[len(keys)-1]
	}
	if _, err := tx.Exec(ctx, `update public.issue_order_fill set cursor=$1, done=$2,
		completed_at=case when $2 then now() end where singleton`, cursor, len(keys) == 0); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(keys), nil
}
