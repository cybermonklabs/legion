package store

const pullRequestMergeTargets = `from pull_request_heads other
	where lower(other.repo) = lower(h.repo) and other.number <> h.number
		and other.base_ref = h.base_ref
		and other.head_sha = h.merge_commit_sha and h.merge_commit_sha <> ''`

const PullRequestMergedThrough = `exists (select 1 ` + pullRequestMergeTargets + `)`

const PullRequestMergeTargetJoin = `left join lateral (
	with recursive merge_targets as (
		select 0 as depth, h.repo, h.number, h.base_ref, h.head_sha, h.state, h.merge_commit_sha,
			h.issue_key, h.merged_at, h.attribution_rule
		union all
		select h.depth + 1, candidate.*
		from merge_targets h
		cross join lateral (
			select other.repo, other.number, other.base_ref, other.head_sha, other.state, other.merge_commit_sha,
				other.issue_key, other.merged_at, other.attribution_rule
			` + pullRequestMergeTargets + `
			order by (other.state = 'merged') desc, (other.merge_commit_sha <> '') desc, other.number, other.repo
			limit 1
		) candidate
		where h.depth < 8 and h.state = 'merged'
	)
	select h.repo, h.number, h.issue_key, h.merged_at, h.attribution_rule, h.head_sha, h.state,
		case when h.state = 'merged' and h.merge_commit_sha <> '' and not ` + PullRequestMergedThrough + `
			then h.merge_commit_sha else '' end as delivered_merge
	from merge_targets h
	where h.depth > 0
	order by h.depth desc limit 1
) j on h.state = 'merged'`

const PullRequestDefaultBranchJoins = `left join merge_window_repositories r on r.repo = lower(h.repo)
	left join repository_default_branches b on b.repo = lower(h.repo)`

const RepositoryDefaultBranch = `case when r.read_at is null or b.read_at >= r.read_at
	then b.default_branch else r.default_branch end`

const ProtectedPullRequestMerge = `coalesce(` + RepositoryDefaultBranch + ` = h.base_ref, false)
	and h.state = 'merged' and h.merge_commit_sha <> '' and not ` + PullRequestMergedThrough
