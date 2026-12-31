package store

import "strings"

// A walk across the pull requests of one repository goes from a merge to the pull request it merged
// through (a joiner) and from a merge on a branch to the pull request that landed the branch. GitHub
// keeps a repository's id across a rename, so a row that carries the id the walk expects is the
// repository's under any name. A row without an id can be told only by its name: before the walk
// has taken a row under another name than the one it started under, such a row under that name is
// the repository's, as it is on main; after, it may be a pull request of a repository that took the
// old name, so the walk takes none. RepositoryWalk.Takes and WalkTakes are that one condition, in Go
// and in SQL, and every walk of a merge to its landing takes its rows by it.

// RepositoryWalk is where such a walk stands. Source is the name it started under: for a results
// read, the issue's name for its repository. Expected is GitHub's id it expects the repository to
// carry: the one the issue's project recorded, or else the first id a row it took carried, and 0
// while it knows none. Crossed is whether it has taken a row under a name other than Source.
type RepositoryWalk struct {
	Source   string
	Expected int64
	Crossed  bool
}

// Takes answers whether the walk takes a row of repo whose GitHub repository id is id (0 for none)
// as its repository's (WalkTakes).
func (w RepositoryWalk) Takes(repo string, id int64) bool {
	if id > 0 && w.Expected > 0 {
		return id == w.Expected
	}
	return !w.Crossed && strings.EqualFold(repo, w.Source)
}

// After is where the walk stands once it has taken a row of repo whose id is id: it expects the
// row's id where it expected none, and it has crossed where the row's name is not Source
// (walkExpectedAfter, walkCrossedAfter).
func (w RepositoryWalk) After(repo string, id int64) RepositoryWalk {
	if w.Expected <= 0 && id > 0 {
		w.Expected = id
	}
	w.Crossed = w.Crossed || !strings.EqualFold(repo, w.Source)
	return w
}

// WalkTakes is RepositoryWalk.Takes in SQL: whether a walk that stands at the SQL expressions source,
// expected and crossed takes row, a row of pull_request_heads.
func WalkTakes(row, source, expected, crossed string) string {
	return `(case when coalesce(` + row + `.pull_repository_id, 0) > 0 and coalesce(` + expected + `, 0) > 0
		then ` + row + `.pull_repository_id = ` + expected + `
		else not ` + crossed + ` and lower(` + row + `.repo) = lower(` + source + `) end)`
}

// WalkFinds narrows the rows a walk could take to those stored under its source's name or carrying
// the id it expects, which pull_request_heads_repo_head and pull_request_heads_repository_head serve
// for a joiner, and pull_request_heads_merged_head_ref and
// pull_request_heads_merged_repository_head_ref for a landing. WalkTakes then decides.
func WalkFinds(row, source, expected string) string {
	return `(lower(` + row + `.repo) = lower(` + source + `) or ` + row + `.pull_repository_id = nullif(` + expected + `, 0))`
}

// walkExpectedAfter and walkCrossedAfter are RepositoryWalk.After in SQL.
func walkExpectedAfter(row, expected string) string {
	return `case when coalesce(` + expected + `, 0) > 0 then ` + expected + ` else coalesce(` + row + `.pull_repository_id, 0) end`
}

func walkCrossedAfter(row, source, crossed string) string {
	return `(` + crossed + ` or lower(` + row + `.repo) <> lower(` + source + `))`
}

// mergeTargetsOf is each pull request other that h merged through: another pull request into h's
// base whose head is h's merge commit, which a walk that stands at source, expected and crossed takes.
func mergeTargetsOf(source, expected, crossed string) string {
	return `from pull_request_heads other
	where ` + WalkFinds("other", source, expected) + `
		and ` + WalkTakes("other", source, expected, crossed) + `
		and other.number <> h.number
		and other.base_ref = h.base_ref
		and other.head_sha = h.merge_commit_sha and h.merge_commit_sha <> ''`
}

// pullRequestMergeTargets is mergeTargetsOf for the merged pull request h of pull_request_heads, as a
// walk that started at h stands: under h's name, expecting h's id, and not crossed.
var pullRequestMergeTargets = mergeTargetsOf("h.repo", "h.pull_repository_id", "false")

var PullRequestMergedThrough = `exists (select 1 ` + pullRequestMergeTargets + `)`

// walkedMergeTargets is mergeTargetsOf for a row h of merge_targets, as the walk stands at h.
var walkedMergeTargets = mergeTargetsOf("h.source_repo", "h.expected_repository_id", "h.crossed")

var walkedMergedThrough = `exists (select 1 ` + walkedMergeTargets + `)`

// mergeTargetsStartFrom starts merge_targets at h, where the walk stands as one that stood at the
// SQL expressions source, expected and crossed stands once it has taken h.
func mergeTargetsStartFrom(source, expected, crossed string) string {
	return `(
	with recursive merge_targets as (
		select 0 as depth, h.repo, h.number, h.base_ref, h.head_sha, h.state, h.merge_commit_sha,
			h.issue_key, h.merged_at, h.attribution_rule, h.pull_repository_id,
			(` + source + `)::text as source_repo, ` + walkExpectedAfter("h", expected) + ` as expected_repository_id,
			` + walkCrossedAfter("h", source, crossed) + ` as crossed`
}

// mergeTargetsStep takes the next joiner, with its own pull_repository_id and where the walk stands
// once it has taken it.
var mergeTargetsStep = `
		union all
		select h.depth + 1, candidate.*
		from merge_targets h
		cross join lateral (
			select other.repo, other.number, other.base_ref, other.head_sha, other.state, other.merge_commit_sha,
				other.issue_key, other.merged_at, other.attribution_rule, other.pull_repository_id,
				h.source_repo, ` + walkExpectedAfter("other", "h.expected_repository_id") + ` as expected_repository_id,
				` + walkCrossedAfter("other", "h.source_repo", "h.crossed") + ` as crossed`

const mergeTargetsBound = `
			order by (other.state = 'merged') desc, (other.merge_commit_sha <> '') desc, other.number, other.repo
			limit 1
		) candidate
		where h.depth < 8 and h.state = 'merged'
	)`

// PullRequestMergeTargetJoinFrom joins a merged pull request h to j, the last pull request it merged
// through (walkedMergeTargets), for a walk that stood at the SQL expressions source, expected and
// crossed before it took h. j carries pull_repository_id, GitHub's id of j's repository as j's row
// holds it, and expected_repository_id and crossed, where the walk stands once it has taken j. j's
// merge is delivered where the walk takes no further joiner.
func PullRequestMergeTargetJoinFrom(source, expected, crossed string) string {
	return `left join lateral ` + mergeTargetsStartFrom(source, expected, crossed) + mergeTargetsStep + `
			` + walkedMergeTargets + mergeTargetsBound + `
	select h.repo, h.number, h.issue_key, h.merged_at, h.attribution_rule, h.head_sha, h.state, h.pull_repository_id,
		h.expected_repository_id, h.crossed,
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
var AttributedPullRequestMergeTargetJoin = `join lateral ` + mergeTargetsStartFrom("h.repo", "h.pull_repository_id", "false") + `,
			h.pull_request_id, h.attribution_complete` + mergeTargetsStep + `,
				other.pull_request_id, other.attribution_complete
			` + walkedMergeTargets + `
				and other.pull_repository_id = h.pull_repository_id and other.pull_request_id > 0
				and other.pull_request_id <> h.pull_request_id` + mergeTargetsBound + `
	select h.repo, h.number, h.issue_key, h.head_sha, h.base_ref, h.pull_repository_id, h.pull_request_id, h.attribution_complete,
		case when h.state = 'merged' and h.merge_commit_sha <> '' and not ` + walkedMergedThrough + `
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

var ProtectedPullRequestMerge = `coalesce(` + RepositoryDefaultBranch + ` = h.base_ref, false)
	and h.state = 'merged' and h.merge_commit_sha <> '' and not ` + PullRequestMergedThrough
