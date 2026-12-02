-- name: ReadDeployHistory :many
select repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, created_at, completed_at, conclusion, url, head_branch, event, run_attempt from delivery_runs where repo = $1 and kind = 'deploy' and head_branch = 'main' order by started_at, run_id;
