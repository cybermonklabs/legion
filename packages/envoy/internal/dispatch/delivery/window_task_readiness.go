package delivery

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ConfigureTaskReadinessRepositories records the exact repositories the readiness reader watches.
func ConfigureTaskReadinessRepositories(ctx context.Context, pool *store.Pool, repos []string) error {
	_, err := pool.Exec(ctx, `
		with wanted as (
			select distinct lower(repo) as repo from unnest($1::text[]) repo
		), removed as (
			delete from workflow_task_readiness_repositories r where not exists (select from wanted w where w.repo = r.repo)
		)
		insert into workflow_task_readiness_repositories (repo)
		select repo from wanted on conflict do nothing`, repos)
	return err
}

func oweWindowTaskReadiness(ctx context.Context, tx pgx.Tx, repo string, number int, base string) error {
	_, err := tx.Exec(ctx, `select owe_workflow_task_readiness($1, $2, $3)`, repo, number, base)
	return err
}

const windowReadinessPushHeld = windowReadinessPushDelay + windowReadinessRetry

func recordWindowTaskBase(ctx context.Context, tx pgx.Tx, repo, base, sha string, at time.Time) (moved, believed bool, err error) {
	err = tx.QueryRow(ctx, `
		with held as materialized (
			select sha, pushed_at from workflow_task_readiness_base_tips
			where repo = $1 and base_ref = $2 for update
		), belief as materialized (
			select not exists (select from held
				where pushed_at > $4::timestamptz - $5::interval and sha is distinct from $3) as believed
		), tip as (
			insert into workflow_task_readiness_base_tips as stored (repo, base_ref, sha, observed_at)
			select $1, $2, $3, $4 from belief where believed
			on conflict (repo, base_ref) do update
			set sha = excluded.sha, observed_at = excluded.observed_at,
				pushed_at = case when stored.sha = excluded.sha then stored.pushed_at end
			where stored.observed_at < excluded.observed_at and (stored.pushed_at is null
				or stored.sha is not distinct from excluded.sha or stored.pushed_at <= excluded.observed_at - $5::interval)
			returning old.sha is distinct from new.sha as moved
		)
		select exists(select from tip where moved), (select believed from belief)`,
		repo, base, sha, at, windowReadinessPushHeld).Scan(&moved, &believed)
	return moved, believed, err
}

func advanceWindowTaskBase(ctx context.Context, tx pgx.Tx, repo, base, before, after string, at *time.Time) (priorSHA *string, priorAt *time.Time, err error) {
	err = tx.QueryRow(ctx, `
		with prior as materialized (
			select sha, observed_at from workflow_task_readiness_base_tips
			where repo = $1 and base_ref = $2 for update
		), advanced as (
			insert into workflow_task_readiness_base_tips as held (repo, base_ref, sha, observed_at, pushed_at)
			select $1, $2, nullif($4, ''), clock_timestamp(), case when $4 <> '' then clock_timestamp() end
			where exists (select from workflow_task_readiness_repositories watched where watched.repo = $1)
			on conflict (repo, base_ref) do update
			set sha = excluded.sha, observed_at = excluded.observed_at, pushed_at = excluded.pushed_at
			where case when held.sha is not distinct from excluded.sha then held.sha is not null
					and (held.pushed_at is null or $5::timestamptz > held.pushed_at)
				else held.sha = $3 or $5::timestamptz is null or held.observed_at <= $5 end
		)
		select (select sha from prior), (select case when isfinite(observed_at) then observed_at end from prior)`,
		repo, base, before, after, at).Scan(&priorSHA, &priorAt)
	return priorSHA, priorAt, err
}

// TakeWindowTaskReadinessWakes ties each typed wake to the settlement transaction that reads the observation.
func TakeWindowTaskReadinessWakes(ctx context.Context, tx pgx.Tx, issue string) ([]report.TaskGitHubReadinessWake, error) {
	rows, err := tx.Query(ctx, `
		with taking as (
			select repository, number from workflow_task_github_readiness_owed
			where issue_key = $1 and pending order by repository, number for update skip locked
		)
		update workflow_task_github_readiness_owed held set pending = false
		from taking where held.issue_key = $1 and held.repository = taking.repository and held.number = taking.number
		returning held.repository, held.number, held.head`, issue)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[report.TaskGitHubReadinessWake])
}
