package delivery

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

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

// RecordTaskBaseTip records sha as the head of base, a branch of repo (lower case), that a read
// of GitHub which started at at answered, unless a read that started later recorded one first. For
// windowBaseLag after the branch moved GitHub can still answer the head before it, so until then the
// answer counts only if it is the head of that move. Where no push reaches Dispatch, outside the merge
// window and the watch list, each answer counts. It reports whether the recorded head is new or moved.
func RecordTaskBaseTip(ctx context.Context, tx pgx.Tx, repo, base, sha string, at time.Time) (bool, error) {
	return recordBaseTip(ctx, tx, repo, base, sha, "", false, at)
}

const pushesReach = `exists (select from merge_window_repositories w where w.repo = $1)
	or exists (select from workflow_task_readiness_repositories watched where watched.repo = $1)`

func recordBaseTip(ctx context.Context, tx pgx.Tx, repo, base, sha, aheadOf string, wentBack bool, at time.Time) (bool, error) {
	var added, changed bool
	batch := &pgx.Batch{}
	batch.Queue(`
		insert into workflow_task_readiness_base_tips (repo, base_ref, sha, observed_at, pushed_sha, pushed_at)
		values ($1, $2, $3, $4, $3, $4)
		on conflict (repo, base_ref) do nothing`, repo, base, sha, at).Exec(func(tag pgconn.CommandTag) error {
		added = tag.RowsAffected() == 1
		return nil
	})
	batch.Queue(`
		with before as (
			select sha, observed_at, pushed_sha, pushed_at,
				coalesce(pushed_at <= $4::timestamptz - $6::interval, true) or coalesce(pushed_sha in ($3, nullif($5, '')), false) or not (`+pushesReach+`) as counts
			from workflow_task_readiness_base_tips
			where repo = $1 and base_ref = $2
			for no key update
		), tip as (
			update workflow_task_readiness_base_tips held set sha = case when before.counts then $3 end, observed_at = $4,
				pushed_sha = case when not before.counts or $7 then null
					when $3 in (before.sha, before.pushed_sha) then case when before.pushed_at > $4::timestamptz - $6::interval then before.pushed_sha end
					else $3 end,
				pushed_at = case when before.counts and $3 in (before.sha, before.pushed_sha) then greatest(before.pushed_at, $4::timestamptz - $6::interval) else $4::timestamptz end
			from before where held.repo = $1 and held.base_ref = $2 and before.observed_at < $4
				and (before.counts or before.sha = nullif($5, ''))
			returning before.sha is distinct from held.sha as moved
		)
		select exists(select from tip where moved)`, repo, base, sha, at, aheadOf, windowBaseLag, wentBack).QueryRow(func(row pgx.Row) error { return row.Scan(&changed) })
	err := tx.SendBatch(ctx, batch).Close()
	return added || changed, err
}

// OweOpenTaskPullIssues owes the check states of each issue other than except (none where it is
// "") with an open pull request on base, a branch of repo, and a stored task input, where the merge
// window does not read repo: a carry of theirs at a head of base that Dispatch recorded earlier no
// longer counts, so their settle must read base again. Inside the window, the trigger
// check_states_owe_merge_basis of the two tables that hold the default branch and its newest commit
// does this.
func OweOpenTaskPullIssues(ctx context.Context, tx pgx.Tx, repo, base, except string) error {
	_, err := tx.Exec(ctx, `select check_states_owe(owed.issue_key) from (
		select distinct h.issue_key from pull_request_heads h
		where lower(h.repo) = lower($1::text) and h.state = 'open' and h.attribution_complete and h.base_ref = $2::text
		  and h.issue_key is distinct from nullif($3::text, '')
		  and exists (select from workflow_task_attempt_inputs i where i.issue_key = h.issue_key)
		  and not exists (select from merge_window_repositories r where r.repo = lower($1::text))
	) owed`, repo, base, except)
	return err
}

func advanceWindowTaskBase(ctx context.Context, tx pgx.Tx, repo, base, before, after string, at *time.Time, rewritten bool) error {
	_, err := tx.Exec(ctx, `
		insert into workflow_task_readiness_base_tips as held (repo, base_ref, sha, observed_at, pushed_sha, pushed_at)
		select $1, $2, nullif($4, ''), clock_timestamp(), case when not $6 then nullif($4, '') end, least($5, clock_timestamp())
		where `+pushesReach+`
		on conflict (repo, base_ref) do update
		set sha = case when held.sha = excluded.sha or held.sha = $3 and (held.pushed_sha = '' or held.pushed_sha = $3 and excluded.pushed_at >= date_trunc('second', held.pushed_at)
				or excluded.pushed_at > coalesce(held.pushed_at, held.observed_at - interval '1 minute')) then excluded.sha end,
			observed_at = excluded.observed_at,
			pushed_sha = case when held.sha = excluded.sha or held.sha = $3 and (held.pushed_sha = '' or held.pushed_sha = $3 and excluded.pushed_at >= date_trunc('second', held.pushed_at))
				or excluded.pushed_at > coalesce(held.pushed_at, held.observed_at - interval '1 minute') then excluded.pushed_sha when held.pushed_sha is null then '' end,
			pushed_at = greatest(excluded.pushed_at, held.pushed_at)
		where case
			when coalesce(held.sha, held.pushed_sha) = excluded.sha then excluded.pushed_at > coalesce(held.pushed_at, held.observed_at - interval '1 minute') or $6 and held.pushed_sha in ('', excluded.sha)
			when held.sha = $3 or held.pushed_sha = '' then true
			else excluded.pushed_at >= date_trunc('second', coalesce(held.pushed_at, held.observed_at - interval '1 minute')) end`, repo, base, before, after, at, rewritten)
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
