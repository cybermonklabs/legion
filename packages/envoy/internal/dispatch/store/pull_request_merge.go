package store

import "strings"

// A walk across the pull requests of one repository goes from a merge to the pull request it merged
// through (a joiner) and from a merge on a branch to the pull request that landed the branch. GitHub
// keeps a repository's id across a rename and changes its name, and a repository that later takes the
// old name has another id. A walk does not change how it tells its repository's rows apart from
// another repository's. A results read decides once, at its start, whether it crosses names
// (api/core's mergeTargetOf); every other walk starts at one row and does not cross names. A walk that
// does not cross names takes every row under the name it started under, as main does. A walk that
// crosses names takes only a row that carries the id it expects, under any name: a row without an id
// may be a pull request of a repository that took the old name. RepositoryWalk.Takes and WalkTakes
// are that one condition, in Go and in SQL.

// RepositoryWalk is how such a walk takes rows. Source is the name it started under: for a results
// read, the issue's name for its repository. Expected is GitHub's id it expects the repository to
// carry: for a results read, the one the issue's project recorded, and 0 where it recorded none.
// Crossed is whether it crosses names; it does not change during the walk.
type RepositoryWalk struct {
	Source   string
	Expected int64
	Crossed  bool
}

// Takes answers whether the walk takes a row of repo whose GitHub repository id is id (0 for none)
// as its repository's (WalkTakes).
func (w RepositoryWalk) Takes(repo string, id int64) bool {
	if w.Crossed {
		return id > 0 && id == w.Expected
	}
	return strings.EqualFold(repo, w.Source)
}

// WalkTakes is RepositoryWalk.Takes in SQL: whether a walk with the SQL expressions source, expected
// and crossed takes row, a row of pull_request_heads.
func WalkTakes(row, source, expected, crossed string) string {
	return `coalesce(case when ` + crossed + `
		then coalesce(` + row + `.pull_repository_id, 0) > 0 and ` + row + `.pull_repository_id = ` + expected + `
		else lower(` + row + `.repo) = lower(` + source + `) end, false)`
}

// WalkFinds narrows the rows a walk could take to those stored under its source's name or carrying
// the id it expects, which pull_request_heads_repo_head and pull_request_heads_repository_head serve
// for a joiner, and pull_request_heads_merged_head_ref and
// pull_request_heads_merged_repository_head_ref for a landing. WalkTakes then decides.
func WalkFinds(row, source, expected string) string {
	return `(lower(` + row + `.repo) = lower(` + source + `) or ` + row + `.pull_repository_id = nullif(` + expected + `, 0))`
}

// walkRenamedAfter is whether a walk that has met a row under another name than source where renamed
// is true has met one once it has also taken row: what a results read asks to learn whether a walk
// that crosses names took a row under another name (delivery.MergedPullRequest.OtherName).
func walkRenamedAfter(row, source, renamed string) string {
	return `(` + renamed + ` or lower(` + row + `.repo) <> lower(` + source + `))`
}

// mergeTargetsOf is each pull request other that h merged through: another pull request into h's
// base whose head is h's merge commit, which a walk with source, expected and crossed takes.
func mergeTargetsOf(source, expected, crossed string) string {
	return `from pull_request_heads other
	where ` + WalkFinds("other", source, expected) + `
		and ` + WalkTakes("other", source, expected, crossed) + `
		and other.number <> h.number
		and other.base_ref = h.base_ref
		and other.head_sha = h.merge_commit_sha and h.merge_commit_sha <> ''`
}

// pullRequestMergeTargets is mergeTargetsOf for the merged pull request h of pull_request_heads, for
// a walk that starts at h: under h's name, expecting h's id, and not crossing names.
var pullRequestMergeTargets = mergeTargetsOf("h.repo", "h.pull_repository_id", "false")

var identifiedMergeTargets = mergeTargetsOf("h.repo", "h.pull_repository_id", "true") + `
		and other.pull_request_id > 0 and other.pull_request_id <> h.pull_request_id`

// PullRequestMergedThroughByIdentity also treats an older name-only observation
// as a possible intermediate until its identity is known.
var PullRequestMergedThroughByIdentity = `(exists (select 1 ` + identifiedMergeTargets + `)
	or exists (select 1 ` + pullRequestMergeTargets + `
		and (coalesce(other.pull_repository_id, 0) = 0 or coalesce(other.pull_request_id, 0) = 0)))`

var PullRequestMergedThrough = `exists (select 1 ` + pullRequestMergeTargets + `)`

// walkedMergeTargets is mergeTargetsOf for a row h of merge_targets, for the walk at h.
var walkedMergeTargets = mergeTargetsOf("h.source_repo", "h.expected_repository_id", "h.crossed")

var walkedMergedThrough = `exists (select 1 ` + walkedMergeTargets + `)`

// mergeTargetsStartFrom starts merge_targets at h, for a walk with the SQL expressions source,
// expected and crossed. renamed is whether h or a joiner the walk took after it is stored under
// another name than source.
func mergeTargetsStartFrom(source, expected, crossed string) string {
	return `(
	with recursive merge_targets as (
		select 0 as depth, h.repo, h.number, h.base_ref, h.head_sha, h.state, h.merge_commit_sha,
			h.issue_key, h.merged_at, h.attribution_rule, h.pull_repository_id,
			(` + source + `)::text as source_repo, coalesce(` + expected + `, 0)::bigint as expected_repository_id,
			(` + crossed + `)::boolean as crossed, ` + walkRenamedAfter("h", source, "false") + ` as renamed`
}

// mergeTargetsStep takes the next joiner, with its own pull_repository_id.
var mergeTargetsStep = `
		union all
		select h.depth + 1, candidate.*
		from merge_targets h
		cross join lateral (
			select other.repo, other.number, other.base_ref, other.head_sha, other.state, other.merge_commit_sha,
				other.issue_key, other.merged_at, other.attribution_rule, other.pull_repository_id,
				h.source_repo, h.expected_repository_id,
				h.crossed, ` + walkRenamedAfter("other", "h.source_repo", "h.renamed") + ` as renamed`

const mergeTargetsBound = `
			order by (other.state = 'merged') desc, (other.merge_commit_sha <> '') desc, other.number, other.repo
			limit 1
		) candidate
		where h.depth < 8 and h.state = 'merged'
	)`

// PullRequestMergeTargetJoinFrom joins a merged pull request h to j, the last pull request it merged
// through (walkedMergeTargets), for a walk with the SQL expressions source, expected and crossed. j
// carries pull_repository_id, GitHub's id of j's repository as j's row holds it, and renamed, whether
// h or a pull request the walk took from h to j is stored under another name than source. j's merge
// is delivered where the walk takes no further joiner.
func PullRequestMergeTargetJoinFrom(source, expected, crossed string) string {
	return `left join lateral ` + mergeTargetsStartFrom(source, expected, crossed) + mergeTargetsStep + `
			` + walkedMergeTargets + mergeTargetsBound + `
	select h.repo, h.number, h.issue_key, h.merged_at, h.attribution_rule, h.head_sha, h.state, h.pull_repository_id,
		h.renamed,
		case when h.state = 'merged' and h.merge_commit_sha <> '' and not ` + walkedMergedThrough + `
			then h.merge_commit_sha else '' end as delivered_merge
	from merge_targets h
	where h.depth > 0
	order by h.depth desc limit 1
) j on h.state = 'merged'`
}

// PullRequestMergeTargetJoin is PullRequestMergeTargetJoinFrom for a walk that starts at h.
var PullRequestMergeTargetJoin = PullRequestMergeTargetJoinFrom("h.repo", "h.pull_repository_id", "false")

// AttributedPullRequestMergeTargetJoin joins an attributed source pull h to the terminal pull
// landed, following only observations of the same GitHub repository: each joiner carries h's
// repository id and a pull request id of its own, so the walk never takes a row without an id.
var AttributedPullRequestMergeTargetJoin = attributedPullRequestMergeTargetJoin("false", walkedMergeTargets+`
				and other.pull_repository_id = h.pull_repository_id and other.pull_request_id > 0
				and other.pull_request_id <> h.pull_request_id`, walkedMergedThrough)

var AttributedPullRequestMergeTargetJoinByIdentity = attributedPullRequestMergeTargetJoin("true", identifiedMergeTargets, PullRequestMergedThroughByIdentity)

func attributedPullRequestMergeTargetJoin(crossed, targets, mergedThrough string) string {
	return `join lateral ` + mergeTargetsStartFrom("h.repo", "h.pull_repository_id", crossed) + `,
			h.pull_request_id, h.attribution_complete` + mergeTargetsStep + `,
				other.pull_request_id, other.attribution_complete
			` + targets + mergeTargetsBound + `
	select h.repo, h.number, h.issue_key, h.head_sha, h.base_ref, h.pull_repository_id, h.pull_request_id, h.attribution_complete,
		case when h.state = 'merged' and h.merge_commit_sha <> '' and not ` + mergedThrough + `
			then h.merge_commit_sha else '' end as merge_commit_sha
	from merge_targets h
	where h.depth > 0
	order by h.depth desc limit 1
) landed on h.state = 'merged' and h.attribution_complete and h.pull_repository_id > 0 and h.pull_request_id > 0
	and landed.merge_commit_sha <> '' and landed.attribution_complete and landed.issue_key is not null`
}

// AttributedPullRequestMergeSourcesJoin joins h, each merged pull request whose walk by
// AttributedPullRequestMergeTargetJoin can end at the pull request that the SQL expressions repository
// and number name. It follows the merges backward from that one, over as many steps as that walk takes
// forward (mergeTargetsBound), so a read of what one pull request delivered costs what merged through it
// and not every merge of its repository. Where several pull requests have the head that h merged as, it
// does not choose between them: the caller joins AttributedPullRequestMergeTargetJoin to h and compares
// landed.
func AttributedPullRequestMergeSourcesJoin(repository, number string) string {
	return `cross join lateral (
	with recursive merge_sources as (
		select 0 as depth, target.repo, target.number, target.base_ref, target.head_sha, target.pull_repository_id
		from pull_request_heads target
		where lower(target.repo) = lower(` + repository + `) and target.number = ` + number + `
		union
		select target.depth + 1, other.repo, other.number, other.base_ref, other.head_sha, other.pull_repository_id
		from merge_sources target
		join pull_request_heads other on other.state = 'merged' and other.pull_repository_id = target.pull_repository_id
			and other.merge_commit_sha = target.head_sha and other.base_ref = target.base_ref and other.number <> target.number
		where target.depth < 8 and target.pull_repository_id > 0 and target.head_sha <> ''
	)
	select h.* from (select distinct repo, number from merge_sources where depth > 0) source
	join pull_request_heads h on h.repo = source.repo and h.number = source.number
) h`
}

const PullRequestDefaultBranchJoins = `left join merge_window_repositories r on r.repo = lower(h.repo)
	left join repository_default_branches b on b.repo = lower(h.repo)`

const RepositoryDefaultBranch = `case when r.read_at is null or b.read_at >= r.read_at
	then b.default_branch else r.default_branch end`

// RecordedDefaultBranchTip is the head of h's default branch that Dispatch recorded last, with the
// joins of PullRequestDefaultBranchJoins (RecordedDefaultBranchTipOf).
var RecordedDefaultBranchTip = RecordedDefaultBranchTipOf("r", "b")

// RecordedDefaultBranchTipOf is the head of a repository's default branch that Dispatch recorded
// last, where window names the repository's row of merge_window_repositories and branches its row
// of repository_default_branches: the window's base_sha where the window reads the repository, and
// otherwise the newest commit of the default branch that Dispatch knows
// (workflow_task_readiness_base_tips), which the settle of a joined delivery reads from GitHub. With
// neither row it is null, and no carry matches it.
func RecordedDefaultBranchTipOf(window, branches string) string {
	return `case when ` + window + `.repo is not null then ` + window + `.base_sha else (select t.sha from workflow_task_readiness_base_tips t
	where t.repo = ` + branches + `.repo and t.base_ref = ` + branches + `.default_branch) end`
}

var ProtectedPullRequestMerge = `coalesce(` + RepositoryDefaultBranch + ` = h.base_ref, false)
	and h.state = 'merged' and h.merge_commit_sha <> '' and not ` + PullRequestMergedThrough

// BoundPullObservationOrder chooses the latest spelling for a pull's recorded GitHub IDs.
const BoundPullObservationOrder = `p.event_at desc nulls last, p.checked_at desc nulls last,
	(p.base_ref <> '') desc, p.repo collate "C"`

// PullRequestLaunchFacts is the tuple a signed event must confirm for a launch.
const PullRequestLaunchFacts = `jsonb_build_array(h.number, h.pull_repository_id, h.pull_request_id,
	h.head_sha, h.head_ref, h.base_ref, h.state)`

// RecordedPullRequestLaunchFacts reads the facts in a saved observation without its repository spelling and signed event time.
const RecordedPullRequestLaunchFacts = `(h.signed_launch_observation - 8 - 0)`

// PullRequestLaunchObservation is the saved observation shape, including its repository spelling and event time.
const PullRequestLaunchObservation = `jsonb_build_array(lower(h.repo)) || ` + PullRequestLaunchFacts +
	` || jsonb_build_array(extract(epoch from h.event_at))`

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
