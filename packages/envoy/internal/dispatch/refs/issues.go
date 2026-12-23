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

func IssueInheritingDescent(term, extraColumns string, seeds ...string) string {
	return issueInheritingDescent(term, extraColumns, extraColumns, "", seeds)
}

// IssueInheritingDescentSeen is IssueInheritingDescent for one reader: a seed is an issue that
// seen, the reader's test of the issue aliased c, passes, and the walk steps only into a child it
// passes. So it reaches an issue exactly where that reader's climb from the issue
// (IssuePriorityTermsOnSeen's rows) reaches the seed through issues with no priority of their own,
// and that reader resolves the issue to the seed's priority. Each row carries `level`, the
// priority of the seed it descends from, after c.key and before its depth.
func IssueInheritingDescentSeen(term string, seen func(alias string) string, seeds ...string) string {
	held := make([]string, len(seeds))
	for at, seed := range seeds {
		held[at] = `(` + seed + `) and ` + seen("c")
	}
	return issueInheritingDescent(term, `c.priority as level`, `d.level`, ` and `+seen("c"), held)
}

// issueInheritingDescent is the text of IssueInheritingDescent and IssueInheritingDescentSeen: the
// seeds' arms select seedColumns after c.key, the recursive arm stepColumns, and step is a test of
// the child c beside the rule's stop and cap. The recursive arm reads each walked issue's children
// through IssueChildrenLateral, so they are read by issues_parent_key whatever the walk holds.
func issueInheritingDescent(term, seedColumns, stepColumns, step string, seeds []string) string {
	columns := func(extra string) string {
		if extra == "" {
			return `c.key`
		}
		return `c.key, ` + extra
	}
	arms := make([]string, 0, len(seeds)+1)
	for _, seed := range seeds {
		arms = append(arms, `select `+columns(seedColumns)+`, 0 as depth from issues c where `+seed)
	}
	arms = append(arms, `select `+columns(stepColumns)+`, d.depth + 1
		from `+term+` d `+IssueChildrenLateral("c", "d.key")+`
		where c.priority is null and d.depth < `+issueDepthCapSQL+step)
	return term + ` as (
		` + strings.Join(arms, `
		union all
		`) + `
	)`
}

func IssueChildrenLateral(alias, parent string) string {
	return `cross join lateral (select * from issues ` + alias + ` where ` + alias + `.parent_key = ` + parent + ` offset 0) ` + alias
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
	return issueChainTermStepping(chain, from, `join issues p on p.key = c.parent_key`, nil)
}

// IssueChainTermOver is IssueChainTerm whose walk reads each parent from source, a table or a term
// the statement defines before it with at least the columns of issues the walk reads (key,
// parent_key, project_key, priority and repo), in place of the issues table, and whose rows carry
// seen_open by seen: api's filtered listings under ancestor= climb over the rows their subtree's
// walk already read (ancestor_nodes), so their chains read no row of issues.
func IssueChainTermOver(chain, from, source string, seen func(alias string) string) string {
	return issueChainTermStepping(chain, from, `join `+source+` p on p.key = c.parent_key`, seen)
}

// IssueChainTermByKey is IssueChainTerm whose walk reads each parent from issues by its key alone,
// and whose rows carry seen_open by seen: the step reads a row's parent through a lateral subquery
// of issues with `limit 1`, which Postgres never pulls up into the join, so it plans the subquery
// for each row of the step, one probe of issues_pkey (`key = c.parent_key`), and cannot join the
// step to the whole table. api's filtered /api/v2 listings climb so from a small seed, a page's
// subjects or the rows their filter chain tests (issueFilteredStartTerms). Over IssueChainTerm's
// join, the custom plan of the `key=` listing over a fixture of a few hundred issues, whose heap
// stays compact since issue_last_event keeps each issue's newest event off its row, joined the
// recursive term to issues by a merge join over a full scan of issues_pkey with no index
// condition, once for each step of the recursion (6 loops reading 3669 rows), where the generic
// plan of the same text probed the key (296 loops, 246 rows): on a table that small the planner
// priced the whole table below the probes, a plan that reads every issue to climb a page's
// parents. A key names at most one issue, so the limit drops no parent the join keeps, and the
// walk yields IssueChainTerm's rows with its columns and flags.
func IssueChainTermByKey(chain, from string, seen func(alias string) string) string {
	return issueChainTermStepping(chain, from, `cross join lateral (
			select p.key, p.parent_key, p.project_key, p.priority, p.repo
			from issues p
			where p.key = c.parent_key
			limit 1
		) p`, seen)
}

// issueChainTermStepping is the text of IssueChainTerm, IssueChainTermOver and
// IssueChainTermByKey: the walk whose recursive term reads each row's parent as p through parent,
// a FROM item beside the chain's row c that names the parent with c.parent_key, so they differ
// only in how the step reaches the parent and splice one copy of the columns and the flags. seen,
// where it is given, writes seen_open after depth: its test of the subject, aliased i, and of each
// parent, aliased p.
func issueChainTermStepping(chain, from, parent string, seen func(alias string) string) string {
	seenOpen, seenStep := "", ""
	if seen != nil {
		seenOpen = `, ` + seen("i") + ` as seen_open`
		seenStep = `,
		       c.seen_open and ` + seen("p")
	}
	return chain + ` as (
		select i.key as start, i.key, i.parent_key, i.project_key, i.priority, i.repo,
		       true as in_project, true as repo_open, true as priority_open, 0 as depth` + seenOpen + `
		from ` + from + `
		union all
		select c.start, p.key, p.parent_key, c.project_key, p.priority, p.repo,
		       c.in_project and ` + IssueParentInProject + `,
		       c.repo_open and ` + issueRowNoRepo + ` and ` + IssueParentInProject + `,
		       c.priority_open and ` + issueRowNoPriority + `,
		       c.depth + 1` + seenStep + `
		from ` + chain + ` c ` + parent + `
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
	return issuePriorityTermsKeeping(chain, `c.priority_open`)
}

// IssuePrioritySeenOpen are the rows of a chain walked for one reader (IssueChainTermOver,
// IssueChainTermByKey), aliased c, that the reader's priority of each subject reads: the rows of
// IssuePriorityTerms' walk (priority_open) up to the first issue the reader may not read
// (seen_open). A subject whose priority comes from that issue, or from one above it, keeps no row
// with a priority and resolves none. Each reader of a subject's priority on such a chain, a row's
// own (IssuePriorityTermsOnSeen) and a filter's (api's filter_priority_chain), keeps these rows,
// so the two cannot disagree.
const IssuePrioritySeenOpen = `c.priority_open and c.seen_open`

// IssuePriorityTermsOnSeen are IssuePriorityTermsOn over a chain walked for one reader, keeping
// the rows of IssuePrioritySeenOpen.
func IssuePriorityTermsOnSeen(chain string) string {
	return issuePriorityTermsKeeping(chain, IssuePrioritySeenOpen)
}

// issuePriorityTermsKeeping is the text of IssuePriorityTermsOn and IssuePriorityTermsOnSeen:
// priority_resolved_chain keeps the rows of chain that keep, a test of the row aliased c, holds.
func issuePriorityTermsKeeping(chain, keep string) string {
	return `priority_resolved_chain as (
		select c.start, c.key, c.parent_key, c.priority, c.depth
		from ` + chain + ` c
		where ` + keep + `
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
