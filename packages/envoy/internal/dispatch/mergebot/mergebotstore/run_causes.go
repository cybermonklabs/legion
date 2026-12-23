package mergebotstore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// RecordRunCause inserts a failed run attempt once; a repeated record keeps the first cause.
func (s *Store) RecordRunCause(ctx context.Context, c mergebot.RunCause) (bool, error) {
	named, tests := c.Named, c.Tests
	if named == nil {
		named = []int{}
	}
	if tests == nil {
		tests = []string{}
	}
	base := c.BaseRuns
	if base == nil {
		base = []mergebot.BaseRun{}
	}
	tag, err := s.pool.Exec(ctx, `insert into merge_bot_run_causes
  (repo, run, attempt, group_sha, at, verdict, named, tests, cancelled, base_runs)
  values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
  on conflict (repo, run, attempt) do nothing`,
		c.Repo, c.Run, c.Attempt, c.GroupSHA, c.At, c.Verdict, named, tests, c.Cancelled, base)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// RunCausesBetween reads repo's failed attempts ending in [from, to), oldest first.
func (s *Store) RunCausesBetween(ctx context.Context, repo string, from, to time.Time) ([]mergebot.RunCause, error) {
	rows, err := s.pool.Query(ctx, `select repo, run, attempt, group_sha, at, verdict, named, tests, cancelled, nullif(base_runs,'[]'::jsonb)
  from merge_bot_run_causes where repo = $1 and at >= $2 and at < $3 order by at, run, attempt`, repo, from, to)
	if err != nil {
		return nil, err
	}
	causes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.RunCause, error) {
		var c mergebot.RunCause
		err := row.Scan(&c.Repo, &c.Run, &c.Attempt, &c.GroupSHA, &c.At, &c.Verdict, &c.Named, &c.Tests, &c.Cancelled, &c.BaseRuns)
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
