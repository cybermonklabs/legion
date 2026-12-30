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
	if err := store.AsOwnerIn(ctx, q, store.OwnerWalksIssueTree, func(q store.Queryer) error {
		return q.QueryRow(ctx, issueAncestorsStatement, key).Scan(&ancestors)
	}); err != nil {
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

// TopIssueOf selects the topmost issue above the issue with the key, which is the issue itself where
// it has no parent. For a reader who may not see every issue (hidesRows), it is the topmost one that
// they reach through issues that they see.
func TopIssueOf(issue string, hidesRows bool) string {
	top := `select key from ancestors where parent_key is null`
	if hidesRows {
		top = `select top.key from ancestors top where not exists (select 1 from ancestors above where above.key = top.parent_key)`
	}
	return `(with recursive ancestors as (
  select named.key, named.parent_key from (select ` + issue + ` as key offset 0) asked
   cross join lateral (select i.key, i.parent_key from issues i where i.key = asked.key limit 1) named
  union select parent.key, parent.parent_key from ancestors child
   cross join lateral (select i.key, i.parent_key from issues i where i.key = child.parent_key limit 1) parent
 ) ` + top + `)`
}

// IssuesUnder selects the keys of the issue with the key root and of every issue under it.
func IssuesUnder(root string) string {
	return `(with recursive subtree as (
   select key from issues where key = ` + root + `
   union select child.key from issues child join subtree parent on child.parent_key = parent.key
  ) select key from subtree)`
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
	return readIssueDescendantRows(ctx, q, key, false)
}

func IssueInheritingDescendantRows(ctx context.Context, q store.Queryer, key string) ([]IssueDescendant, error) {
	return readIssueDescendantRows(ctx, q, key, true)
}

func IssueInheritingDescent(term, extraColumns string, seeds ...string) string {
	return issueInheritingDescent(term, extraColumns, extraColumns, seeds)
}

// IssueInheritingLevelDescent is IssueInheritingDescent whose rows carry `level`, the priority of
// the seed each descends from, after c.key and before its depth. It reaches an issue exactly where
// the issue's climb (IssuePriorityTerms) reaches the seed through issues with no priority of their
// own, in any project, so the issue resolves to the seed's priority.
func IssueInheritingLevelDescent(term string, seeds ...string) string {
	return issueInheritingDescent(term, `c.priority as level`, `d.level`, seeds)
}

func issueInheritingDescent(term, seedColumns, stepColumns string, seeds []string) string {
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
		where c.priority is null and d.depth < `+issueDepthCapSQL)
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

func readIssueDescendantRows(ctx context.Context, q store.Queryer, key string, inheriting bool) ([]IssueDescendant, error) {
	if key == "" {
		return []IssueDescendant{}, nil
	}
	var descendants []IssueDescendant
	err := store.AsOwnerIn(ctx, q, store.OwnerWalksIssueTree, func(q store.Queryer) error {
		var rows pgx.Rows
		var err error
		if inheriting {
			rows, err = q.Query(ctx, issueInheritingDescendantRowsStatement, key)
		} else {
			rows, err = q.Query(ctx, issueDescendantRowsStatement, key)
		}
		if err != nil {
			return err
		}
		descendants, err = pgx.CollectRows(rows, pgx.RowToStructByPos[IssueDescendant])
		return err
	})
	if err != nil {
		what := ""
		if inheriting {
			what = " that take its priority"
		}
		return nil, fmt.Errorf("read the descendants of %s%s: %w", key, what, err)
	}
	return descendants, nil
}

const (
	IssueParentInProject = `p.project_key = c.project_key`
	issueRowNoRepo       = `c.repo is null`
	issueRowNoPriority   = `c.priority is null`
)

var IssueRepoTerms = issueRepoTermsFrom("subjects s join issues i on i.key = s.key")

func issueRepoTermsFrom(from string) string {
	return `repo_chain as (
		select i.key as start, i.project_key, i.parent_key, i.repo, 0 as depth
		from ` + from + `
		union all
		select c.start, c.project_key, p.parent_key, p.repo, c.depth + 1
		from repo_chain c join issues p on p.key = c.parent_key and ` + IssueParentInProject + `
		where ` + issueRowNoRepo + ` and c.depth < ` + issueDepthCapSQL + `
	), ` + issueRepoAnswer
}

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
	return issueComponentOwnerTermsReading(chain, byteOrder, `join issue_components ic on ic.issue_key = c.key`)
}

// IssueComponentOwnerTermsByKey is IssueComponentOwnerTerms that reads each issue's row of
// issue_components by the issue's key, as IssueChainTermByKey reads each parent. At a cut that
// table is built from events, and a join could build it for every issue of the deployment.
func IssueComponentOwnerTermsByKey(chain string, byteOrder bool) string {
	return issueComponentOwnerTermsReading(chain, byteOrder, `cross join lateral (
			select one.mode, one.reason from issue_components one where one.issue_key = c.key offset 0
		) ic`)
}

func issueComponentOwnerTermsReading(chain string, byteOrder bool, components string) string {
	start := `c.start`
	if byteOrder {
		start = `c.start collate "C"`
	}
	return chain + `, comp_owner as (
		select distinct on (` + start + `) c.start as key, c.key as owner_key, ic.mode, ic.reason
		from comp_chain c ` + components + `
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
	` + issueRepoDefaultJoin

const issueRepoDefaultJoin = `left join projects repo_default on repo_default.key = i.project_key`

var IssueRepoResolved = issueRepoResolvedOver(`repo.owned`)

var IssueRepoTooDeep = issueRepoTooDeepOver(`repo.too_deep`)

var IssueRepoColumns = issueRepoColumnsOver(`repo.owned`, `repo.too_deep`)

func issueRepoColumnsOver(owned, tooDeep string) string {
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

var issueRepositoryAfterQuery = `
	with recursive projected as (
		select key, project_key,
		       case when $2::boolean then $3::text else repo end as repo,
		       case when $4::boolean then $5::text else parent_key end as parent_key
		from issues where key = $1
	), ` + issueRepoTermsFrom("projected i") + `
	select ` + IssueRepoResolved + `, ` + IssueRepoTooDeep + `
	from projected i ` + IssueRepoJoin

// IssueRepositoryAfter resolves a proposed edit using the same repository walk as IssueRepository.
// A named nil field clears that value instead of retaining the issue's current value.
func IssueRepositoryAfter(ctx context.Context, q store.Queryer, key string, namesRepo bool, repo *string, namesParent bool, parent *string) (*string, error) {
	var resolved *string
	var tooDeep bool
	if err := q.QueryRow(ctx, issueRepositoryAfterQuery, key, namesRepo, repo, namesParent, parent).Scan(&resolved, &tooDeep); err != nil {
		return nil, fmt.Errorf("resolve the proposed repository of %s: %w", key, err)
	}
	if tooDeep {
		return nil, errIssueRepoTooDeep(key)
	}
	return resolved, nil
}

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

// ErrIssueRepoTooDeep is what the repository reads wrap for an issue whose parent chain passes
// IssueDepthCap or loops. A later read answers the same until the chain changes.
var ErrIssueRepoTooDeep = fmt.Errorf("its parent chain is deeper than %d links or loops", IssueDepthCap)

func errIssueRepoTooDeep(key string) error {
	return fmt.Errorf("resolve the repository of %s: %w", key, ErrIssueRepoTooDeep)
}

var IssuePriorityTerms = IssuePriorityTermsOver("subjects", "priority_resolved")

func IssuePriorityTermsOver(subjects, resolved string) string {
	return issuePriorityTermsFrom("i", subjects+` s join issues i on i.key = s.key`, resolved)
}

// IssuePriorityTermsOfRows is IssuePriorityTermsOver whose climb starts from rows, a term that
// holds each issue's key, parent_key and priority, so it reads none of those issues again.
func IssuePriorityTermsOfRows(rows, resolved string) string {
	return issuePriorityTermsFrom("s", rows+` s`, resolved)
}

func issuePriorityTermsFrom(row, from, resolved string) string {
	return resolved + `_chain as (
		select s.key as start, ` + row + `.key, ` + row + `.parent_key, ` + row + `.priority, 0 as depth
		from ` + from + `
		union all
		select c.start, p.key, p.parent_key, p.priority, c.depth + 1
		from ` + resolved + `_chain c join issues p on p.key = c.parent_key
		where ` + issueRowNoPriority + ` and c.depth < ` + issueDepthCapSQL + `
	), ` + issuePriorityAnswer(resolved)
}

func IssuePriorityTermsOn(chain string) string {
	return IssuePriorityTermsNamed("priority_resolved", chain)
}

// IssuePriorityTermsNamed is IssuePriorityTermsOn with its answer in a term called resolved.
func IssuePriorityTermsNamed(resolved, chain string) string {
	return resolved + `_chain as (
		select c.start, c.key, c.parent_key, c.priority, c.depth
		from ` + chain + ` c
		where c.priority_open
	), ` + issuePriorityAnswer(resolved)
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

// IssuePriorityLookupTerm follows IssuePriorityTerms in a statement that attaches the priorities with
// IssuePriorityLookup: one jsonb object from the key of each issue to its priority and source.
const IssuePriorityLookupTerm = `, priority_by_issue as materialized (
		select jsonb_object_agg(r.key, jsonb_build_array(r.priority, r.source)) as held from priority_resolved r
	)`

// IssuePriorityLookup is IssuePriorityJoin for a list whose length PostgreSQL cannot estimate, as it cannot at a cut.
// Where it expects few rows, it plans that join to read every priority again for each row, so the read grows with the
// square of the list. A lookup by key has no such plan.
const IssuePriorityLookup = `left join lateral (
			select (found.held->>0)::smallint as priority, found.held->>1 as source
			from (select (select p.held from priority_by_issue p) -> i.key as held offset 0) found
		) priority_resolved on true`

const IssuePriorityResolved = `priority_resolved.priority`

const IssuePrioritySource = `priority_resolved.source`

const IssuePriorityColumns = IssuePriorityResolved + `, ` + IssuePrioritySource
