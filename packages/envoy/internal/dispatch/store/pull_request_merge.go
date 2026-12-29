package store

const pullRequestMergeDepth = "8"

const pullRequestMergeTargets = `from pull_request_heads other
	where lower(other.repo) = lower(h.repo) and other.number <> h.number
		and other.base_ref = h.base_ref
		and other.head_sha = h.merge_commit_sha and h.merge_commit_sha <> ''`

const PullRequestMergedThrough = `exists (select 1 ` + pullRequestMergeTargets + `)`

const mergeTargetsStart = `(
	with recursive merge_targets as (
		select 0 as depth, h.repo, h.number, h.base_ref, h.head_sha, h.state, h.merge_commit_sha,
			h.issue_key, h.merged_at, h.attribution_rule`

const mergeTargetsStep = `
		union all
		select h.depth + 1, candidate.*
		from merge_targets h
		cross join lateral (
			select other.repo, other.number, other.base_ref, other.head_sha, other.state, other.merge_commit_sha,
				other.issue_key, other.merged_at, other.attribution_rule`

const mergeTargetsBound = `
			order by (other.state = 'merged') desc, (other.merge_commit_sha <> '') desc, other.number, other.repo
			limit 1
		) candidate
		where h.depth < ` + pullRequestMergeDepth + ` and h.state = 'merged'
	)`

const PullRequestMergeTargetJoin = `left join lateral ` + mergeTargetsStart + mergeTargetsStep + `
			` + pullRequestMergeTargets + mergeTargetsBound + `
	select h.repo, h.number, h.issue_key, h.merged_at, h.attribution_rule, h.head_sha, h.state,
		case when h.state = 'merged' and h.merge_commit_sha <> '' and not ` + PullRequestMergedThrough + `
			then h.merge_commit_sha else '' end as delivered_merge
	from merge_targets h
	where h.depth > 0
	order by h.depth desc limit 1
) j on h.state = 'merged'`

// AttributedPullRequestMergeTargetJoin joins an attributed source pull h to the
// terminal pull landed, following only observations of the same GitHub repository.
const AttributedPullRequestMergeTargetJoin = `join lateral ` + mergeTargetsStart + `,
			h.pull_repository_id, h.pull_request_id, h.attribution_complete` + mergeTargetsStep + `,
				other.pull_repository_id, other.pull_request_id, other.attribution_complete
			` + pullRequestMergeTargets + `
				and other.pull_repository_id = h.pull_repository_id and other.pull_request_id > 0
				and other.pull_request_id <> h.pull_request_id` + mergeTargetsBound + `
	select h.repo, h.number, h.issue_key, h.head_sha, h.base_ref, h.pull_repository_id, h.pull_request_id, h.attribution_complete,
		case when h.state = 'merged' and h.merge_commit_sha <> '' and not ` + PullRequestMergedThrough + `
			then h.merge_commit_sha else '' end as merge_commit_sha
	from merge_targets h
	where h.depth > 0
	order by h.depth desc limit 1
) landed on h.state = 'merged' and h.attribution_complete and h.pull_repository_id > 0 and h.pull_request_id > 0
	and landed.merge_commit_sha <> '' and landed.attribution_complete and landed.issue_key is not null`

// PullRequestMergeSourceIssues reads the issues merged through the pull requests selected by source.
// source selects repo, number, head_sha, base_ref, issue_key, state and merge_commit_sha and may
// describe rows before they are written. Its own merged issues are included.
func PullRequestMergeSourceIssues(source string) string {
	return `with recursive merge_sources as (` + source + `), joined as (
		select 0 as depth, repo, number, head_sha, base_ref, issue_key
		from merge_sources where state = 'merged' and merge_commit_sha <> ''
		union
		select landed.depth + 1, h.repo, h.number, h.head_sha, h.base_ref, h.issue_key
		from joined landed
		join pull_request_heads h on lower(h.repo) = lower(landed.repo) and h.number <> landed.number
			and h.base_ref = landed.base_ref and h.merge_commit_sha = landed.head_sha and h.state = 'merged'
		where landed.depth < ` + pullRequestMergeDepth + `
	)
	select distinct issue_key from joined where issue_key is not null`
}

const PullRequestDefaultBranchJoins = `left join merge_window_repositories r on r.repo = lower(h.repo)
	left join repository_default_branches b on b.repo = lower(h.repo)`

const RepositoryDefaultBranch = `case when r.read_at is null or b.read_at >= r.read_at
	then b.default_branch else r.default_branch end`

const ProtectedPullRequestMerge = `coalesce(` + RepositoryDefaultBranch + ` = h.base_ref, false)
	and h.state = 'merged' and h.merge_commit_sha <> '' and not ` + PullRequestMergedThrough
