package delivery

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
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
// proposed view the same statement reads.
type CloseFactQueries struct {
	Heads    []CloseHeadQuery
	Branches []CloseBranchQuery
	Landings []CloseLandingQuery
	Merged   []CloseMergedQuery
	Holds    []CloseHoldQuery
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

// CloseHoldFact is one stored answer of whether Commit's history holds Merge (commit_holds).
type CloseHoldFact struct {
	Repo   string `json:"repo"`
	Commit string `json:"commit_sha"`
	Merge  string `json:"merge_sha"`
	Holds  bool   `json:"holds"`
}

// Answer returns the stored answer as a HoldAnswer.
func (fact CloseHoldFact) Answer() HoldAnswer {
	return holdAnswerOf(fact.Holds)
}

// CloseFacts holds one view of a close's stored facts, read from one statement snapshot.
// RepoTooDeep reports that the issue's parent chain passes its repository bound, so Repo is no
// repository the issue resolves to. Merged holds the merged row of each CloseFactQueries.Merged
// key that storage holds, and Holds each stored ancestry answer that a CloseFactQueries.Holds key
// names or that a landing of a CloseFactQueries.Landings key with a merge commit asks of its head.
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
// chain returns to the issue reads the issue's stored parent there; every other fact of the
// proposed view is the stored view's. The ancestry of each landing of a landing key with a merge
// commit is read with the landing, so a landing stored after the keys were chosen is answered in
// the same snapshot. answers is laid on the stored rows as a writer reads the rows its own read
// stored (HeadAnswers): a dry run passes the answers its read would have stored as a writer, and
// a close passes none.
func ReadCloseFacts(ctx context.Context, q store.Queryer, issue string, queries CloseFactQueries, answers HeadAnswers) (CloseSnapshot, error) {
	keys := closeKeysOf(queries)
	args := []any{issue, keys.headRepos, keys.headCommits, keys.branchRepos, keys.branches, keys.branchCommits,
		keys.landingRepos, keys.landingBranches, keys.landingMerges, keys.mergedRepos, keys.mergedNumbers,
		keys.holdRepos, keys.holdCommits, keys.holdMerges}
	if queries.Edit != nil {
		links := []string{}
		if queries.Edit.Links != nil {
			links = *queries.Edit.Links
		}
		args = append(args, queries.Edit.NamesRepo, queries.Edit.Repo, queries.Edit.NamesParent, queries.Edit.Parent, queries.Edit.Links != nil, links)
	}
	answered := !answers.empty()
	if answered {
		args = append(args, answers.args()...)
	}
	var rows pgx.Rows
	var err error
	switch {
	case answered && queries.Edit != nil:
		rows, err = q.Query(ctx, closeFactsAnsweredWithProposedQuery, args...)
	case answered:
		rows, err = q.Query(ctx, closeFactsAnsweredQuery, args...)
	case queries.Edit != nil:
		rows, err = q.Query(ctx, closeFactsWithProposedQuery, args...)
	default:
		rows, err = q.Query(ctx, closeFactsStoredQuery, args...)
	}
	if err != nil {
		return CloseSnapshot{}, fmt.Errorf("read the stored facts of %s's checks: %w", issue, err)
	}
	defer rows.Close()

	var snapshot CloseSnapshot
	for rows.Next() {
		var proposed bool
		var answer CloseFacts
		if err := rows.Scan(&proposed, &answer.Repo, &answer.RepoTooDeep, &answer.Heads, &answer.Predicates,
			&answer.Branches, &answer.Merges, &answer.Linked, &answer.Landings, &answer.Merged, &answer.Holds); err != nil {
			return CloseSnapshot{}, fmt.Errorf("read the stored facts of %s's checks: %w", issue, err)
		}
		if proposed {
			proposedFacts := answer
			snapshot.Proposed = &proposedFacts
		} else {
			snapshot.Found = true
			snapshot.Stored = answer
		}
	}
	if err := rows.Err(); err != nil {
		return CloseSnapshot{}, fmt.Errorf("read the stored facts of %s's checks: %w", issue, err)
	}
	if snapshot.Proposed != nil && snapshot.Found {
		snapshot.Proposed.Predicates = snapshot.Stored.Predicates
		snapshot.Proposed.Branches = snapshot.Stored.Branches
		snapshot.Proposed.Merges = snapshot.Stored.Merges
		snapshot.Proposed.Landings = snapshot.Stored.Landings
		snapshot.Proposed.Merged = snapshot.Stored.Merged
		snapshot.Proposed.Holds = snapshot.Stored.Holds
	}
	return snapshot, nil
}

type closeKeys struct {
	headRepos, headCommits                       []string
	branchRepos, branches, branchCommits         []string
	landingRepos, landingBranches, landingMerges []string
	mergedRepos                                  []string
	mergedNumbers                                []int32
	holdRepos, holdCommits, holdMerges           []string
}

func closeKeysOf(queries CloseFactQueries) closeKeys {
	keys := closeKeys{
		headRepos: make([]string, 0, len(queries.Heads)), headCommits: make([]string, 0, len(queries.Heads)),
		branchRepos: make([]string, 0, len(queries.Branches)), branches: make([]string, 0, len(queries.Branches)),
		branchCommits: make([]string, 0, len(queries.Branches)),
		landingRepos:  make([]string, 0, len(queries.Landings)), landingBranches: make([]string, 0, len(queries.Landings)),
		landingMerges: make([]string, 0, len(queries.Landings)),
		mergedRepos:   make([]string, 0, len(queries.Merged)), mergedNumbers: make([]int32, 0, len(queries.Merged)),
		holdRepos: make([]string, 0, len(queries.Holds)), holdCommits: make([]string, 0, len(queries.Holds)),
		holdMerges: make([]string, 0, len(queries.Holds)),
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
	holds := make(map[CloseHoldQuery]bool, len(queries.Holds))
	for _, key := range queries.Holds {
		key.Repo = strings.ToLower(key.Repo)
		if !holds[key] {
			holds[key] = true
			keys.holdRepos, keys.holdCommits, keys.holdMerges = append(keys.holdRepos, key.Repo), append(keys.holdCommits, key.Commit), append(keys.holdMerges, key.Merge)
		}
	}
	return keys
}

const closeHeadsCTE = `close_heads ("Repo", "Number", "HeadSHA", "HeadRef", "BaseRef", "MergeCommitSHA", "Open", "CheckedAt", "EventAt",
			"LinkedRepo", "PullRepo", "MergedAt", "AttributionRule", "MergeRank", "InRepo", "CIReadWholeSHA") as (
			`

var closeLinkedCTE = `close_linked as (
			select merged.linked_repo as repo,
				jsonb_agg(jsonb_build_object(
					'Repo', merged.repo, 'Number', merged.number, 'BaseRef', merged.base_ref, 'HeadSHA', merged.head_sha,
					'MergeCommitSHA', merged.merge_commit_sha, 'MergedAt', merged.merged_at, 'AttributionRule', merged.attribution_rule)
					order by merged.merged_at desc nulls last, merged.number desc, merged.repo) as pulls
			from (
				select distinct l.repo as linked_repo, h.repo, h.number, h.base_ref, h.head_sha,
					h.merge_commit_sha, h.merged_at, h.attribution_rule
				from linked_pulls l
				` + linkedHeadJoin + `
				where h.state = 'merged'
			) merged
			group by merged.linked_repo
		)`

const closeLinkedJSON = `coalesce((select jsonb_agg(to_jsonb(l) order by listed.url, l.repo)
				from close_linked l cross join lateral (select min(link.url) as url from linked_pulls link where link.repo = l.repo) listed), '[]'::jsonb)`

const closeHeadsJSON = `coalesce((select jsonb_agg(to_jsonb(h) order by greatest(h."CheckedAt", h."EventAt") desc nulls last, h."Number" desc, h."Repo", h."PullRepo") from close_heads h), '[]'::jsonb)`

var closeFactsStoredHead = `with recursive ` + linkedPullRequestTerms() + `,
		`

var closeFactsStoredTail = `,
		` + closeHeadsCTE + headsAttributedQuery + `
		), close_own as (` + mergeOfIssueQuery + `),
		` + closeLinkedCTE + `,
		close_predicates as (
			select key.repo, key.commit,
				count(h.repo) > 0 as stored,
				coalesce(bool_or(not h.attribution_complete and h.issue_key is distinct from $1::text), false) as unattributed
			from unnest($2::text[], $3::text[]) key(repo, commit)
			left join pull_request_heads h on lower(h.repo) = lower(key.repo) and h.head_sha = key.commit and h.state in ('open', 'merged')
			group by key.repo, key.commit
		), close_branches as (
			select key.repo, key.branch, key.commit, stored.on_branch, stored.checked_at
			from unnest($4::text[], $5::text[], $6::text[]) key(repo, branch, commit)
			left join branch_commits stored on stored.repo = lower(key.repo) and stored.branch = key.branch and stored.sha = key.commit
		), close_landings as (
			select key.repo, key.branch, coalesce(jsonb_agg(jsonb_build_object(
				'Repo', h.repo, 'Number', h.number, 'BaseRef', h.base_ref, 'HeadSHA', h.head_sha,
				'MergeCommitSHA', h.merge_commit_sha, 'MergedAt', h.merged_at, 'AttributionRule', h.attribution_rule)
				order by h.merged_at desc nulls last, h.number desc, h.repo) filter (where h.repo is not null), '[]'::jsonb) as pulls
			from (select distinct landing.repo, landing.branch from unnest($7::text[], $8::text[]) landing(repo, branch)) key
			left join pull_request_heads h on lower(h.repo) = lower(key.repo) and h.head_ref = key.branch and h.state = 'merged'
			group by key.repo, key.branch
		), close_merged as (
			select h.repo, h.number, h.base_ref, h.head_sha, h.merge_commit_sha, h.merged_at, h.attribution_rule
			from unnest($10::text[], $11::int[]) key(repo, number)
			join pull_request_heads h on lower(h.repo) = lower(key.repo) and h.number = key.number and h.state = 'merged'
		), close_holds as (
			select stored.repo, stored.commit_sha, stored.merge_sha, stored.holds
			from commit_holds stored
			join (
				select key.repo, key.commit, key.merge from unnest($12::text[], $13::text[], $14::text[]) key(repo, commit, merge)
				union
				select key.repo, h.head_sha, key.merge
				from unnest($7::text[], $8::text[], $9::text[]) key(repo, branch, merge)
				join pull_request_heads h on lower(h.repo) = lower(key.repo) and h.head_ref = key.branch and h.state = 'merged'
				where key.merge <> ''
			) wanted on stored.repo = wanted.repo and stored.commit_sha = wanted.commit and stored.merge_sha = wanted.merge
		)
		select false, ` + refs.IssueRepoResolved + `, ` + refs.IssueRepoTooDeep + `,
			` + closeHeadsJSON + `,
			coalesce((select jsonb_agg(to_jsonb(p)) from close_predicates p), '[]'::jsonb),
			coalesce((select jsonb_agg(to_jsonb(b)) from close_branches b), '[]'::jsonb),
			coalesce((select jsonb_agg(jsonb_build_object('Repo', m.repo, 'Number', m.number, 'BaseRef', m.base_ref,
				'HeadSHA', m.head_sha, 'MergeCommitSHA', m.merge_commit_sha, 'MergedAt', m.merged_at, 'AttributionRule', m.attribution_rule)
				order by m.merged_at desc nulls last, m.number desc, m.repo) from close_own m), '[]'::jsonb),
			` + closeLinkedJSON + `,
			coalesce((select jsonb_agg(to_jsonb(l)) from close_landings l), '[]'::jsonb),
			coalesce((select jsonb_agg(jsonb_build_object('Repo', m.repo, 'Number', m.number, 'BaseRef', m.base_ref,
				'HeadSHA', m.head_sha, 'MergeCommitSHA', m.merge_commit_sha, 'MergedAt', m.merged_at, 'AttributionRule', m.attribution_rule)
				order by m.repo, m.number) from close_merged m), '[]'::jsonb),
			coalesce((select jsonb_agg(to_jsonb(held)) from close_holds held), '[]'::jsonb)
		from issues i ` + refs.IssueRepoJoin + ` where i.key = $1`

var closeFactsProposedHead = `with recursive projected as (
			select key, project_key, priority,
				case when $15::boolean then $16::text else repo end as repo,
				case when $17::boolean then $18::text else parent_key end as parent_key
			from issues where key = $1
		), ` + refs.IssueChainTerm("proposed_chain", "projected i") + `,
		` + refs.IssueRepoTermsOn("proposed_chain") + `,
		` + linkedPullsTerm(storedIssueLinkURLs+` and not $19::boolean
			union all
			select unnest($20::text[]) where $19::boolean`,
	"join projected i on i.key = $1 "+refs.IssueRepoJoin, "not "+attributionHeld("link.repo")) + `,
		`

var closeFactsProposedTail = `,
		` + closeHeadsCTE + headsAttributedQuery + `
		), ` + closeLinkedCTE + `
		select true, ` + refs.IssueRepoResolved + `, ` + refs.IssueRepoTooDeep + `,
			` + closeHeadsJSON + `,
			'[]'::jsonb, '[]'::jsonb, '[]'::jsonb,
			` + closeLinkedJSON + `,
			'[]'::jsonb, '[]'::jsonb, '[]'::jsonb
		from projected i ` + refs.IssueRepoJoin

var (
	closeFactsStoredAnswers   = answeredHeadsRelation(15, "")
	closeFactsProposedAnswers = answeredHeadsRelation(21, "")

	closeFactsStoredQuery               = closeFactsStoredHead + storedHeadsRelation + closeFactsStoredTail
	closeFactsWithProposedQuery         = "(" + closeFactsStoredQuery + ")\nunion all\n(" + closeFactsProposedHead + storedHeadsRelation + closeFactsProposedTail + ")"
	closeFactsAnsweredQuery             = closeFactsStoredHead + closeFactsStoredAnswers + closeFactsStoredTail
	closeFactsAnsweredWithProposedQuery = "(" + closeFactsStoredHead + closeFactsProposedAnswers + closeFactsStoredTail + ")\nunion all\n(" +
		closeFactsProposedHead + closeFactsProposedAnswers + closeFactsProposedTail + ")"
)
