-- name: CommitHolds :one
select holds from commit_holds where repo = lower($1) and commit_sha = $2 and merge_sha = $3;
