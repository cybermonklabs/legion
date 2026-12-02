-- name: ReadBranchCommit :one
select on_branch, checked_at from branch_commits
		where repo = lower($1) and branch = $2 and sha = $3;
