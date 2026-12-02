-- name: CountUnfetchablePullRequests :one
select count(*) from delivery_pull_requests where unfetchable_at is not null;

-- name: GetSettings :one
select deploy_repo, deploy_workflow_path, production_job_names, production_apply_step_name, pr_checks_workflow_path, population_authors, excluded_repos, staging_e2e_job_name, staging_apply_job_name, pr_checks_rollup_job_name, last_event_at, last_reconcile_at, last_error, updated_by, updated_at from delivery_settings where singleton;

-- name: ListPartialPullRequests :many
select repo, number, title, url, author, created_at, merged_at, first_commit_at, merge_commit_sha, additions, deletions, rework, issue_key, sessions, partial, unfetchable_at, unfetchable_reason, updated_at, attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys
		from delivery_pull_requests
		where partial and unfetchable_at is null
		order by repo, number;

-- name: ListPullRequestsInWindow :many
select repo, number, title, url, author, created_at, merged_at, first_commit_at, merge_commit_sha, additions, deletions, rework, issue_key, sessions, partial, unfetchable_at, unfetchable_reason, updated_at, attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys
		from delivery_pull_requests
		where merged_at >= $1 and merged_at < $2
		order by merged_at, (repo || '#' || number) collate "C"
		limit $3;

-- name: ListRunJobs :many
select repo, run_id, name, started_at, completed_at, conclusion, apply_step, apply_step_conclusion from delivery_run_jobs where repo = $1 and run_id = $2;

-- name: ListUnreadAttributionPullRequests :many
select repo, number, title, url, author, created_at, merged_at, first_commit_at, merge_commit_sha, additions, deletions, rework, issue_key, sessions, partial, unfetchable_at, unfetchable_reason, updated_at, attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys
		from delivery_pull_requests
		where (attribution_title_keys is null or attribution_body_trailer_keys is null or attribution_inputs_stale) and not partial and unfetchable_at is null
		order by merged_at desc nulls last, repo, number
		limit $1;

-- name: PutSettings :one
with cleared as (delete from delivery_reconcile_progress)
		insert into delivery_settings (
			singleton, deploy_repo, deploy_workflow_path, production_job_names, production_apply_step_name,
			pr_checks_workflow_path, population_authors, excluded_repos,
			staging_e2e_job_name, staging_apply_job_name, pr_checks_rollup_job_name, updated_by
		)
		values (true, $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		on conflict (singleton) do update set
			deploy_repo = excluded.deploy_repo,
			deploy_workflow_path = excluded.deploy_workflow_path,
			production_job_names = excluded.production_job_names,
			production_apply_step_name = excluded.production_apply_step_name,
			pr_checks_workflow_path = excluded.pr_checks_workflow_path,
			population_authors = excluded.population_authors,
			excluded_repos = excluded.excluded_repos,
			staging_e2e_job_name = excluded.staging_e2e_job_name,
			staging_apply_job_name = excluded.staging_apply_job_name,
			pr_checks_rollup_job_name = excluded.pr_checks_rollup_job_name,
			last_event_at = null,
			last_reconcile_at = null,
			last_error = null,
			updated_by = excluded.updated_by,
			updated_at = now()
		returning deploy_repo, deploy_workflow_path, production_job_names, production_apply_step_name, pr_checks_workflow_path, population_authors, excluded_repos, staging_e2e_job_name, staging_apply_job_name, pr_checks_rollup_job_name, last_event_at, last_reconcile_at, last_error, updated_by, updated_at;

-- name: ReconcileProgressThrough :one
select through from delivery_reconcile_progress where step = $1 and scope = $2;

-- name: RunJobsUnfetchable :one
select jobs_unfetchable_at from delivery_runs where repo = $1 and run_id = $2;

-- name: RunTracked :one
select exists(select 1 from delivery_runs where repo = $1 and run_id = $2);

-- name: ListDeployRunsOnMain :many
select repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, created_at, completed_at, conclusion, url, head_branch, event, run_attempt from delivery_runs where repo = $1 and kind = 'deploy' and head_branch = 'main' order by started_at, run_id;

-- name: ListPullRequestsMergedBefore :many
select repo, number, title, url, author, created_at, merged_at, first_commit_at, merge_commit_sha, additions, deletions, rework, issue_key, sessions, partial, unfetchable_at, unfetchable_reason, updated_at, attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys
		from delivery_pull_requests
		where merged_at < $1
		order by merged_at, (repo || '#' || number) collate "C";

-- name: ListRepoPullRequestsInWindow :many
select repo, number, title, url, author, created_at, merged_at, first_commit_at, merge_commit_sha, additions, deletions, rework, issue_key, sessions, partial, unfetchable_at, unfetchable_reason, updated_at, attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys
		from delivery_pull_requests
		where repo = $1 and merged_at >= $2 and merged_at < $3
		order by merged_at, (repo || '#' || number) collate "C"
		limit $4;

-- name: ListRunsStartedIn :many
select repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, created_at, completed_at, conclusion, url, head_branch, event, run_attempt
		from delivery_runs
		where repo = $1 and kind = $2 and started_at >= $3 and started_at < $4
			and ($5 = '' or head_branch = $5) and ($6 = '' or event = $6)
		order by started_at, run_id
		limit $7;

-- name: ReadBackfillProgress :one
select through, began_at from delivery_reconcile_progress
		where step = $1 and scope = $2 and began_at is not null;
