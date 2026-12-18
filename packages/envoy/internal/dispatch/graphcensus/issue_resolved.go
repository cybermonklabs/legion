package graphcensus

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// IssueResolvedRow is one issue's row of issue_resolved, or what the walks resolve for it: its
// repository and whether that walk ran out of depth, its priority and the issue it comes from,
// the owner of its component attachment, and its ancestors, the keys of the issues above it
// nearest first as Postgres prints a text[] ("{}" for a root). A null is the empty string, for the
// report, so a row whose ancestors the fill has not written yet reads "" where the walk reads its
// chain.
type IssueResolvedRow struct {
	IssueKey       string
	Repo           string
	RepoTooDeep    bool
	Priority       string
	PrioritySource string
	ComponentOwner string
	Ancestors      string
}

func (d IssueResolvedRow) censusFields() string {
	return fmt.Sprintf("issue=%s repo=%q repo_too_deep=%t priority=%q priority_source=%q component_owner=%q ancestors=%q",
		d.IssueKey, d.Repo, d.RepoTooDeep, d.Priority, d.PrioritySource, d.ComponentOwner, d.Ancestors)
}

// IssueResolvedReport is the census of issue_resolved against the walks up each issue's parent
// chain, taken in one read-only repeatable-read transaction so both sides read one snapshot.
type IssueResolvedReport = tableWalkReport[IssueResolvedRow]

// issueResolvedWalkCTE computes what each issue resolves with the walks the listing climbs
// (api/issue_queries.go's walking texts): one refs.IssueChainTerm up the chain of every issue,
// refs.IssueRepoTermsOn and refs.IssuePriorityTermsOn over it, read by refs' own columns and join,
// and the component owner as api's issueComponentsTermsOn reads it, the nearest row of the chain
// whose every issue up from the subject is of the subject's project (in_project) and which holds an
// issue_components row. Each is the walk's own text but the owner, which api spells over a term
// this package cannot reach; its rule is refs.IssueChainTerm's in_project rows, nearest first. The
// ancestors are every row of the chain above the subject, in the order of their depth: the term
// climbs to the root or to its cap whatever the flags say, as the stored climb does since
// 20261208100000_issue_resolved_ancestors, so a recompute that stopped once the other values were
// resolved would store fewer of them than the walk reads. Every walk is bounded by
// refs.IssueDepthCap (32).
var issueResolvedWalkCTE = `
with recursive ` + refs.IssueChainTerm("census_chain", "issues i") + `,
` + refs.IssueRepoTermsOn("census_chain") + `,
` + refs.IssuePriorityTermsOn("census_chain") + `,
census_owner as (
	select distinct on (c.start) c.start, c.key as owner_key
	from census_chain c
	join issue_components ic on ic.issue_key = c.key
	where c.in_project
	order by c.start, c.depth
),
census_ancestors as (
	select c.start, coalesce(array_agg(c.key order by c.depth) filter (where c.depth > 0), '{}'::text[]) as ancestors
	from census_chain c
	group by c.start
),
walk as materialized (
	select i.key as issue_key,
	       repo.owned as repo,
	       ` + refs.IssueRepoTooDeep + ` as repo_too_deep,
	       ` + refs.IssuePriorityResolved + ` as priority,
	       ` + refs.IssuePrioritySource + ` as priority_source,
	       census_owner.owner_key as component_owner,
	       census_ancestors.ancestors
	from issues i
	left join repo on repo.key = i.key
	` + refs.IssuePriorityJoin + `
	left join census_owner on census_owner.start = i.key
	left join census_ancestors on census_ancestors.start = i.key
)`

// issueResolvedDifferenceTerms follow issueResolvedWalkCTE: `tbl` is issue_resolved read once,
// and `only_tbl` and `only_walk` are the rows each side holds that the other does not hold with
// the same values, each with its own side's values. A stored null ancestors is a difference from
// every walk, which reads a chain for every issue: null is unknown, never an empty chain.
const issueResolvedDifferenceTerms = `,
tbl as materialized (
	select issue_key, repo, repo_too_deep, priority, priority_source, component_owner, ancestors from issue_resolved
),
only_tbl as (
	select t.*
	from tbl t
	left join walk w on w.issue_key = t.issue_key
	where w.issue_key is null
	   or (t.repo, t.repo_too_deep, t.priority, t.priority_source, t.component_owner, t.ancestors)
	      is distinct from (w.repo, w.repo_too_deep, w.priority, w.priority_source, w.component_owner, w.ancestors)
),
only_walk as (
	select w.*
	from walk w
	left join tbl t on t.issue_key = w.issue_key
	where t.issue_key is null
	   or (w.repo, w.repo_too_deep, w.priority, w.priority_source, w.component_owner, w.ancestors)
	      is distinct from (t.repo, t.repo_too_deep, t.priority, t.priority_source, t.component_owner, t.ancestors)
)`

// CensusIssueResolved compares issue_resolved against the walks up each issue's parent chain on
// database, in one repeatable-read read-only transaction. Zero differences means the projection
// equals its sources, counted and digested. Each side's digest writes a null field as \N and reads
// the rows in issue_key order under collate "C".
func CensusIssueResolved(ctx context.Context, database *store.Store) (*IssueResolvedReport, error) {
	return censusTableWalk[IssueResolvedRow](ctx, database, "issue_resolved",
		issueResolvedWalkCTE+issueResolvedDifferenceTerms,
		`issue_key, coalesce(repo, '\N'), repo_too_deep::text, coalesce(priority::text, '\N'),
		       coalesce(priority_source, '\N'), coalesce(component_owner, '\N'), coalesce(ancestors::text, '\N')`,
		`issue_key, coalesce(repo, ''), repo_too_deep, coalesce(priority::text, ''),
		       coalesce(priority_source, ''), coalesce(component_owner, ''), coalesce(ancestors::text, '')`, `issue_key collate "C"`)
}
