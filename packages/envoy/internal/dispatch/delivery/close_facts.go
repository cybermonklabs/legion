package delivery

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CloseHeadQuery names a result commit whose stored discovery predicate a close's decision reads.
type CloseHeadQuery struct {
	Repo, Commit string
}

// CloseBranchQuery names a stored branch membership a close's decision reads.
type CloseBranchQuery struct {
	Repo, Branch, Commit string
}

// CloseLandingQuery names the landings of a branch a close's decision reads, and the merge commit
// it asks each landing's head to hold, which is "" where it asks none.
type CloseLandingQuery struct {
	Repo, Branch, Merge string
}

// CloseMergedQuery names a merged pull request whose stored row a close's decision reads.
type CloseMergedQuery struct {
	Repo   string
	Number int
}

// CloseHoldQuery names a stored answer of whether Commit's history holds Merge.
type CloseHoldQuery struct {
	Repo, Commit, Merge string
}

// CloseBasisEdit describes the repository, parent and links proposed by a closing write.
type CloseBasisEdit struct {
	Repo, Parent           *string
	NamesRepo, NamesParent bool
	Links                  *[]string
}

// CloseFactQueries names the stored facts a close's decision reads besides the issue's
// repository, heads, merges and linked merges, which every read takes, and the edit whose
// proposed view the same statement reads. The statement walks Landings: from each landing whose
// head holds the key's merge commit as LandingHolds answers, with storage's answer, or Held's, as
// its lookup, it reads the landings of that landing's base branch and merge commit too, to Depth
// landing sets deep, the empty ones included. Commits are the result commits whose ancestry of
// each candidate merge commit (an own merge's, a linked merge's or a walked landing's) the
// statement reads.
type CloseFactQueries struct {
	Heads    []CloseHeadQuery
	Branches []CloseBranchQuery
	Landings []CloseLandingQuery
	Merged   []CloseMergedQuery
	Holds    []CloseHoldQuery
	Held     []CloseHoldQuery
	Commits  []string
	Depth    int
	Edit     *CloseBasisEdit
}

// CloseHeadFact is the stored discovery predicate at one result commit.
type CloseHeadFact struct {
	Repo         string `json:"repo"`
	Commit       string `json:"commit"`
	Stored       bool   `json:"stored"`
	Unattributed bool   `json:"unattributed"`
}

// CloseBranchFact is one effective stored branch membership answer.
type CloseBranchFact struct {
	Repo      string     `json:"repo"`
	Branch    string     `json:"branch"`
	Commit    string     `json:"commit"`
	OnBranch  *bool      `json:"on_branch"`
	CheckedAt *time.Time `json:"checked_at"`
}

// Answer returns the membership that stands at now, without refreshing it.
func (fact CloseBranchFact) Answer(now time.Time) BranchAnswer {
	if fact.OnBranch == nil || fact.CheckedAt == nil {
		return BranchUnknown
	}
	return effectiveStoredBranchAnswer(BranchCommit{OnBranch: *fact.OnBranch, CheckedAt: *fact.CheckedAt}, true, now)
}

// CloseMergeFacts is one repository's linked merges or one branch's landings.
type CloseMergeFacts struct {
	Repo   string              `json:"repo"`
	Branch string              `json:"branch"`
	Pulls  []MergedPullRequest `json:"pulls"`
}

// CloseHoldFact is one answer of whether Commit's history holds Merge that a close's statement
// looked up in commit_holds. Holds is nil where storage holds no answer.
type CloseHoldFact struct {
	Repo   string `json:"repo"`
	Commit string `json:"commit_sha"`
	Merge  string `json:"merge_sha"`
	Holds  *bool  `json:"holds"`
}

// Answer returns the stored answer as a HoldAnswer, and false where storage holds none.
func (fact CloseHoldFact) Answer() (HoldAnswer, bool) {
	if fact.Holds == nil {
		return HoldUnknown, false
	}
	return holdAnswerOf(*fact.Holds), true
}

// CloseContainmentFact is the stored containment between the candidate merge commits of one
// repository that a close's statement read: Merges are the candidates, and Edges each pair
// [commit, merge] of two of them whose stored row says commit holds merge.
type CloseContainmentFact struct {
	Repo   string      `json:"repo"`
	Merges []string    `json:"merges"`
	Edges  [][2]string `json:"edges"`
}

// ContainmentIndex is a CloseContainmentFact indexed once for WithoutContainedMergesIn.
type ContainmentIndex struct {
	merges map[string]bool
	edges  map[string][]string
}

// Index indexes the candidates of fact and, for each, the candidates its stored rows say it holds.
func (fact CloseContainmentFact) Index() ContainmentIndex {
	index := ContainmentIndex{merges: make(map[string]bool, len(fact.Merges)), edges: make(map[string][]string)}
	for _, merge := range fact.Merges {
		index.merges[merge] = true
	}
	for _, edge := range fact.Edges {
		index.edges[edge[0]] = append(index.edges[edge[0]], edge[1])
	}
	return index
}

func (index ContainmentIndex) covers(commits []string) bool {
	for _, commit := range commits {
		if !index.merges[commit] {
			return false
		}
	}
	return true
}

func (index ContainmentIndex) contained(commits []string) map[string]bool {
	asked := make(map[string]bool, len(commits))
	for _, commit := range commits {
		asked[commit] = true
	}
	var contained map[string]bool
	for commit := range asked {
		for _, merge := range index.edges[commit] {
			if asked[merge] {
				if contained == nil {
					contained = map[string]bool{}
				}
				contained[merge] = true
			}
		}
	}
	return contained
}

func (index ContainmentIndex) answer(commit, merge string) (held, read bool) {
	if !index.merges[commit] || !index.merges[merge] {
		return false, false
	}
	return slices.Contains(index.edges[commit], merge), true
}

// LandingHolds answers whether a landing's head, or a result commit, holds the merge commit a
// close's decision follows: with no merge commit it answers HoldUnknown, a head that is the merge
// commit holds it without asking lookup, and any other head holds it as lookup answers.
// ReadCloseFacts walks a landing exactly where this answers Holds, and reads the stored ancestry
// of a walked landing's head or a result commit exactly where this would ask lookup.
func LandingHolds(head, merge string, lookup func() HoldAnswer) HoldAnswer {
	switch {
	case merge == "":
		return HoldUnknown
	case head == merge:
		return Holds
	}
	return lookup()
}

// CloseFacts holds one view of a close's stored facts, read from one statement snapshot.
// RepoTooDeep reports that the issue's parent chain passes its repository bound, so Repo is no
// repository the issue resolves to. Landings holds each landing set the walk of
// CloseFactQueries.Landings reads. Merged holds the merged row of each CloseFactQueries.Merged
// key that storage holds. Holds holds each ancestry pair the statement looked up: each
// CloseFactQueries.Holds key, and each landing head of a walked landing set against its merge
// commit and each result commit of CloseFactQueries.Commits against each candidate merge commit
// where LandingHolds would ask its lookup. Containment holds, for each repository, the candidate
// merge commits and the stored containment between them that WithoutContainedMergesIn decides
// from.
type CloseFacts struct {
	Repo        *string
	RepoTooDeep bool
	Heads       []AttributedHead
	Predicates  []CloseHeadFact
	Branches    []CloseBranchFact
	Merges      []MergedPullRequest
	Linked      []CloseMergeFacts
	Landings    []CloseMergeFacts
	Merged      []MergedPullRequest
	Holds       []CloseHoldFact
	Containment []CloseContainmentFact
}

// CloseSnapshot holds stored close facts and, when an edit is proposed, the proposed basis view
// read from the same SQL statement snapshot.
type CloseSnapshot struct {
	Found    bool
	Stored   CloseFacts
	Proposed *CloseFacts
}

// ReadCloseFacts reads in one SQL statement snapshot the stored facts a close's decision reads:
// the issue's resolved repository, its heads (headsAttributedQuery), its own merges
// (mergeOfIssueQuery), its linked merges and each fact queries names, together with the view the
// edit of a closing write proposes. The proposed repository starts from the issue's proposed
// repository and parent and walks the stored rows of its ancestors, so a proposed parent whose
// chain returns to the issue reads the issue's stored parent there. Its heads and linked merges
// are recomputed against the proposed repository, parent and links, while the facts whose keys do
// not change are read from the same stored rows. Its Holds add the ancestry of each result commit
// of queries.Commits against each candidate merge in the proposed linked merges, and its
// Containment the stored containment between those candidates. A walked landing set's further
// landings, their ancestry and each result commit's ancestry against candidate merges are read
// with it wherever LandingHolds asks its lookup, so a landing stored after key selection is
// answered in the same snapshot and an unanswered pair is returned as absent. Branches also hold
// the stored membership of each result commit of queries.Commits on the base branch of each
// walked landing.
func ReadCloseFacts(ctx context.Context, q store.Queryer, issue string, queries CloseFactQueries) (CloseSnapshot, error) {
	statement, args := CloseFactsStatement(issue, queries)
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return CloseSnapshot{}, fmt.Errorf("read the stored facts of %s's checks: %w", issue, err)
	}
	defer rows.Close()
	var read []CloseFactsRow
	for rows.Next() {
		var row CloseFactsRow
		if err := rows.Scan(row.ScanTargets()...); err != nil {
			return CloseSnapshot{}, fmt.Errorf("read the stored facts of %s's checks: %w", issue, err)
		}
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		return CloseSnapshot{}, fmt.Errorf("read the stored facts of %s's checks: %w", issue, err)
	}
	return CloseSnapshotOf(read), nil
}

// CloseFactsStatement is the statement ReadCloseFacts runs for issue and queries, with its
// arguments, for a caller that reads more columns in the same statement snapshot. Each of its rows
// begins with the columns CloseFactsRow.ScanTargets scans.
func CloseFactsStatement(issue string, queries CloseFactQueries) (string, []any) {
	keys := closeKeysOf(queries)
	args := []any{issue, keys.headRepos, keys.headCommits, keys.branchRepos, keys.branches, keys.branchCommits,
		keys.landingRepos, keys.landingBranches, keys.landingMerges, keys.mergedRepos, keys.mergedNumbers,
		keys.holdRepos, keys.holdCommits, keys.holdMerges, keys.heldRepos, keys.heldCommits, keys.heldMerges,
		keys.commits, int32(queries.Depth)}
	if queries.Edit == nil {
		return closeFactsStoredQuery, args
	}
	links := []string{}
	if queries.Edit.Links != nil {
		links = *queries.Edit.Links
	}
	args = append(args, queries.Edit.NamesRepo, queries.Edit.Repo, queries.Edit.NamesParent, queries.Edit.Parent, queries.Edit.Links != nil, links)
	return closeFactsWithProposedQuery, args
}

// CloseFactsRow is one row of CloseFactsStatement: the stored view, or the view the edit proposes.
type CloseFactsRow struct {
	Proposed bool
	Facts    CloseFacts
}

// ScanTargets are the scan targets of the columns CloseFactsStatement begins each row with.
func (r *CloseFactsRow) ScanTargets() []any {
	return []any{&r.Proposed, &r.Facts.Repo, &r.Facts.RepoTooDeep, &r.Facts.Heads, &r.Facts.Predicates,
		&r.Facts.Branches, &r.Facts.Merges, &r.Facts.Linked, &r.Facts.Landings, &r.Facts.Merged, &r.Facts.Holds,
		&r.Facts.Containment}
}

// CloseSnapshotOf is the snapshot that the rows of one CloseFactsStatement read: the proposed view
// takes the stored view's facts whose keys the edit does not change.
func CloseSnapshotOf(rows []CloseFactsRow) CloseSnapshot {
	var snapshot CloseSnapshot
	for _, row := range rows {
		if row.Proposed {
			proposed := row.Facts
			snapshot.Proposed = &proposed
		} else {
			snapshot.Found = true
			snapshot.Stored = row.Facts
		}
	}
	if snapshot.Proposed != nil && snapshot.Found {
		snapshot.Proposed.Predicates = snapshot.Stored.Predicates
		snapshot.Proposed.Branches = snapshot.Stored.Branches
		snapshot.Proposed.Merges = snapshot.Stored.Merges
		snapshot.Proposed.Landings = snapshot.Stored.Landings
		snapshot.Proposed.Merged = snapshot.Stored.Merged
		snapshot.Proposed.Holds = slices.Concat(snapshot.Stored.Holds, snapshot.Proposed.Holds)
		snapshot.Proposed.Containment = slices.Concat(snapshot.Stored.Containment, snapshot.Proposed.Containment)
	}
	return snapshot
}

type closeKeys struct {
	headRepos, headCommits                       []string
	branchRepos, branches, branchCommits         []string
	landingRepos, landingBranches, landingMerges []string
	mergedRepos                                  []string
	mergedNumbers                                []int32
	holdRepos, holdCommits, holdMerges           []string
	heldRepos, heldCommits, heldMerges           []string
	commits                                      []string
}

func closeKeysOf(queries CloseFactQueries) closeKeys {
	keys := closeKeys{
		headRepos: make([]string, 0, len(queries.Heads)), headCommits: make([]string, 0, len(queries.Heads)),
		branchRepos: make([]string, 0, len(queries.Branches)), branches: make([]string, 0, len(queries.Branches)),
		branchCommits: make([]string, 0, len(queries.Branches)),
		landingRepos:  make([]string, 0, len(queries.Landings)), landingBranches: make([]string, 0, len(queries.Landings)),
		landingMerges: make([]string, 0, len(queries.Landings)),
		mergedRepos:   make([]string, 0, len(queries.Merged)), mergedNumbers: make([]int32, 0, len(queries.Merged)),
		commits: make([]string, 0, len(queries.Commits)),
	}
	keys.holdRepos, keys.holdCommits, keys.holdMerges = closeHoldKeysOf(queries.Holds)
	keys.heldRepos, keys.heldCommits, keys.heldMerges = closeHoldKeysOf(queries.Held)
	commits := make(map[string]bool, len(queries.Commits))
	for _, commit := range queries.Commits {
		if !commits[commit] {
			commits[commit] = true
			keys.commits = append(keys.commits, commit)
		}
	}
	heads := make(map[CloseHeadQuery]bool, len(queries.Heads))
	for _, key := range queries.Heads {
		key.Repo = strings.ToLower(key.Repo)
		if !heads[key] {
			heads[key] = true
			keys.headRepos, keys.headCommits = append(keys.headRepos, key.Repo), append(keys.headCommits, key.Commit)
		}
	}
	branches := make(map[CloseBranchQuery]bool, len(queries.Branches))
	for _, key := range queries.Branches {
		key.Repo = strings.ToLower(key.Repo)
		if !branches[key] {
			branches[key] = true
			keys.branchRepos, keys.branches, keys.branchCommits = append(keys.branchRepos, key.Repo), append(keys.branches, key.Branch), append(keys.branchCommits, key.Commit)
		}
	}
	landings := make(map[CloseLandingQuery]bool, len(queries.Landings))
	for _, key := range queries.Landings {
		key.Repo = strings.ToLower(key.Repo)
		if !landings[key] {
			landings[key] = true
			keys.landingRepos, keys.landingBranches, keys.landingMerges = append(keys.landingRepos, key.Repo), append(keys.landingBranches, key.Branch), append(keys.landingMerges, key.Merge)
		}
	}
	merged := make(map[CloseMergedQuery]bool, len(queries.Merged))
	for _, key := range queries.Merged {
		key.Repo = strings.ToLower(key.Repo)
		if !merged[key] {
			merged[key] = true
			keys.mergedRepos, keys.mergedNumbers = append(keys.mergedRepos, key.Repo), append(keys.mergedNumbers, int32(key.Number))
		}
	}
	return keys
}

func closeHoldKeysOf(queries []CloseHoldQuery) (repos, commits, merges []string) {
	repos, commits, merges = make([]string, 0, len(queries)), make([]string, 0, len(queries)), make([]string, 0, len(queries))
	held := make(map[CloseHoldQuery]bool, len(queries))
	for _, key := range queries {
		key.Repo = strings.ToLower(key.Repo)
		if !held[key] {
			held[key] = true
			repos, commits, merges = append(repos, key.Repo), append(commits, key.Commit), append(merges, key.Merge)
		}
	}
	return repos, commits, merges
}

func landingHoldsSQL(head, merge, lookup string) string {
	return "(" + merge + " <> '' and (" + head + " = " + merge + " or " + lookup + "))"
}

func landingAsksSQL(head, merge string) string {
	return "(" + merge + " <> '' and " + head + " <> " + merge + ")"
}

func containmentEdgesSQL(holds, repo, merges string) string {
	return holds + ".repo = " + repo + " and " + holds + ".holds and " + holds + ".commit_sha <> " + holds + ".merge_sha and " +
		holds + ".commit_sha = any(" + merges + ") and " + holds + ".merge_sha = any(" + merges + ")"
}

func landedCommitOf(through, joiner, merge string) string {
	return "(case when " + through + " then " + joiner + " else " + merge + " end)"
}

var (
	landedRowCommit  = landedCommitOf("j.number is not null", "coalesce(j.delivered_merge, '')", "coalesce(h.merge_commit_sha, '')")
	landedPullCommit = landedCommitOf("(element.pull->>'MergedThrough')::boolean", "element.pull->>'JoinerCommit'", "element.pull->>'MergeCommitSHA'")
)

const closeHeadsCTE = `close_heads ("Repo", "Number", "HeadSHA", "HeadRef", "BaseRef", "MergeCommitSHA", "Open", "CheckedAt", "EventAt",
			"LinkedRepo", "PullRepo", "MergedAt", "AttributionRule", "MergeRank", "InRepo", "CIReadWholeSHA", "CIReadWholeAsks", "ListCut") as (
			`

var closeLinkedCTE = `close_linked as (
			select merged.linked_repo as repo,
				jsonb_agg(to_jsonb(merged) - 'linked_repo'
					order by merged."MergedAt" desc nulls last, merged."Number" desc, merged."Repo") as pulls
			from (
				select distinct l.repo, ` + mergedColumns + `
				from linked_pulls l
				` + linkedHeadJoin + `
				` + store.PullRequestMergeTargetJoin + `
				where h.state = 'merged'
			) merged (linked_repo, ` + mergedNames + `)
			group by merged.linked_repo
		)`

const closeLinkedJSON = `coalesce((select jsonb_agg(to_jsonb(l) order by listed.url, l.repo)
				from close_linked l cross join lateral (select min(link.url) as url from linked_pulls link where link.repo = l.repo) listed), '[]'::jsonb)`

const closeHeadsJSON = `coalesce((select jsonb_agg(to_jsonb(h) order by greatest(h."CheckedAt", h."EventAt") desc nulls last, h."Number" desc, h."Repo", h."PullRepo") from close_heads h), '[]'::jsonb)`

var closeContainmentCTE = `close_containment as (
			select candidates.repo, candidates.merges, coalesce((
				select jsonb_agg(jsonb_build_array(stored.commit_sha, stored.merge_sha) order by stored.commit_sha, stored.merge_sha)
				from commit_holds stored
				where ` + containmentEdgesSQL("stored", "candidates.repo", "candidates.merges") + `
			), '[]'::jsonb) as edges
			from (
				select repo, array_agg(distinct merge_sha order by merge_sha) as merges
				from close_candidates where coalesce(merge_sha, '') <> '' group by repo
			) candidates
		)`

const closeContainmentJSON = `coalesce((select jsonb_agg(jsonb_build_object('repo', c.repo, 'merges', c.merges, 'edges', c.edges) order by c.repo) from close_containment c), '[]'::jsonb)`

var closeFactsStoredHead = `with recursive ` + linkedPullRequestTerms() + `,
		`

var closeFactsStoredTail = `,
		` + closeHeadsCTE + headsAttributedQuery + `
		), close_own as (select * from (` + mergeOfIssueQuery + `) own (` + mergedNames + `)),
		` + closeLinkedCTE + `,
		close_predicates as (
			select key.repo, key.commit,
				count(h.repo) > 0 as stored,
				coalesce(bool_or(not h.attribution_complete and h.issue_key is distinct from $1::text), false) as unattributed
			from unnest($2::text[], $3::text[]) key(repo, commit)
			left join pull_request_heads h on lower(h.repo) = lower(key.repo) and h.head_sha = key.commit and h.state in ('open', 'merged')
			group by key.repo, key.commit
		), close_walk (repo, branch, merge_sha, depth) as (
			select key.repo, key.branch, key.merge_sha, 1
			from unnest($7::text[], $8::text[], $9::text[]) key(repo, branch, merge_sha)
			union
			select walk.repo, h.base_ref, ` + landedRowCommit + `, walk.depth + 1
			from close_walk walk
			join pull_request_heads h on lower(h.repo) = walk.repo and h.head_ref = walk.branch and h.state = 'merged'
			` + store.PullRequestMergeTargetJoin + `
			left join commit_holds stored on stored.repo = walk.repo and stored.commit_sha = h.head_sha and stored.merge_sha = walk.merge_sha
			left join unnest($15::text[], $16::text[], $17::text[]) held(repo, commit, merge_sha)
				on held.repo = walk.repo and held.commit = h.head_sha and held.merge_sha = walk.merge_sha
			where walk.depth < $19::int and coalesce(h.base_ref, '') <> ''
				and ` + landingHoldsSQL("h.head_sha", "walk.merge_sha", "stored.holds or held.commit is not null") + `
		), close_walked as (
			select distinct repo, branch, merge_sha from close_walk
		), close_landed as (
			select walk.repo, walk.merge_sha, h.head_sha, ` + landedRowCommit + ` as landed, coalesce(h.base_ref, '') as base_ref
			from close_walked walk
			join pull_request_heads h on lower(h.repo) = walk.repo and h.head_ref = walk.branch and h.state = 'merged'
			` + store.PullRequestMergeTargetJoin + `
		), close_branches as (
			select key.repo, key.branch, key.commit, stored.on_branch, stored.checked_at
			from (
				select key.repo, key.branch, key.commit from unnest($4::text[], $5::text[], $6::text[]) key(repo, branch, commit)
				union
				select landed.repo, landed.base_ref, result.commit
				from close_landed landed cross join unnest($18::text[]) result(commit)
				where landed.base_ref <> ''
			) key
			left join branch_commits stored on stored.repo = lower(key.repo) and stored.branch = key.branch and stored.sha = key.commit
		), close_landings as (
			select key.repo, key.branch, coalesce(jsonb_agg(to_jsonb(landing)
				order by landing."MergedAt" desc nulls last, landing."Number" desc, landing."Repo")
				filter (where landing."Repo" is not null), '[]'::jsonb) as pulls
			from (select distinct repo, branch from close_walked) key
			left join lateral (
				select ` + mergedColumns + ` from pull_request_heads h
				` + store.PullRequestMergeTargetJoin + `
				where lower(h.repo) = key.repo and h.head_ref = key.branch and h.state = 'merged'
			) landing (` + mergedNames + `) on true
			group by key.repo, key.branch
		), close_merged as (
			select merged.*
			from unnest($10::text[], $11::int[]) key(repo, number)
			join lateral (
				select ` + mergedColumns + ` from pull_request_heads h
				` + store.PullRequestMergeTargetJoin + `
				where lower(h.repo) = lower(key.repo) and h.number = key.number and h.state = 'merged'
			) merged (` + mergedNames + `) on true
		), close_candidates as (
			select lower(own."Repo") as repo, ` + landedCommitOf(`own."MergedThrough"`, `own."JoinerCommit"`, `own."MergeCommitSHA"`) + ` as merge_sha
			from close_own own
			union
			select lower(element.pull->>'Repo'), ` + landedPullCommit + `
			from close_linked linked cross join lateral jsonb_array_elements(linked.pulls) element(pull)
			union
			select repo, landed from close_landed
		), close_holds as (
			select wanted.repo, wanted.commit_sha, wanted.merge_sha, stored.holds
			from (
				select key.repo, key.commit as commit_sha, key.merge_sha
				from unnest($12::text[], $13::text[], $14::text[]) key(repo, commit, merge_sha)
				union
				select landed.repo, landed.head_sha, landed.merge_sha from close_landed landed where ` + landingAsksSQL("landed.head_sha", "landed.merge_sha") + `
				union
				select candidate.repo, result.commit, candidate.merge_sha
				from close_candidates candidate cross join unnest($18::text[]) result(commit)
				where ` + landingAsksSQL("result.commit", "candidate.merge_sha") + `
			) wanted
			left join commit_holds stored
				on stored.repo = wanted.repo and stored.commit_sha = wanted.commit_sha and stored.merge_sha = wanted.merge_sha
		), ` + closeContainmentCTE + `
		select false, ` + refs.IssueRepoResolved + `, ` + refs.IssueRepoTooDeep + `,
			` + closeHeadsJSON + `,
			coalesce((select jsonb_agg(to_jsonb(p)) from close_predicates p), '[]'::jsonb),
			coalesce((select jsonb_agg(to_jsonb(b)) from close_branches b), '[]'::jsonb),
			coalesce((select jsonb_agg(to_jsonb(m) order by m."MergedAt" desc nulls last, m."Number" desc, m."Repo") from close_own m), '[]'::jsonb),
			` + closeLinkedJSON + `,
			coalesce((select jsonb_agg(to_jsonb(l)) from close_landings l), '[]'::jsonb),
			coalesce((select jsonb_agg(to_jsonb(m) order by m."Repo", m."Number") from close_merged m), '[]'::jsonb),
			coalesce((select jsonb_agg(to_jsonb(held)) from close_holds held), '[]'::jsonb),
			` + closeContainmentJSON + `
		from issues i ` + refs.IssueRepoJoin + ` where i.key = $1`

var closeFactsProposedHead = `with recursive projected as (
			select key, project_key, priority,
				case when $20::boolean then $21::text else repo end as repo,
				case when $22::boolean then $23::text else parent_key end as parent_key
			from issues where key = $1
		), ` + refs.IssueChainTerm("proposed_chain", "projected i") + `,
		` + refs.IssueRepoTermsOn("proposed_chain") + `,
		` + linkedPullsTerm(storedIssueLinkURLs+` and not $24::boolean
			union all
			select unnest($25::text[]) where $24::boolean`,
	"join projected i on i.key = $1 "+refs.IssueRepoJoin, "not "+attributionNamed("link.repo")) + `,
		`

var closeFactsProposedTail = `,
		` + closeHeadsCTE + headsAttributedQuery + `
		), ` + closeLinkedCTE + `,
		close_candidates as (
			select distinct lower(element.pull->>'Repo') as repo, ` + landedPullCommit + ` as merge_sha
			from close_linked linked cross join lateral jsonb_array_elements(linked.pulls) element(pull)
		), close_holds as (
			select wanted.repo, wanted.commit_sha, wanted.merge_sha, stored.holds
			from (
				select candidate.repo, result.commit as commit_sha, candidate.merge_sha
				from close_candidates candidate cross join unnest($18::text[]) result(commit)
				where ` + landingAsksSQL("result.commit", "candidate.merge_sha") + `
			) wanted
			left join commit_holds stored
				on stored.repo = wanted.repo and stored.commit_sha = wanted.commit_sha and stored.merge_sha = wanted.merge_sha
		), ` + closeContainmentCTE + `
		select true, ` + refs.IssueRepoResolved + `, ` + refs.IssueRepoTooDeep + `,
			` + closeHeadsJSON + `,
			'[]'::jsonb, '[]'::jsonb, '[]'::jsonb,
			` + closeLinkedJSON + `,
			'[]'::jsonb, '[]'::jsonb,
			coalesce((select jsonb_agg(to_jsonb(held)) from close_holds held), '[]'::jsonb),
			` + closeContainmentJSON + `
		from projected i ` + refs.IssueRepoJoin

var (
	closeFactsStoredQuery       = closeFactsStoredHead + storedHeadsRelation + closeFactsStoredTail
	closeFactsWithProposedQuery = "(" + closeFactsStoredQuery + ")\nunion all\n(" + closeFactsProposedHead + storedHeadsRelation + closeFactsProposedTail + ")"
)
