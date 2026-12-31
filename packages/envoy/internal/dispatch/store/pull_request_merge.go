package store

// pullRequestMergeTargets is each pull request other that the merged pull request h merged through:
// another pull request of h's repository into h's base whose head is h's merge commit. GitHub's
// repository id tells the repository where both rows carry one, since a rename keeps it: a joiner
// stored under the new name is h's repository's, and a pull request of a repository that later took
// the old name is not. Where either row carries no id, the names decide. A joiner is found through
// pull_request_heads_repo_head by its name, or through pull_request_heads_repository_head by its id.
// In merge_targets, h.pull_repository_id is the first id the walk met (mergeTargetsStep), so a
// joiner without an id cannot carry the walk to a repository of another id.
const pullRequestMergeTargets = `from pull_request_heads other
	where (lower(other.repo) = lower(h.repo) or h.pull_repository_id > 0 and other.pull_repository_id = h.pull_repository_id)
		and (coalesce(h.pull_repository_id, 0) <= 0 or coalesce(other.pull_repository_id, 0) <= 0
			or other.pull_repository_id = h.pull_repository_id)
		and other.number <> h.number
		and other.base_ref = h.base_ref
		and other.head_sha = h.merge_commit_sha and h.merge_commit_sha <> ''`

const PullRequestMergedThrough = `exists (select 1 ` + pullRequestMergeTargets + `)`

const mergeTargetsStart = `(
	with recursive merge_targets as (
		select 0 as depth, h.repo, h.number, h.base_ref, h.head_sha, h.state, h.merge_commit_sha,
			h.issue_key, h.merged_at, h.attribution_rule, h.pull_repository_id`

// mergeTargetsStep takes the next joiner. Its pull_repository_id is the id the walk already holds
// where it holds one, and else the joiner's own: a joiner without an id takes the id of the merge it
// joins and cannot change it, so the next hop refuses a joiner of another id.
const mergeTargetsStep = `
		union all
		select h.depth + 1, candidate.*
		from merge_targets h
		cross join lateral (
			select other.repo, other.number, other.base_ref, other.head_sha, other.state, other.merge_commit_sha,
				other.issue_key, other.merged_at, other.attribution_rule,
				case when h.pull_repository_id > 0 then h.pull_repository_id else other.pull_repository_id end as pull_repository_id`

const mergeTargetsBound = `
			order by (other.state = 'merged') desc, (other.merge_commit_sha <> '') desc, other.number, other.repo
			limit 1
		) candidate
		where h.depth < 8 and h.state = 'merged'
	)`

// PullRequestMergeTargetJoin joins a merged pull request h to j, the last pull request it merged
// through (pullRequestMergeTargets), with j.pull_repository_id, the GitHub repository id the walk
// holds: h's, else the first joiner's that carries one. j's merge is delivered where no further
// joiner of that id follows it.
const PullRequestMergeTargetJoin = `left join lateral ` + mergeTargetsStart + mergeTargetsStep + `
			` + pullRequestMergeTargets + mergeTargetsBound + `
	select h.repo, h.number, h.issue_key, h.merged_at, h.attribution_rule, h.head_sha, h.state, h.pull_repository_id,
		case when h.state = 'merged' and h.merge_commit_sha <> '' and not ` + PullRequestMergedThrough + `
			then h.merge_commit_sha else '' end as delivered_merge
	from merge_targets h
	where h.depth > 0
	order by h.depth desc limit 1
) j on h.state = 'merged'`

// AttributedPullRequestMergeTargetJoin joins an attributed source pull h to the
// terminal pull landed, following only observations of the same GitHub repository.
const AttributedPullRequestMergeTargetJoin = `join lateral ` + mergeTargetsStart + `,
			h.pull_request_id, h.attribution_complete` + mergeTargetsStep + `,
				other.pull_request_id, other.attribution_complete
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

const PullRequestDefaultBranchJoins = `left join merge_window_repositories r on r.repo = lower(h.repo)
	left join repository_default_branches b on b.repo = lower(h.repo)`

const RepositoryDefaultBranch = `case when r.read_at is null or b.read_at >= r.read_at
	then b.default_branch else r.default_branch end`

const ProtectedPullRequestMerge = `coalesce(` + RepositoryDefaultBranch + ` = h.base_ref, false)
	and h.state = 'merged' and h.merge_commit_sha <> '' and not ` + PullRequestMergedThrough
