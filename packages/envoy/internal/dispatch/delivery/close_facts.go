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

// CloseHeadQuery identifies a result commit whose discovery affected a check.
type CloseHeadQuery struct {
	Repo, Commit string
}

// CloseBranchQuery identifies mutable branch membership used to place a result.
type CloseBranchQuery struct {
	Repo, Branch, Commit string
}

// CloseLandingQuery identifies the landings a merge selection read.
type CloseLandingQuery struct {
	Repo, Branch string
}

// CloseBasisEdit describes the repository, parent and links proposed by a closing write.
type CloseBasisEdit struct {
	Repo, Parent           *string
	NamesRepo, NamesParent bool
	Links                  *[]string
}

// CloseFactQueries names the mutable facts used by an issue's passing checks.
type CloseFactQueries struct {
	Heads    []CloseHeadQuery
	Branches []CloseBranchQuery
	Landings []CloseLandingQuery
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

// CloseFacts holds mutable close evidence read from one statement snapshot. RepoTooDeep reports
// that the issue's parent chain passes its repository bound, so Repo is no repository the issue
// resolves to.
type CloseFacts struct {
	Repo        *string
	RepoTooDeep bool
	Heads       []AttributedHead
	Predicates  []CloseHeadFact
	Branches    []CloseBranchFact
	Merges      []MergedPullRequest
	Linked      []CloseMergeFacts
	Landings    []CloseMergeFacts
}

// CloseSnapshot holds stored close facts and, when an edit is proposed, the proposed basis view
// read from the same SQL statement snapshot.
type CloseSnapshot struct {
	Found    bool
	Stored   CloseFacts
	Proposed *CloseFacts
}

// ReadCloseFacts reads the stored basis, the basis a closing write proposes, and all requested
// mutable facts in one SQL statement snapshot. The proposed repository starts from the issue's
// proposed repository and parent and walks the stored rows of its ancestors, so a proposed parent
// whose chain returns to the issue reads the issue's stored parent there. answers is what a
// read-only caller's request learned from GitHub and stored nowhere (HeadAnswers): the statement
// reads the stored rows with them laid on, as a writer reads the rows its own read stored. A caller
// that confirms against durable storage passes none. Fixed-commit ancestry and the process's
// default-branch cache are not read here.
func ReadCloseFacts(ctx context.Context, q store.Queryer, issue string, queries CloseFactQueries, answers HeadAnswers) (CloseSnapshot, error) {
	headRepos, commits := make([]string, 0, len(queries.Heads)), make([]string, 0, len(queries.Heads))
	seenHeads := make(map[CloseHeadQuery]bool, len(queries.Heads))
	for _, key := range queries.Heads {
		key.Repo = strings.ToLower(key.Repo)
		if seenHeads[key] {
			continue
		}
		seenHeads[key] = true
		headRepos, commits = append(headRepos, key.Repo), append(commits, key.Commit)
	}
	branchRepos, branches, branchCommits := make([]string, 0, len(queries.Branches)), make([]string, 0, len(queries.Branches)), make([]string, 0, len(queries.Branches))
	seenBranches := make(map[CloseBranchQuery]bool, len(queries.Branches))
	for _, key := range queries.Branches {
		key.Repo = strings.ToLower(key.Repo)
		if seenBranches[key] {
			continue
		}
		seenBranches[key] = true
		branchRepos, branches, branchCommits = append(branchRepos, key.Repo), append(branches, key.Branch), append(branchCommits, key.Commit)
	}
	landingRepos, landingBranches := make([]string, 0, len(queries.Landings)), make([]string, 0, len(queries.Landings))
	seenLandings := make(map[CloseLandingQuery]bool, len(queries.Landings))
	for _, key := range queries.Landings {
		key.Repo = strings.ToLower(key.Repo)
		if seenLandings[key] {
			continue
		}
		seenLandings[key] = true
		landingRepos, landingBranches = append(landingRepos, key.Repo), append(landingBranches, key.Branch)
	}

	args := []any{issue, headRepos, commits, branchRepos, branches, branchCommits, landingRepos, landingBranches}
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
		return CloseSnapshot{}, fmt.Errorf("read the stored facts of %s's passing checks: %w", issue, err)
	}
	defer rows.Close()

	var snapshot CloseSnapshot
	for rows.Next() {
		var proposed bool
		var answer CloseFacts
		if err := rows.Scan(&proposed, &answer.Repo, &answer.RepoTooDeep, &answer.Heads, &answer.Predicates,
			&answer.Branches, &answer.Merges, &answer.Linked, &answer.Landings); err != nil {
			return CloseSnapshot{}, fmt.Errorf("read the stored facts of %s's passing checks: %w", issue, err)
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
		return CloseSnapshot{}, fmt.Errorf("read the stored facts of %s's passing checks: %w", issue, err)
	}
	if snapshot.Proposed != nil && snapshot.Found {
		snapshot.Proposed.Predicates = snapshot.Stored.Predicates
		snapshot.Proposed.Branches = snapshot.Stored.Branches
		snapshot.Proposed.Merges = snapshot.Stored.Merges
		snapshot.Proposed.Landings = snapshot.Stored.Landings
	}
	return snapshot, nil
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
			from unnest($7::text[], $8::text[]) key(repo, branch)
			left join pull_request_heads h on lower(h.repo) = lower(key.repo) and h.head_ref = key.branch and h.state = 'merged'
			group by key.repo, key.branch
		)
		select false, ` + refs.IssueRepoResolved + `, ` + refs.IssueRepoTooDeep + `,
			` + closeHeadsJSON + `,
			coalesce((select jsonb_agg(to_jsonb(p)) from close_predicates p), '[]'::jsonb),
			coalesce((select jsonb_agg(to_jsonb(b)) from close_branches b), '[]'::jsonb),
			coalesce((select jsonb_agg(jsonb_build_object('Repo', m.repo, 'Number', m.number, 'BaseRef', m.base_ref,
				'HeadSHA', m.head_sha, 'MergeCommitSHA', m.merge_commit_sha, 'MergedAt', m.merged_at, 'AttributionRule', m.attribution_rule)
				order by m.merged_at desc nulls last, m.number desc, m.repo) from close_own m), '[]'::jsonb),
			coalesce((select jsonb_agg(to_jsonb(l)) from close_linked l), '[]'::jsonb),
			coalesce((select jsonb_agg(to_jsonb(l)) from close_landings l), '[]'::jsonb)
		from issues i ` + refs.IssueRepoJoin + ` where i.key = $1`

var closeFactsProposedHead = `with recursive projected as (
			select key, project_key, priority,
				case when $9::boolean then $10::text else repo end as repo,
				case when $11::boolean then $12::text else parent_key end as parent_key
			from issues where key = $1
		), ` + refs.IssueChainTerm("proposed_chain", "projected i") + `,
		` + refs.IssueRepoTermsOn("proposed_chain") + `,
		` + linkedPullsTerm(storedIssueLinkURLs+` and not $13::boolean
			union all
			select unnest($14::text[]) where $13::boolean`,
	"join projected i on i.key = $1 "+refs.IssueRepoJoin, "not "+attributionHeld("link.repo")) + `,
		`

var closeFactsProposedTail = `,
		` + closeHeadsCTE + headsAttributedQuery + `
		), ` + closeLinkedCTE + `
		select true, ` + refs.IssueRepoResolved + `, ` + refs.IssueRepoTooDeep + `,
			` + closeHeadsJSON + `,
			'[]'::jsonb, '[]'::jsonb, '[]'::jsonb,
			coalesce((select jsonb_agg(to_jsonb(l)) from close_linked l), '[]'::jsonb),
			'[]'::jsonb
		from projected i ` + refs.IssueRepoJoin

var (
	closeFactsStoredAnswers   = answeredHeadsRelation(9, "")
	closeFactsProposedAnswers = answeredHeadsRelation(15, "")

	closeFactsStoredQuery               = closeFactsStoredHead + storedHeadsRelation + closeFactsStoredTail
	closeFactsWithProposedQuery         = "(" + closeFactsStoredQuery + ")\nunion all\n(" + closeFactsProposedHead + storedHeadsRelation + closeFactsProposedTail + ")"
	closeFactsAnsweredQuery             = closeFactsStoredHead + closeFactsStoredAnswers + closeFactsStoredTail
	closeFactsAnsweredWithProposedQuery = "(" + closeFactsStoredHead + closeFactsProposedAnswers + closeFactsStoredTail + ")\nunion all\n(" +
		closeFactsProposedHead + closeFactsProposedAnswers + closeFactsProposedTail + ")"
)
