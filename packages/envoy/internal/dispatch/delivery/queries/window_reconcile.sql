-- name: HeadRow :one
select exists (select 1 from pull_request_heads where lower(repo) = lower($1) and number = $2 and state = 'open');

-- name: MarkUnread :one
select updated_at < $3 from pull_request_window_facts where repo = $1 and number = $2 for update;

-- name: Repository :one
select base_sha from merge_window_repositories where repo = $1;

-- name: WindowClock :one
select clock_timestamp();

-- name: WritePull :one
select updated_at < $3 from pull_request_window_facts where repo = $1 and number = $2 for update;
