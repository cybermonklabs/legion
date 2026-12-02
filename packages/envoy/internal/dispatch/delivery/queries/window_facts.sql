-- name: ReadWindowRepository :one
select repo, default_branch, base_sha, required_checks, read_at
		from merge_window_repositories where repo = $1;

-- name: ReadWindowMergeGroups :many
select head_sha from merge_window_merge_groups
		where repo = $1 and destroyed_at is null order by head_sha;

-- name: ReadWindowPullRequestsHeads :many
select h.repo, h.number, h.head_sha, h.head_ref, h.base_ref, h.state, h.issue_key, h.attribution_source, h.title, h.url,
			h.checked_at, f.head_sha, f.draft, coalesce(f.queued, false),
			f.queue_request is not null or coalesce(f.queued and f.queue_head <> h.head_sha, false),
			coalesce(f.stack_head, ''), coalesce(f.stack_base, ''), f.stack_number, f.stack_base_ref, f.unread, f.cross_repository,
			c.head_sha, c.failed_checks, coalesce(c.unread, true)
		from pull_request_heads h
		left join pull_request_window_facts f on f.repo = $1 and f.number = h.number
		left join pull_request_window_checks c on c.repo = $1 and c.number = h.number and c.head_sha = h.head_sha
		where lower(h.repo) = lower($1) and h.state = 'open' order by h.number;

-- name: ReadWindowPullRequestsReviews :many
select r.number, r.reviewer, r.review_id, r.state, r.commit_sha, r.submitted_at
		from pull_request_reviews r join pull_request_heads h on lower(h.repo) = lower(r.repo) and h.number = r.number
		where r.repo = $1 and h.state = 'open' and (r.state <> 'APPROVED' or r.write_access)
		order by r.number, r.reviewer;
