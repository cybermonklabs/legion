package store

const pullRequestMergeTargets = `from pull_request_heads other
	where lower(other.repo) = lower(h.repo) and other.number <> h.number
		and other.base_ref = h.base_ref
		and other.head_sha = h.merge_commit_sha and h.merge_commit_sha <> ''`

const PullRequestMergedThrough = `exists (select 1 ` + pullRequestMergeTargets + `)`

const PullRequestMergeTargetJoin = `left join lateral (
	select other.repo, other.number, other.issue_key, other.merged_at, other.attribution_rule,
		case when other.state = 'merged' and other.merge_commit_sha <> '' and not (
			select ` + PullRequestMergedThrough + `
			from (select other.repo, other.number, other.base_ref, other.merge_commit_sha) h
		) then other.merge_commit_sha else '' end as delivered_merge
	` + pullRequestMergeTargets + `
	order by other.number, other.repo limit 1
) j on h.state = 'merged'`

const ProtectedPullRequestMerge = `coalesce(r.default_branch = h.base_ref, false)
	and h.state = 'merged' and h.merge_commit_sha <> '' and not ` + PullRequestMergedThrough
