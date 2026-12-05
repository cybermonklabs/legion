package graphcensus

import (
	"context"
	"fmt"
	"io"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// IssueResolvedRow is one issue's row of issue_resolved, or what the walks resolve for it: its
// repository and whether that walk ran out of depth, its priority and the issue it comes from,
// and the owner of its component attachment. A null is the empty string, for the report.
type IssueResolvedRow struct {
	IssueKey       string
	Repo           string
	RepoTooDeep    bool
	Priority       string
	PrioritySource string
	ComponentOwner string
}

// IssueResolvedReport is the census of issue_resolved against the walks up each issue's parent
// chain, taken in one read-only repeatable-read transaction so both sides read one snapshot.
type IssueResolvedReport struct {
	TableCount          int64
	WalkCount           int64
	TableDigest         string
	WalkDigest          string
	OnlyInTable         int64
	OnlyInWalk          int64
	ReportedOnlyInTable []IssueResolvedRow
	ReportedOnlyInWalk  []IssueResolvedRow
}

// Differences is the total number of disagreements in both directions.
func (r *IssueResolvedReport) Differences() int64 {
	return r.OnlyInTable + r.OnlyInWalk
}

// Equal answers whether issue_resolved matches the walks: zero differences in either direction.
// Each side holds one row per issue, the table by its primary key and the walk by its issue, so
// two sides of which neither holds a row the other lacks hold the same rows, and both digests read
// them in the same order. Write still prints both counts and both digests.
func (r *IssueResolvedReport) Equal() bool {
	return r.Differences() == 0
}

// Write prints the census summary and up to reportedDifferences disagreements per direction.
func (r *IssueResolvedReport) Write(w io.Writer) {
	fmt.Fprintf(w, "census: issue_resolved table=%s walk=%s table_md5=%s walk_md5=%s only_in_table=%s only_in_walk=%s\n",
		pgmigrate.Thousands(r.TableCount), pgmigrate.Thousands(r.WalkCount),
		r.TableDigest, r.WalkDigest,
		pgmigrate.Thousands(r.OnlyInTable), pgmigrate.Thousands(r.OnlyInWalk))
	writeIssueResolvedDifferences(w, "only_in_table", r.OnlyInTable, r.ReportedOnlyInTable)
	writeIssueResolvedDifferences(w, "only_in_walk", r.OnlyInWalk, r.ReportedOnlyInWalk)
	if r.Equal() {
		fmt.Fprintln(w, "census: issue_resolved ok")
	} else {
		fmt.Fprintf(w, "census: issue_resolved REFUSED (%s difference(s))\n", pgmigrate.Thousands(r.Differences()))
	}
}

// writeIssueResolvedDifferences prints the differences found of one side, and how many more of
// that side's total it does not print.
func writeIssueResolvedDifferences(w io.Writer, side string, total int64, found []IssueResolvedRow) {
	for _, d := range found {
		fmt.Fprintf(w, "census: issue_resolved %s issue=%s repo=%q repo_too_deep=%t priority=%q priority_source=%q component_owner=%q\n",
			side, d.IssueKey, d.Repo, d.RepoTooDeep, d.Priority, d.PrioritySource, d.ComponentOwner)
	}
	if total > int64(len(found)) {
		fmt.Fprintf(w, "census: issue_resolved and %s more %s not printed\n",
			pgmigrate.Thousands(total-int64(len(found))), side)
	}
}

// issueResolvedWalkCTE computes what each issue resolves with the walks the listing climbs
// (api/issue_queries.go's walking texts): one refs.IssueChainTerm up the chain of every issue,
// refs.IssueRepoTermsOn and refs.IssuePriorityTermsOn over it, and the component owner as api's
// issueComponentsTermsOn reads it, the nearest row of the chain whose every issue up from the
// subject is of the subject's project (in_project) and which holds an issue_components row. Each
// is the walk's own text but the owner, which api spells over a term this package cannot reach;
// its rule is refs.IssueChainTerm's in_project rows, nearest first. Every walk is bounded by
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
walk as materialized (
	select i.key as issue_key,
	       repo.owned as repo,
	       coalesce(repo.too_deep, false) as repo_too_deep,
	       priority_resolved.priority,
	       priority_resolved.source as priority_source,
	       census_owner.owner_key as component_owner
	from issues i
	left join repo on repo.key = i.key
	left join priority_resolved on priority_resolved.key = i.key
	left join census_owner on census_owner.start = i.key
)`

// issueResolvedDifferenceTerms follow issueResolvedWalkCTE: `tbl` is issue_resolved read once,
// and `only_tbl` and `only_walk` are the rows each side holds that the other does not hold with
// the same values, each with its own side's values. The census counts the differences from these
// two terms and takes its samples from them, so the counts and the samples read one predicate.
const issueResolvedDifferenceTerms = `,
tbl as materialized (
	select issue_key, repo, repo_too_deep, priority, priority_source, component_owner from issue_resolved
),
only_tbl as (
	select t.*
	from tbl t
	left join walk w on w.issue_key = t.issue_key
	where w.issue_key is null
	   or (t.repo, t.repo_too_deep, t.priority, t.priority_source, t.component_owner)
	      is distinct from (w.repo, w.repo_too_deep, w.priority, w.priority_source, w.component_owner)
),
only_walk as (
	select w.*
	from walk w
	left join tbl t on t.issue_key = w.issue_key
	where t.issue_key is null
	   or (w.repo, w.repo_too_deep, w.priority, w.priority_source, w.component_owner)
	      is distinct from (t.repo, t.repo_too_deep, t.priority, t.priority_source, t.component_owner)
)`

// CensusIssueResolved compares issue_resolved against the walks up each issue's parent chain on
// database, in one repeatable-read read-only transaction. Zero differences means the projection
// equals its sources, counted and digested.
func CensusIssueResolved(ctx context.Context, database *store.Store) (*IssueResolvedReport, error) {
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return nil, fmt.Errorf("begin issue_resolved census transaction: %w", err)
	}
	defer tx.Rollback(ctx)
	var report IssueResolvedReport
	if err := tx.QueryRow(ctx, issueResolvedWalkCTE+issueResolvedDifferenceTerms+`,
		`+issueResolvedSummary("tbl_summary", "tbl")+`,
		`+issueResolvedSummary("walk_summary", "walk")+`
		select (select cnt from tbl_summary),
		       (select digest from tbl_summary),
		       (select cnt from walk_summary),
		       (select digest from walk_summary),
		       (select count(*) from only_tbl),
		       (select count(*) from only_walk)
	`).Scan(
		&report.TableCount,
		&report.TableDigest,
		&report.WalkCount,
		&report.WalkDigest,
		&report.OnlyInTable,
		&report.OnlyInWalk,
	); err != nil {
		return nil, fmt.Errorf("read issue_resolved census summary: %w", err)
	}

	if report.OnlyInTable > 0 {
		diffs, err := readIssueResolvedDiffs(ctx, tx, "only_tbl")
		if err != nil {
			return nil, fmt.Errorf("read issue_resolved only_in_table samples: %w", err)
		}
		report.ReportedOnlyInTable = diffs
	}
	if report.OnlyInWalk > 0 {
		diffs, err := readIssueResolvedDiffs(ctx, tx, "only_walk")
		if err != nil {
			return nil, fmt.Errorf("read issue_resolved only_in_walk samples: %w", err)
		}
		report.ReportedOnlyInWalk = diffs
	}
	return &report, nil
}

// issueResolvedSummary is the term name, which counts the rows of the term from, one of the two
// sides, and digests them in one order: the md5 of each row's fields, a null written as \N, joined
// in issue_key order under collate "C".
func issueResolvedSummary(name, from string) string {
	return name + ` as (
			select count(*) as cnt,
			       coalesce(
			         md5(string_agg(
			           md5(concat_ws(E'\x1f', issue_key, coalesce(repo, '\N'), repo_too_deep::text,
			             coalesce(priority::text, '\N'), coalesce(priority_source, '\N'), coalesce(component_owner, '\N'))),
			           ','
			           order by issue_key collate "C"
			         )),
			         md5('')
			       ) as digest
			from ` + from + `
		)`
}

// readIssueResolvedDiffs reads the first reportedDifferences rows of term, one of the two
// difference terms of issueResolvedDifferenceTerms, in the order the report prints them.
func readIssueResolvedDiffs(ctx context.Context, tx pgx.Tx, term string) ([]IssueResolvedRow, error) {
	rows, err := tx.Query(ctx, issueResolvedWalkCTE+issueResolvedDifferenceTerms+`
		select issue_key, coalesce(repo, ''), repo_too_deep, coalesce(priority::text, ''),
		       coalesce(priority_source, ''), coalesce(component_owner, '')
		from `+term+`
		order by issue_key collate "C"
		limit `+strconv.Itoa(reportedDifferences))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[IssueResolvedRow])
}
