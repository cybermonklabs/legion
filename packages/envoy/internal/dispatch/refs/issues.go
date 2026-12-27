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

// A statement of an owner store is a constant, so a store composes its SQL from the constants of this
// file whose names end in Text. A package that still runs its SQL outside a store takes the variable of
// the same text, which keeps the SQL lint's record of that statement as it is until it moves.
const issueDepthCapText = "32"

var (
	_ [IssueDepthCap - 32]byte
	_ [32 - IssueDepthCap]byte
)

// IssueInheritingDescentText is the condition that a child of IssueInheritingDescent's walk meets.
const IssueInheritingDescentText = `c.priority is null and d.depth < ` + issueDepthCapText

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
		where `+IssueInheritingDescentText)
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

const (
	issueRepoTermsPrefix = `repo_chain as (
		select i.key as start, i.project_key, i.parent_key, i.repo, 0 as depth
		from `
	issueRepoTermsSuffix = `
		union all
		select c.start, c.project_key, p.parent_key, p.repo, c.depth + 1
		from repo_chain c join issues p on p.key = c.parent_key and ` + IssueParentInProject + `
		where ` + issueRowNoRepo + ` and c.depth < ` + issueDepthCapText + `
	), ` + issueRepoAnswer
	// IssueRepoTermsText is the text of IssueRepoTerms.
	IssueRepoTermsText = issueRepoTermsPrefix + "subjects s join issues i on i.key = s.key" + issueRepoTermsSuffix
)

var IssueRepoTerms = IssueRepoTermsText

func issueRepoTermsFrom(from string) string {
	return issueRepoTermsPrefix + from + issueRepoTermsSuffix
}

func IssueRepoTermsOn(chain string) string {
	return `repo_chain as (
		select c.start, c.project_key, c.parent_key, c.repo, c.depth
		from ` + chain + ` c
		where c.repo_open
	), ` + issueRepoAnswer
}

const issueRepoAnswer = `repo as (
		select c.start as key,
		       max(c.repo) as owned,
		       bool_or(c.depth = ` + issueDepthCapText + ` and c.repo is null and c.parent_key is not null) as too_deep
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

// IssueRepoResolvedText and IssueRepoTooDeepText are the texts of IssueRepoResolved and IssueRepoTooDeep.
const (
	IssueRepoResolvedText = `coalesce(repo.owned, repo_default.default_repo)`
	IssueRepoTooDeepText  = `coalesce(repo.too_deep, false)`
)

var IssueRepoResolved = IssueRepoResolvedText

var IssueRepoTooDeep = IssueRepoTooDeepText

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

func errIssueRepoTooDeep(key string) error {
	return fmt.Errorf("resolve the repository of %s: its parent chain is deeper than %d links or loops", key, IssueDepthCap)
}

const (
	issuePriorityTermsPrefix = `_chain as (
		select s.key as start, i.key, i.parent_key, i.priority, 0 as depth
		from `
	issuePriorityTermsMiddle = ` s join issues i on i.key = s.key
		union all
		select c.start, p.key, p.parent_key, p.priority, c.depth + 1
		from `
	issuePriorityTermsSuffix = `_chain c join issues p on p.key = c.parent_key
		where ` + issueRowNoPriority + ` and c.depth < ` + issueDepthCapText + `
	), `
	issuePriorityAnswerPrefix = ` as (
		select c.start as key, max(c.priority) as priority,
		       max(c.key) filter (where c.depth > 0) as source
		from `
	issuePriorityAnswerSuffix = `_chain c
		where c.priority is not null
		group by c.start
	)`
	issuePriorityJoinPrefix = `left join priority_resolved on priority_resolved.key = `

	// IssuePriorityTermsText and IssuePriorityJoinText are the texts of IssuePriorityTerms and IssuePriorityJoin.
	IssuePriorityTermsText = `priority_resolved` + issuePriorityTermsPrefix + `subjects` + issuePriorityTermsMiddle + `priority_resolved` + issuePriorityTermsSuffix + `priority_resolved` + issuePriorityAnswerPrefix + `priority_resolved` + issuePriorityAnswerSuffix
	IssuePriorityJoinText  = issuePriorityJoinPrefix + "i.key"
)

var IssuePriorityTerms = IssuePriorityTermsText

func IssuePriorityTermsOver(subjects, resolved string) string {
	return resolved + issuePriorityTermsPrefix + subjects + issuePriorityTermsMiddle + resolved + issuePriorityTermsSuffix + issuePriorityAnswer(resolved)
}

func IssuePriorityTermsOn(chain string) string {
	return `priority_resolved_chain as (
		select c.start, c.key, c.parent_key, c.priority, c.depth
		from ` + chain + ` c
		where c.priority_open
	), ` + issuePriorityAnswer("priority_resolved")
}

func issuePriorityAnswer(resolved string) string {
	return resolved + issuePriorityAnswerPrefix + resolved + issuePriorityAnswerSuffix
}

func IssuePriorityJoinOn(keyExpr string) string {
	return issuePriorityJoinPrefix + keyExpr
}

var IssuePriorityJoin = IssuePriorityJoinText

const IssuePriorityResolved = `priority_resolved.priority`

const IssuePrioritySource = `priority_resolved.source`

const IssuePriorityColumns = IssuePriorityResolved + `, ` + IssuePrioritySource
