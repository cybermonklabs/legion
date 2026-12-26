package delivery

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

func oweWindowTaskReadiness(ctx context.Context, tx pgx.Tx, repo string, number int, head string) error {
	// Keep the basis after publishing so that sweeping the same observation does not wake the issue again.
	_, err := tx.Exec(ctx, `
		with current_pull as (
			select head_sha, issue_key, attribution_complete from pull_request_heads
			where lower(repo) = $1 and number = $2
			order by event_at desc nulls last, checked_at desc nulls last, repo collate "C" limit 1
		), owed as (
			insert into workflow_task_github_readiness_owed as held (issue_key, repository, number, head, basis, pending)
			select i.key, $1, $2, $3, jsonb_build_array(w.github_readiness->>'base_ref', w.github_readiness->>'base',
				w.github_readiness->>'review', w.github_readiness->>'conflict', w.github_readiness->>'non_candidate'), true
			from current_pull h
			join pull_request_window_facts w on w.repo = $1 and w.number = $2
			left join workflow_task_pull_requests b on b.repo = $1 and b.number = $2
			join issues i on i.key = coalesce(b.issue_key, case when h.attribution_complete then h.issue_key end)
			where h.head_sha = $3 and coalesce(w.github_readiness->>'head', $3) = $3
			  and i.closed_at is null and exists (select from workflow_task_slots s where s.issue_key = i.key)
			on conflict (issue_key, repository, number) do update
			set head = excluded.head, basis = excluded.basis, pending = true
			where (held.head, held.basis) is distinct from (excluded.head, excluded.basis)
			returning issue_key
		)
		select check_states_owe(issue_key) from owed`, repo, number, head)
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
