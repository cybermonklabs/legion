package store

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
		where h.depth < 8 and h.state = 'merged'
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

const PullRequestDefaultBranchJoins = `left join merge_window_repositories r on r.repo = lower(h.repo)
	left join repository_default_branches b on b.repo = lower(h.repo)`

const RepositoryDefaultBranch = `case when r.read_at is null or b.read_at >= r.read_at
	then b.default_branch else r.default_branch end`

const ProtectedPullRequestMerge = `coalesce(` + RepositoryDefaultBranch + ` = h.base_ref, false)
	and h.state = 'merged' and h.merge_commit_sha <> '' and not ` + PullRequestMergedThrough

// PullRequestRepositoryProof describes whether the observation at h belongs
// to its own repository. A false value records a negative observation, and
// null means there is no current repository observation.
const PullRequestRepositoryProof = `case
	when (h.number, h.pull_repository_id, h.pull_request_id, h.head_sha, h.event_at) in (
		select deleted.number, deleted.pull_repository_id, deleted.pull_request_id, deleted.head_sha, deleted.event_at
		from pull_request_heads deleted
		where deleted.verified_head_repository = ''
		  and deleted.pull_repository_id > 0 and deleted.pull_request_id > 0
		  and deleted.verified_repository_pull_repository_id = deleted.pull_repository_id
		  and deleted.verified_repository_pull_request_id = deleted.pull_request_id
		  and deleted.verified_repository_head_sha = deleted.head_sha
		  and deleted.verified_repository_event_at = deleted.event_at)
		then false
	when exists (
		select from pull_request_window_facts negative
		where negative.verified_cross_repository is true and negative.number = h.number
		  and negative.verified_pull_repository_id = h.pull_repository_id and h.pull_repository_id > 0
		  and negative.verified_pull_request_id = h.pull_request_id and h.pull_request_id > 0
		  and negative.verified_repository_head_sha = h.head_sha
		  and negative.verified_repository_event_at = h.event_at) then false
	when h.verified_head_repository is not null
	     and h.verified_repository_head_sha = h.head_sha and h.verified_repository_event_at = h.event_at
	     and h.verified_repository_pull_repository_id > 0 and h.verified_repository_pull_request_id > 0
	     and h.verified_repository_pull_repository_id = h.pull_repository_id
	     and h.verified_repository_pull_request_id = h.pull_request_id
		then lower(h.verified_head_repository) = lower(h.repo)
	when h.checked_at is not null then coalesce(c.head_in_repo, not f.cross_repository)
	end`

const PullRequestRepositoryProofJoins = `
	left join merge_bot_pull_request_claims c on c.repo = h.repo and c.number = h.number
		and c.head_sha = h.head_sha and c.updated_at is not distinct from h.event_at
		and c.verified_pull_repository_id > 0 and c.verified_pull_request_id > 0
		and c.verified_pull_repository_id = h.pull_repository_id and c.verified_pull_request_id = h.pull_request_id
	left join lateral (
		select w.verified_cross_repository as cross_repository from pull_request_window_facts w
		where lower(w.repo) = lower(h.repo) and w.number = h.number
			and w.head_sha = h.head_sha and w.event_at is not distinct from h.event_at
			and w.verified_repository_head_sha = h.head_sha
			and w.verified_repository_event_at is not distinct from h.event_at
			and w.verified_pull_repository_id = h.pull_repository_id and w.verified_pull_request_id = h.pull_request_id
		order by (w.repo = h.repo) desc, w.repo collate "C" limit 1
	) f on true`
