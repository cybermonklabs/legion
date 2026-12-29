package mergebotstore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// RecordRunCause keeps the judgment of one run attempt. A record that explains nothing, verdict
// unknown, gives way to a judgment that explains something: the bot records a cause before it ends
// the staging, so a pass interrupted between the two leaves a record the next pass must correct,
// and a record reading unknown beside a staging that landed is worse than none. A record that
// already names a cause stands, so a later replay with less evidence cannot erase it. The row's
// time stays as first recorded, which keeps the attempt in the window it was judged in. It answers
// whether it wrote.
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
    group_sha = excluded.group_sha, verdict = excluded.verdict, named = excluded.named,
    tests = excluded.tests, cancelled = excluded.cancelled, base_runs = excluded.base_runs,
    report_job = excluded.report_job, report_conclusion = excluded.report_conclusion
  where merge_bot_run_causes.verdict = 'unknown' and excluded.verdict <> 'unknown'`,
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
