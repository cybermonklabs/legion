package store

const PullRequestMergedThrough = `exists (
	select 1 from pull_request_heads other
	where lower(other.repo) = lower(h.repo) and other.number <> h.number
		and other.base_ref = h.base_ref
		and other.head_sha = h.merge_commit_sha and h.merge_commit_sha <> '')`

const ProtectedPullRequestMerge = `coalesce(r.default_branch = h.base_ref, false)
	and h.state = 'merged' and h.merge_commit_sha <> '' and not ` + PullRequestMergedThrough
