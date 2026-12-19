package mergebotstore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RecordRunCause inserts a failed run attempt once; a repeated record keeps the first cause. The
// insert waits for no other transaction's uncommitted insert of the same attempt: it is a try, and
// such an insert is waited for in transactions that always roll back (store.TryWrite), so the
// first cause to commit stays.
func (s *Store) RecordRunCause(ctx context.Context, c mergebot.RunCause) (bool, error) {
	named, tests := c.Named, c.Tests
	if named == nil {
		named = []int{}
	}
	if tests == nil {
		tests = []string{}
	}
	var inserted bool
	err := s.pool.RunHolding(ctx, pgx.TxOptions{}, nil, func(tx pgx.Tx) error {
		tag, err := store.TryWrite(ctx, tx, `insert into merge_bot_run_causes
  (repo, run, attempt, group_sha, at, verdict, named, tests, cancelled)
  values ($1, $2, $3, $4, $5, $6, $7, $8, $9)
  on conflict (repo, run, attempt) do nothing`,
			c.Repo, c.Run, c.Attempt, c.GroupSHA, c.At, c.Verdict, named, tests, c.Cancelled)
		inserted = tag.RowsAffected() == 1
		return err
	})
	return inserted && err == nil, err
}

// RunCausesBetween reads repo's failed attempts ending in [from, to), oldest first.
func (s *Store) RunCausesBetween(ctx context.Context, repo string, from, to time.Time) ([]mergebot.RunCause, error) {
	rows, err := s.pool.Query(ctx, `select repo, run, attempt, group_sha, at, verdict, named, tests, cancelled
  from merge_bot_run_causes where repo = $1 and at >= $2 and at < $3 order by at, run, attempt`, repo, from, to)
	if err != nil {
		return nil, err
	}
	causes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.RunCause, error) {
		var c mergebot.RunCause
		err := row.Scan(&c.Repo, &c.Run, &c.Attempt, &c.GroupSHA, &c.At, &c.Verdict, &c.Named, &c.Tests, &c.Cancelled)
		c.At = c.At.UTC()
		return c, err
	})
	if err != nil {
		return nil, err
	}
	if causes == nil {
		causes = []mergebot.RunCause{}
	}
	return causes, nil
}
