package store

// pullRequestMergeTargets is each pull request other that the merged pull request h merged through:
// another pull request of h's repository into h's base whose head is h's merge commit. GitHub's
// repository id tells the repository where both rows carry one, since a rename keeps it: a joiner
// stored under the new name is h's repository's, and a pull request of a repository that later took
// the old name is not. Where either row carries no id, the names decide. A joiner is found through
// pull_request_heads_repo_head by its name, or through pull_request_heads_repository_head by its id.
const pullRequestMergeTargets = `from pull_request_heads other
	where (lower(other.repo) = lower(h.repo) or h.pull_repository_id > 0 and other.pull_repository_id = h.pull_repository_id)
		and (coalesce(h.pull_repository_id, 0) <= 0 or coalesce(other.pull_repository_id, 0) <= 0
			or other.pull_repository_id = h.pull_repository_id)
		and other.number <> h.number
		and other.base_ref = h.base_ref
		and other.head_sha = h.merge_commit_sha and h.merge_commit_sha <> ''`

const PullRequestMergedThrough = `exists (select 1 ` + pullRequestMergeTargets + `)`

// walkedMergeTargets is pullRequestMergeTargets for a row h of merge_targets, which tells the
// repository by the id the walk expects (expected_repository_id: the first id it met), not by h's
// own id, so a joiner without an id cannot carry the walk to a repository of another id. Once the
// walk has followed a joiner under another name (crossed), it follows only a joiner that carries
// that id: a joiner without an id under the old name may be a pull request of the repository that
// took the name.
const walkedMergeTargets = `from pull_request_heads other
	where (lower(other.repo) = lower(h.repo) or h.expected_repository_id > 0 and other.pull_repository_id = h.expected_repository_id)
		and (coalesce(h.expected_repository_id, 0) <= 0 or coalesce(other.pull_repository_id, 0) <= 0
			or other.pull_repository_id = h.expected_repository_id)
		and (not h.crossed or other.pull_repository_id > 0)
		and other.number <> h.number
		and other.base_ref = h.base_ref
		and other.head_sha = h.merge_commit_sha and h.merge_commit_sha <> ''`

const walkedMergedThrough = `exists (select 1 ` + walkedMergeTargets + `)`

const mergeTargetsStart = `(
	with recursive merge_targets as (
		select 0 as depth, h.repo, h.number, h.base_ref, h.head_sha, h.state, h.merge_commit_sha,
			h.issue_key, h.merged_at, h.attribution_rule, h.pull_repository_id,
			h.pull_repository_id as expected_repository_id, false as crossed`

// mergeTargetsStep takes the next joiner, with its own pull_repository_id. Its
// expected_repository_id is the id the walk already expects where it expects one, and else the
// joiner's own; crossed holds once a joiner's name differs from the row it joins.
const mergeTargetsStep = `
		union all
		select h.depth + 1, candidate.*
		from merge_targets h
		cross join lateral (
			select other.repo, other.number, other.base_ref, other.head_sha, other.state, other.merge_commit_sha,
				other.issue_key, other.merged_at, other.attribution_rule, other.pull_repository_id,
				case when h.expected_repository_id > 0 then h.expected_repository_id else other.pull_repository_id end as expected_repository_id,
				h.crossed or lower(other.repo) <> lower(h.repo) as crossed`

const mergeTargetsBound = `
			order by (other.state = 'merged') desc, (other.merge_commit_sha <> '') desc, other.number, other.repo
			limit 1
		) candidate
		where h.depth < 8 and h.state = 'merged'
	)`

// PullRequestMergeTargetJoin joins a merged pull request h to j, the last pull request it merged
// through (walkedMergeTargets), with j.pull_repository_id, GitHub's id of j's repository as j's row
// holds it. j's merge is delivered where the walk follows no further joiner.
const PullRequestMergeTargetJoin = `left join lateral ` + mergeTargetsStart + mergeTargetsStep + `
			` + walkedMergeTargets + mergeTargetsBound + `
	select h.repo, h.number, h.issue_key, h.merged_at, h.attribution_rule, h.head_sha, h.state, h.pull_repository_id,
		case when h.state = 'merged' and h.merge_commit_sha <> '' and not ` + walkedMergedThrough + `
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
