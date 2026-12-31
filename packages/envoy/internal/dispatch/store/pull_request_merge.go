package store

import "strings"

// A walk across the pull requests of one repository goes from a merge to the pull request it merged
// through (a joiner) and from a merge on a branch to the pull request that landed the branch. GitHub
// keeps a repository's id across a rename and changes its name, and a repository that later takes the
// old name has another id. A walk does not change how it tells its repository's rows apart from
// another repository's. A results read decides once, at its start, whether it crosses names
// (api/core's mergeTargetOf); every other walk starts at one row and does not cross names. A walk that
// does not cross names takes a row under the name it started under, as main does, but not one that
// carries another id than the one it expects. A walk that crosses names takes only a row that carries
// the id it expects, under any name: a row without an id may be a pull request of a repository that
// took the old name. RepositoryWalk.Takes and WalkTakes are that one condition, in Go and in SQL.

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
	return strings.EqualFold(repo, w.Source) && (id <= 0 || w.Expected <= 0 || id == w.Expected)
}

// WalkTakes is RepositoryWalk.Takes in SQL: whether a walk with the SQL expressions source, expected
// and crossed takes row, a row of pull_request_heads.
func WalkTakes(row, source, expected, crossed string) string {
	return `coalesce(case when ` + crossed + `
		then coalesce(` + row + `.pull_repository_id, 0) > 0 and ` + row + `.pull_repository_id = ` + expected + `
		else lower(` + row + `.repo) = lower(` + source + `) and (coalesce(` + row + `.pull_repository_id, 0) = 0
			or coalesce(` + expected + `, 0) = 0 or ` + row + `.pull_repository_id = ` + expected + `) end, false)`
}

// WalkFinds narrows the rows a walk could take to those stored under its source's name or carrying
// the id it expects, which pull_request_heads_repo_head and pull_request_heads_repository_head serve
// for a joiner, and pull_request_heads_merged_head_ref and
// pull_request_heads_merged_repository_head_ref for a landing. WalkTakes then decides.
func WalkFinds(row, source, expected string) string {
	return `(lower(` + row + `.repo) = lower(` + source + `) or ` + row + `.pull_repository_id = nullif(` + expected + `, 0))`
}

// walkExpectedAfter is the id a walk through joiners in SQL expects once it has taken row: where it
// expected none, it expects the id of the first row it takes that carries one, so a joiner without an
// id cannot carry it to a joiner of another id.
func walkExpectedAfter(row, expected string) string {
	return `case when coalesce(` + expected + `, 0) > 0 then ` + expected + ` else coalesce(` + row + `.pull_repository_id, 0) end`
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
			(` + source + `)::text as source_repo, ` + walkExpectedAfter("h", expected) + ` as expected_repository_id,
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
				h.source_repo, ` + walkExpectedAfter("other", "h.expected_repository_id") + ` as expected_repository_id,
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
