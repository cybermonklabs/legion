package refs

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const IssueDepthCap = 32

var issueDepthCapSQL = strconv.Itoa(IssueDepthCap)

func IssueAncestors(ctx context.Context, q store.Queryer, key string) ([]string, error) {
	ancestors := []string{}
	if key == "" {
		return ancestors, nil
	}
	if err := q.QueryRow(ctx, issueAncestorsStatement, key).Scan(&ancestors); err != nil {
		return nil, fmt.Errorf("read the ancestors of %s: %w", key, err)
	}
	return ancestors, nil
}

var issueAncestorsStatement = `select ` + IssueAncestorsTerm(`(select parent_key from issues where key = $1)`)

func IssueAncestorsTerm(parent string) string {
	return `(with recursive ancestors as (
			select p.key, p.parent_key, 1 as depth
			from issues p where p.key = ` + parent + `
			union
			select n.key, n.parent_key, a.depth + 1
			from issues n join ancestors a on n.key = a.parent_key
			where a.depth < ` + issueDepthCapSQL + `
		)
		select coalesce(array_agg(key order by depth), '{}') from ancestors)`
}

func IssueDescendants(ctx context.Context, q store.Queryer, who model.Actor, key string) ([]string, error) {
	descendants := []string{}
	if key == "" {
		return descendants, nil
	}
	if err := q.QueryRow(ctx, `
		with recursive descendants as (
			select c.key, 1 as depth from issues c where c.parent_key = $1
			  and `+VisibleKind("issue", "c.key", "$3")+`
			union
			select c.key, d.depth + 1
			from issues c join descendants d on c.parent_key = d.key
			where d.depth < $2 and `+VisibleKind("issue", "c.key", "$3")+`
		)
		select coalesce(array_agg(key order by key), '{}') from descendants
	`, key, IssueDepthCap, VisibilityArg(who)).Scan(&descendants); err != nil {
		return nil, fmt.Errorf("read the descendants of %s: %w", key, err)
	}
	return descendants, nil
}

type IssueDescendant struct {
	Key    string
	Parent string
	Status string
	Depth  int
}

func IssueDescendantRows(ctx context.Context, q store.Queryer, key string) ([]IssueDescendant, error) {
	return readIssueDescendantRows(ctx, q, key, issueDescendantRowsStatement, "")
}

func IssueInheritingDescendantRows(ctx context.Context, q store.Queryer, key string) ([]IssueDescendant, error) {
	return readIssueDescendantRows(ctx, q, key, issueInheritingDescendantRowsStatement, " that take its priority")
}

// IssueInheritingDescent is the recursive term, named term, of the descent from seeds to every
// issue under them that takes its priority from them, at any status and in any project: the
// children whose own priority is null, their children whose own priority is null, and so on. It
// stops below an issue that has a priority of its own and leaves that issue out, since it resolves
// to its own (J1 of dispatch://INFRA-5793), and it goes at most IssueDepthCap links down, the
// farthest IssuePriorityTerms' climb takes a priority, which bounds the walk whatever the rows hold.
// Each of seeds is a condition on the issue c, and the term holds each issue that meets one at
// depth 0, and each issue under one at its depth below it, with c.key, then extraColumns, more
// columns of c where it names any, then its depth. c.key is always the term's first column: the
// recursive arm joins each issue to its parent by it (c.parent_key = d.key), so the builder writes
// it itself and no caller can leave it out. Each seed is a select of its own, so a seed that
// repeats a partial index's predicate lets the planner read that index whole for it, and the
// issues under the seeds are read through issues_parent_key. It is a `union all`: an issue is
// reached only through its one parent, one link deeper than that parent, so the term holds no row
// twice unless two seeds hold one issue.
//
// It is the one descent by the priority-resolution rule: IssueInheritingDescendantRows descends
// through it from one issue, so the stop and the cap of a write's events are this text.
func IssueInheritingDescent(term, extraColumns string, seeds ...string) string {
	columns := `c.key`
	if extraColumns != "" {
		columns += `, ` + extraColumns
	}
	arms := make([]string, 0, len(seeds)+1)
	for _, seed := range seeds {
		arms = append(arms, `select `+columns+`, 0 as depth from issues c where `+seed)
	}
	arms = append(arms, `select `+columns+`, d.depth + 1
		from `+term+` d join issues c on c.parent_key = d.key
		where c.priority is null and d.depth < `+issueDepthCapSQL)
	return term + ` as (
		` + strings.Join(arms, `
		union all
		`) + `
	)`
}

const (
	issueDescendantColumns    = `c.parent_key, c.status, c.project_key, c.number`
	issueDescendantRowsAnswer = `
		select key, parent_key, status, depth from descendants
		where depth > 0
		order by depth, project_key, number
	`
)

var (
	issueDescendantRowsStatement = `
		with recursive descendants as (
			select c.key, ` + issueDescendantColumns + `, 1 as depth
			from issues c where c.parent_key = $1
			union
			select c.key, ` + issueDescendantColumns + `, d.depth + 1
			from issues c join descendants d on c.parent_key = d.key
			where d.depth < ` + issueDepthCapSQL + `
		)` + issueDescendantRowsAnswer
	issueInheritingDescendantRowsStatement = `
		with recursive ` + IssueInheritingDescent("descendants", issueDescendantColumns, "c.key = $1") +
		issueDescendantRowsAnswer
)

func readIssueDescendantRows(ctx context.Context, q store.Queryer, key, statement, what string) ([]IssueDescendant, error) {
	if key == "" {
		return []IssueDescendant{}, nil
	}
	rows, err := q.Query(ctx, statement, key)
	if err != nil {
		return nil, fmt.Errorf("read the descendants of %s%s: %w", key, what, err)
	}
	descendants, err := pgx.CollectRows(rows, pgx.RowToStructByPos[IssueDescendant])
	if err != nil {
		return nil, fmt.Errorf("read the descendants of %s%s: %w", key, what, err)
	}
	return descendants, nil
}

const (
	IssueParentInProject = `p.project_key = c.project_key`
	issueRowNoRepo       = `c.repo is null`
	issueRowNoPriority   = `c.priority is null`
)

var IssueRepoTerms = `repo_chain as (
		select s.key as start, i.project_key, i.parent_key, i.repo, 0 as depth
		from subjects s join issues i on i.key = s.key
		union all
		select c.start, c.project_key, p.parent_key, p.repo, c.depth + 1
		from repo_chain c join issues p on p.key = c.parent_key and ` + IssueParentInProject + `
		where ` + issueRowNoRepo + ` and c.depth < ` + issueDepthCapSQL + `
	), ` + issueRepoAnswer

func IssueRepoTermsOn(chain string) string {
	return `repo_chain as (
		select c.start, c.project_key, c.parent_key, c.repo, c.depth
		from ` + chain + ` c
		where c.repo_open
	), ` + issueRepoAnswer
}

var issueRepoAnswer = `repo as (
		select c.start as key,
		       max(c.repo) as owned,
		       bool_or(c.depth = ` + issueDepthCapSQL + ` and c.repo is null and c.parent_key is not null) as too_deep
		from repo_chain c
		group by c.start
	)`

func IssueChainTerm(chain, from string) string {
	return chain + ` as (
		select i.key as start, i.key, i.parent_key, i.project_key, i.priority, i.repo,
		       true as in_project, true as repo_open, true as priority_open, 0 as depth
		from ` + from + `
		union all
		select c.start, p.key, p.parent_key, c.project_key, p.priority, p.repo,
		       c.in_project and ` + IssueParentInProject + `,
		       c.repo_open and ` + issueRowNoRepo + ` and ` + IssueParentInProject + `,
		       c.priority_open and ` + issueRowNoPriority + `,
		       c.depth + 1
		from ` + chain + ` c join issues p on p.key = c.parent_key
		where c.depth < ` + issueDepthCapSQL + `
	)`
}

func IssueComponentOwnerTerms(chain string, byteOrder bool) string {
	start := `c.start`
	if byteOrder {
		start = `c.start collate "C"`
	}
	return chain + `, comp_owner as (
		select distinct on (` + start + `) c.start as key, c.key as owner_key, ic.mode, ic.reason
		from comp_chain c join issue_components ic on ic.issue_key = c.key
		order by ` + start + `, c.depth
	)`
}

func IssueComponentChainOn(chain string) string {
	return `comp_chain as (
		select c.start, c.project_key, c.key, c.parent_key, c.depth
		from ` + chain + ` c
		where c.in_project
	)`
}

const IssueRepoJoin = `left join repo on repo.key = i.key
	` + IssueRepoDefaultJoin

const IssueRepoDefaultJoin = `left join projects repo_default on repo_default.key = i.project_key`

var IssueRepoResolved = issueRepoResolvedOver(`repo.owned`)

var IssueRepoTooDeep = issueRepoTooDeepOver(`repo.too_deep`)

var IssueRepoColumns = IssueRepoColumnsOver(`repo.owned`, `repo.too_deep`)

func IssueRepoColumnsOver(owned, tooDeep string) string {
	return `i.repo, ` + issueRepoResolvedOver(owned) + `, ` + issueRepoTooDeepOver(tooDeep)
}

func issueRepoResolvedOver(owned string) string {
	return `coalesce(` + owned + `, repo_default.default_repo)`
}

func issueRepoTooDeepOver(tooDeep string) string {
	return `coalesce(` + tooDeep + `, false)`
}

var issueRepositoryQuery = `
	with recursive subjects as (select $1::text as key), ` + IssueRepoTerms + `
	select ` + IssueRepoColumns + `
	from issues i ` + IssueRepoJoin + `
	where i.key = $1`

func IssueRepository(ctx context.Context, q store.Queryer, key string) (*string, error) {
	if key == "" {
		return nil, nil
	}
	var own, resolved *string
	var tooDeep bool
	if err := q.QueryRow(ctx, issueRepositoryQuery, key).Scan(&own, &resolved, &tooDeep); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("resolve the repository of %s: %w", key, err)
	}
	if tooDeep {
		return nil, errIssueRepoTooDeep(key)
	}
	return resolved, nil
}

func errIssueRepoTooDeep(key string) error {
	return fmt.Errorf("resolve the repository of %s: its parent chain is deeper than %d links or loops", key, IssueDepthCap)
}

// IssuePriorityTerms resolve the priority of every issue of `subjects`, the one-column term of
// issue keys each statement that splices these defines before them, as IssueRepoTerms do: the
// issue's own priority where it has one, else that of the nearest issue above it on its parent
// chain that has one, in any project, else none (J1 of dispatch://INFRA-5793). The walk climbs
// every subject's chain together, itself first and then parent_key, as IssueRepoTerms' does, so
// a read of many issues pays one walk rather than one per row; but it climbs into a parent of any
// project, as api's issueAdvancesTerms does, since work under an issue of another project is that
// issue's work too. A chain stops climbing at the first issue whose own priority is set, or at
// IssueDepthCap links up, which writes never let a chain pass (api's refuseParentTooDeep): at most
// IssueDepthCap+1 rows per subject, at most one of them with a priority. A chain that reaches the
// cap with no priority found, a loop or one a direct database write made, resolves none: unlike
// the repository walk it marks nothing too deep and refuses nothing, since none is what an issue
// with no priority above it reads anyway, and a refusal would fail the whole read of every page
// that holds such an issue for want of a value that may be none.
//
// `priority_resolved` answers, for each subject that resolves a priority, that priority and
// `source`, the key of the issue it comes from where that is not the subject itself; a subject
// that resolves none has no row, which IssuePriorityJoin's left join reads as null in both
// (IssuePriorityColumns). This is the server's one priority-resolution rule, which a read takes
// one of two ways. The reads that climb, from an issue up to the priority it takes, splice these
// terms: the issue read resolves one issue through them (api's issueRowStatement), the listing
// its page through IssuePriorityTermsOn, the same answer read from the one walk its other values
// share, whose priority_open flag takes this walk's step (issueRowNoPriority; api's
// issueSummaryQuery), the p0 checks of a write one issue (api's issuePriorityStandingQuery), and
// every other read of issue rows the rows it reads (IssuePriorityJoin, IssuePriorityJoinOn); and
// the listing's priority filter climbs from its own candidates through the same walk
// (IssuePriorityTermsOver), so the rows a filter keeps and what they read can never disagree. The
// reads that descend, from the issues a priority comes from down to the issues that take it, go
// through IssueInheritingDescent, whose stop is this walk's, an own priority, and whose bound is
// this walk's cap: IssueInheritingDescendantRows, the issues whose resolved priority a write
// moves. No read writes the rule a second way.
//
// It binds no visibility predicate, as IssueRepoTerms binds none. No issue read of this release
// holds its reader to the projects it may see, so the priority of an issue above another is
// nothing the reads that splice these terms do not already answer of that issue: J1's rule that
// a reader who cannot see the project of the issue a priority comes from gets none is the read
// rule of dispatch://INFRA-3862, which no issue read binds yet, and whichever of the two merges
// second carries it. A rule of a write that reads these terms reads the chain whole, as J2 of
// dispatch://INFRA-5793 says the walks that decide whether a write makes work P0 do: a writer who
// cannot see a P0 issue's project still needs p0 to move or file work under it.
var IssuePriorityTerms = IssuePriorityTermsOver("subjects", "priority_resolved")

func IssuePriorityTermsOver(subjects, resolved string) string {
	return resolved + `_chain as (
		select s.key as start, i.key, i.parent_key, i.priority, 0 as depth
		from ` + subjects + ` s join issues i on i.key = s.key
		union all
		select c.start, p.key, p.parent_key, p.priority, c.depth + 1
		from ` + resolved + `_chain c join issues p on p.key = c.parent_key
		where ` + issueRowNoPriority + ` and c.depth < ` + issueDepthCapSQL + `
	), ` + issuePriorityAnswer(resolved)
}

func IssuePriorityTermsOn(chain string) string {
	return `priority_resolved_chain as (
		select c.start, c.key, c.parent_key, c.priority, c.depth
		from ` + chain + ` c
		where c.priority_open
	), ` + issuePriorityAnswer("priority_resolved")
}

func issuePriorityAnswer(resolved string) string {
	return resolved + ` as (
		select c.start as key, max(c.priority) as priority,
		       max(c.key) filter (where c.depth > 0) as source
		from ` + resolved + `_chain c
		where c.priority is not null
		group by c.start
	)`
}

func IssuePriorityJoinOn(keyExpr string) string {
	return `left join priority_resolved on priority_resolved.key = ` + keyExpr
}

var IssuePriorityJoin = IssuePriorityJoinOn("i.key")

const IssuePriorityResolved = `priority_resolved.priority`

const IssuePrioritySource = `priority_resolved.source`

const IssuePriorityColumns = IssuePriorityResolved + `, ` + IssuePrioritySource
