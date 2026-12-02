-- name: ListStalePullRequestHeadsUnchecked :many
select repo, number from pull_request_heads
		where (state = 'open' and checked_at is null)
		   or (state = 'merged' and checked_at is null)
		order by repo, number
		limit $1;

-- name: ListStalePullRequestHeadsRejudge :many
select repo, number from pull_request_heads
		where (state = 'open' and attribution_rule < $1 and checked_at is not null)
		   or (state = 'merged' and attribution_rule < $1 and checked_at is not null)
		order by state <> 'open', checked_at, repo, number
		limit $2;

-- name: HeadIssueBefore :one
select issue_key from pull_request_heads where repo = $1 and number = $2 for no key update;
