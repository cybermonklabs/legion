package mergebotstore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// RecordRunCause keeps the judgment of one run attempt. A judgment that disagrees with a record of
// the same attempt replaces it: the bot records a cause before it ends the staging, so a pass
// interrupted between the two leaves a record the next pass's judgment must correct, and a record
// that contradicts the staging it belongs to is worse than none. It answers whether it wrote,
// which a repeat of the same judgment does not.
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
  (repo, run, attempt, group_sha, at, verdict, named, tests, cancelled, base_runs, report_job, report_conclusion)
  values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, nullif($11,''), nullif($12,''))
  on conflict (repo, run, attempt) do update set
    group_sha = excluded.group_sha, at = excluded.at, verdict = excluded.verdict,
    named = excluded.named, tests = excluded.tests, cancelled = excluded.cancelled,
    base_runs = excluded.base_runs, report_job = excluded.report_job,
    report_conclusion = excluded.report_conclusion
  where (merge_bot_run_causes.group_sha, merge_bot_run_causes.verdict, merge_bot_run_causes.named,
      merge_bot_run_causes.tests, merge_bot_run_causes.cancelled, merge_bot_run_causes.base_runs,
      merge_bot_run_causes.report_job, merge_bot_run_causes.report_conclusion)
    is distinct from (excluded.group_sha, excluded.verdict, excluded.named, excluded.tests,
      excluded.cancelled, excluded.base_runs, excluded.report_job, excluded.report_conclusion)`,
		c.Repo, c.Run, c.Attempt, c.GroupSHA, c.At, c.Verdict, named, tests, c.Cancelled, base,
		c.ReportJob, c.ReportConclusion)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Store) RunCausesBetween(ctx context.Context, repo string, from, to time.Time) ([]mergebot.RunCause, error) {
	rows, err := s.pool.Query(ctx, `select repo, run, attempt, group_sha, at, verdict, named, tests, cancelled, nullif(base_runs,'[]'::jsonb), coalesce(report_job,''), coalesce(report_conclusion,'')
  from merge_bot_run_causes where repo = $1 and at >= $2 and at < $3 order by at, run, attempt`, repo, from, to)
	if err != nil {
		return nil, err
	}
	causes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.RunCause, error) {
		var c mergebot.RunCause
		err := row.Scan(&c.Repo, &c.Run, &c.Attempt, &c.GroupSHA, &c.At, &c.Verdict, &c.Named, &c.Tests, &c.Cancelled, &c.BaseRuns, &c.ReportJob, &c.ReportConclusion)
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
