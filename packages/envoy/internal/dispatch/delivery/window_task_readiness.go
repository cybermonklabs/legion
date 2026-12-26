package delivery

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

func oweWindowTaskReadiness(ctx context.Context, tx pgx.Tx, repo string, number int, base string) error {
	_, err := tx.Exec(ctx, `
		with owed as (
			insert into workflow_task_github_readiness_owed as held (issue_key, repository, number, head, basis, pending)
			select i.key, w.repo, w.number, h.head_sha, jsonb_build_array(w.github_readiness->>'base_ref',
				w.github_readiness->>'base', w.github_readiness->>'review', w.github_readiness->>'conflict',
				w.github_readiness->>'non_candidate', w.github_readiness#>'{rules,reviews}',
				w.github_readiness#>'{rules,checks,Read}', w.github_readiness#>'{rules,ref}',
				case when r.default_branch = h.base_ref then r.base_sha else btip.sha end), true
			from pull_request_window_facts w
			cross join lateral (
				select head_sha, base_ref, issue_key, attribution_complete from pull_request_heads
				where lower(repo) = w.repo and number = w.number
				order by event_at desc nulls last, checked_at desc nulls last, repo collate "C" limit 1
			) h
			left join merge_window_repositories r on r.repo = w.repo
			left join workflow_task_readiness_base_tips btip on btip.repo = w.repo and btip.base_ref = h.base_ref
			left join workflow_task_pull_requests b on b.repo = w.repo and b.number = w.number
			join issues i on i.key = coalesce(b.issue_key, case when h.attribution_complete then h.issue_key end)
			where w.repo = $1 and ($2 = 0 or w.number = $2) and ($3 = '' or h.base_ref = $3)
			  and w.github_readiness->>'head' = h.head_sha and w.github_readiness->>'base_ref' = h.base_ref
			  and i.closed_at is null and exists (select from workflow_task_slots s where s.issue_key = i.key)
			on conflict (issue_key, repository, number) do update
			set head = excluded.head, basis = excluded.basis, pending = true
			where (held.head, held.basis) is distinct from (excluded.head, excluded.basis)
			returning issue_key
		)
		select check_states_owe(issue_key) from owed`, repo, number, base)
	return err
}

func recordWindowTaskBase(ctx context.Context, tx pgx.Tx, repo, base, sha string, at time.Time) (bool, error) {
	var moved bool
	err := tx.QueryRow(ctx, `
		with tip as (
			insert into workflow_task_readiness_base_tips as held (repo, base_ref, sha, observed_at)
			values ($1, $2, $3, $4)
			on conflict (repo, base_ref) do update
			set sha = excluded.sha, observed_at = excluded.observed_at
			where held.observed_at < excluded.observed_at
			returning old.sha is distinct from new.sha as moved
		)
		select exists(select from tip where moved)`, repo, base, sha, at).Scan(&moved)
	return moved, err
}

func advanceWindowTaskBase(ctx context.Context, tx pgx.Tx, repo, base, before, after string, at *time.Time) error {
	_, err := tx.Exec(ctx, `
		update workflow_task_readiness_base_tips
		set sha = case when sha = $3 then $4 end, observed_at = clock_timestamp()
		where repo = $1 and base_ref = $2 and sha is distinct from $4
		  and (sha = $3 or $5::timestamptz is null or observed_at <= $5)`, repo, base, before, after, at)
	return err
}

// TakeWindowTaskReadinessWakes ties each typed wake to the settlement transaction that reads the observation.
func TakeWindowTaskReadinessWakes(ctx context.Context, tx pgx.Tx, issue string) ([]report.TaskGitHubReadinessWake, error) {
	rows, err := tx.Query(ctx, `
		update workflow_task_github_readiness_owed set pending = false
		where issue_key = $1 and pending returning repository, number, head`, issue)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[report.TaskGitHubReadinessWake])
}
