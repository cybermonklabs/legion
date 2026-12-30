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

// recordWindowTaskBase stores a branch tip that a readiness read observed. On a branch other than
// the default branch it keeps the tip of a recent push while a read reports another commit. When a
// recent push left the tip unknown, only a read that may settle it (settleUnknown: a census, or any
// read of the default branch) fills it in, and it reports the fill as unsettled because GitHub's
// answer can still be stale. Another read keeps its evidence and leaves the tip unknown for the census
// that the push owes.
func recordWindowTaskBase(ctx context.Context, tx pgx.Tx, repo, base, sha string, at time.Time, protectRecentPush, settleUnknown bool) (moved, current, unsettled bool, err error) {
	err = tx.QueryRow(ctx, `
		with tip as (
			insert into workflow_task_readiness_base_tips as held (repo, base_ref, sha, observed_at)
			values ($1, $2, $3, $4)
			on conflict (repo, base_ref) do update
			set sha = excluded.sha, observed_at = excluded.observed_at,
				pushed_at = case when held.sha = excluded.sha then held.pushed_at end
			where held.observed_at < excluded.observed_at
				and (not $5::bool or held.sha is null or held.sha = excluded.sha
					or held.pushed_at is null or held.pushed_at <= excluded.observed_at - $6::interval)
				and ($7::bool or held.sha is not null
					or held.pushed_at is null or held.pushed_at <= excluded.observed_at - $6::interval)
			returning old.sha is distinct from new.sha as moved,
				coalesce(old.sha is null and old.pushed_at > new.observed_at - $6::interval, false) as unsettled
		)
		select exists(select from tip where moved),
			not $5::bool or exists(select from tip) or exists(
				select from workflow_task_readiness_base_tips where repo = $1 and base_ref = $2
					and (sha = $3 or not $7::bool and sha is null and observed_at < $4)),
			exists(select from tip where unsettled)`,
		repo, base, sha, at, protectRecentPush, windowReadinessPushDelay+windowReadinessRetry, settleUnknown).Scan(&moved, &current, &unsettled)
	return moved, current, unsettled, err
}

func advanceWindowTaskBase(ctx context.Context, tx pgx.Tx, repo, base, before, after string, at *time.Time) error {
	_, err := tx.Exec(ctx, `
		insert into workflow_task_readiness_base_tips as held (repo, base_ref, sha, observed_at, pushed_at)
		select $1, $2, nullif($4, ''), clock_timestamp(), case when $4 <> '' then clock_timestamp() end
		where exists (select from workflow_task_readiness_repositories watched where watched.repo = $1)
		on conflict (repo, base_ref) do update
		set sha = case when held.sha = $3 or held.sha = excluded.sha then excluded.sha end,
			observed_at = excluded.observed_at,
			pushed_at = excluded.pushed_at
		where case when held.sha is not distinct from excluded.sha then held.sha is not null and held.pushed_at is null
			else held.sha = $3 or $5::timestamptz is null or held.observed_at <= $5 end`, repo, base, before, after, at)
	return err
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
