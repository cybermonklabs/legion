package graphcensus

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// PriorityMemberDifference is one disagreement between priority_members and the recursive walk
// over priority_tuples and issues: a pair one side holds and the other does not hold with the same
// own and inherited, with the values of the side that holds it. A pair both sides hold with other
// values is one difference in each direction, so the report shows both sides' values.
type PriorityMemberDifference struct {
	PriorityID string
	IssueKey   string
	Own        bool
	Inherited  bool
}

// PriorityMemberFields are the issue values priority_members stores on each row (migration
// 20261205102000), as a row stores them or as its issue holds them: the project, the status,
// when it closed, whether a session holds it (claimed_by is not null), its last_seq and its
// newest-event pair (last_event_at, last_event_at_seq). A row written before that migration and
// not yet filled holds them null.
type PriorityMemberFields struct {
	Project        *string
	Status         *string
	ClosedAt       *time.Time
	Claimed        *bool
	LastSeq        *int64
	LastEventAt    *time.Time
	LastEventAtSeq *int64
}

func (f PriorityMemberFields) String() string {
	return fmt.Sprintf("project=%s status=%s closed_at=%s claimed=%s last_seq=%s last_event_at=%s last_event_at_seq=%s",
		fieldText(f.Project), fieldText(f.Status), fieldText(f.ClosedAt), fieldText(f.Claimed),
		fieldText(f.LastSeq), fieldText(f.LastEventAt), fieldText(f.LastEventAtSeq))
}

// scanTargets are f's targets in the order priorityMemberFieldsDifferingQuery answers them.
func (f *PriorityMemberFields) scanTargets() []any {
	return []any{&f.Project, &f.Status, &f.ClosedAt, &f.Claimed, &f.LastSeq, &f.LastEventAt, &f.LastEventAtSeq}
}

// fieldText is the value p points to as the census prints it, and null for none.
func fieldText[T any](p *T) string {
	if p == nil {
		return "null"
	}
	if at, isTime := any(*p).(time.Time); isTime {
		return at.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprint(*p)
}

// PriorityMemberFieldsDifference is a row of priority_members whose stored fields are not its
// issue's: the pair, what the row stores and what the issue holds.
type PriorityMemberFieldsDifference struct {
	PriorityID string
	IssueKey   string
	Stored     PriorityMemberFields
	Issue      PriorityMemberFields
}

// PriorityMembersReport is the census of priority_members against the recursive walk over its two
// sources (`priority_tuples` and `issues.parent_key`), and of the fields each row stores against
// its issue's, taken in one read-only repeatable-read transaction so both sides read one snapshot.
type PriorityMembersReport struct {
	TableCount              int64
	WalkCount               int64
	TableDigest             string
	WalkDigest              string
	OnlyInTable             int64
	OnlyInWalk              int64
	ReportedOnlyInTable     []PriorityMemberDifference
	ReportedOnlyInWalk      []PriorityMemberDifference
	FieldsDiffering         int64
	ReportedFieldsDiffering []PriorityMemberFieldsDifference
}

// Differences is the total number of disagreements: the pairs of each direction, and the rows
// whose stored fields are not their issue's.
func (r *PriorityMembersReport) Differences() int64 {
	return r.OnlyInTable + r.OnlyInWalk + r.FieldsDiffering
}

// Equal answers whether priority_members matches the walk and its issues: zero differences in
// either direction and no row whose fields are not its issue's. Zero differences of the pairs alone
// makes the two counts and the two digests equal. Each side holds one row per
// (priority_id, issue_key), the table by its primary key and the walk by its group by, so two
// sides of which neither holds a row the other lacks hold the same rows, and both digests read
// them in the same order. Write still prints both counts and both digests.
func (r *PriorityMembersReport) Equal() bool {
	return r.Differences() == 0
}

// Write prints the census summary and up to reportedDifferences disagreements per direction.
func (r *PriorityMembersReport) Write(w io.Writer) {
	fmt.Fprintf(w, "census: priority_members table=%s walk=%s table_md5=%s walk_md5=%s only_in_table=%s only_in_walk=%s\n",
		pgmigrate.Thousands(r.TableCount), pgmigrate.Thousands(r.WalkCount),
		r.TableDigest, r.WalkDigest,
		pgmigrate.Thousands(r.OnlyInTable), pgmigrate.Thousands(r.OnlyInWalk))
	writePriorityMemberDifferences(w, "only_in_table", r.OnlyInTable, r.ReportedOnlyInTable)
	writePriorityMemberDifferences(w, "only_in_walk", r.OnlyInWalk, r.ReportedOnlyInWalk)
	fmt.Fprintf(w, "census: priority_members fields_differing=%s\n", pgmigrate.Thousands(r.FieldsDiffering))
	for _, d := range r.ReportedFieldsDiffering {
		fmt.Fprintf(w, "census: priority_members fields_differ priority=%s issue=%s stored=(%s) issue=(%s)\n",
			d.PriorityID, d.IssueKey, d.Stored, d.Issue)
	}
	writeNotPrinted(w, "fields_differ", r.FieldsDiffering, len(r.ReportedFieldsDiffering))
	if r.Equal() {
		fmt.Fprintln(w, "census: priority_members ok")
	} else {
		fmt.Fprintf(w, "census: priority_members REFUSED (%s difference(s))\n", pgmigrate.Thousands(r.Differences()))
	}
}

// writePriorityMemberDifferences prints the differences found of one side, and how many more of
// that side's total it does not print.
func writePriorityMemberDifferences(w io.Writer, side string, total int64, found []PriorityMemberDifference) {
	for _, d := range found {
		fmt.Fprintf(w, "census: priority_members %s priority=%s issue=%s own=%t inherited=%t\n",
			side, d.PriorityID, d.IssueKey, d.Own, d.Inherited)
	}
	writeNotPrinted(w, side, total, len(found))
}

// writeNotPrinted prints how many more of side's total than the printed it does not print, where
// there are more.
func writeNotPrinted(w io.Writer, side string, total int64, printed int) {
	if total > int64(printed) {
		fmt.Fprintf(w, "census: priority_members and %s more %s not printed\n",
			pgmigrate.Thousands(total-int64(printed)), side)
	}
}

// priorityMembersWalkCTE computes the authoritative `advances` membership from priority_tuples
// and issues.parent_key with the priorities read's own downward walk
// (prioritystore.AdvancesMemberWalk, which api/priority_queries.go's priorityMemberTerms splice),
// over live and gone priorities alike and restricted to existing issues, bounded by
// refs.IssueDepthCap (32).
var priorityMembersWalkCTE = `
with recursive member_children as materialized (
	select parent_key, key from issues where parent_key is not null
),
members_seed as (
	select newest.from_id as key, newest.to_id as priority
	from (
		` + prioritystore.AdvancesTupleRead(`, t.asserted`, ``) + `
	) newest
	join issues i on i.key = newest.from_id
	where newest.asserted
),
` + prioritystore.AdvancesMemberWalk("member_children", refs.IssueDepthCap) + `,
walk as materialized (
	select priority as priority_id,
	       key as issue_key,
	       bool_or(depth = 0) as own,
	       bool_or(depth > 0) as inherited
	from members_spread
	group by priority, key
)`

// priorityMembersDifferenceTerms follow priorityMembersWalkCTE: `tbl` is priority_members read
// once, and `only_tbl` and `only_walk` are the rows each side holds that the other does not hold
// with the same own and inherited, each with its own side's values. The census counts the
// differences from these two terms and takes its samples from them, so the counts and the samples
// read one predicate.
const priorityMembersDifferenceTerms = `,
tbl as materialized (
	select priority_id, issue_key, own, inherited from priority_members
),
only_tbl as (
	select t.priority_id, t.issue_key, t.own, t.inherited
	from tbl t
	left join walk w on w.priority_id = t.priority_id and w.issue_key = t.issue_key
	where w.priority_id is null
	   or t.own is distinct from w.own
	   or t.inherited is distinct from w.inherited
),
only_walk as (
	select w.priority_id, w.issue_key, w.own, w.inherited
	from walk w
	left join tbl t on t.priority_id = w.priority_id and t.issue_key = w.issue_key
	where t.priority_id is null
	   or w.own is distinct from t.own
	   or w.inherited is distinct from t.inherited
)`

// priorityMemberFieldsDifferingQuery reads the rows of priority_members whose stored fields are not
// their issue's (PriorityMemberFields), each with both: the census counts them and takes its
// samples from them, so the count and the samples read one predicate. A row whose issue is gone has
// no issue to differ from, and the pairs' census names it (only_in_table).
const priorityMemberFieldsDifferingQuery = `
	select m.priority_id, m.issue_key,
	       m.project_key, m.status, m.closed_at, m.claimed, m.last_seq::bigint, m.last_event_at, m.last_event_at_seq,
	       i.project_key, i.status, i.closed_at, i.claimed_by is not null, i.last_seq::bigint, i.last_event_at, i.last_event_at_seq
	from priority_members m
	join issues i on i.key = m.issue_key
	where (m.project_key, m.status, m.closed_at, m.claimed, m.last_seq, m.last_event_at, m.last_event_at_seq)
	      is distinct from (i.project_key, i.status, i.closed_at, i.claimed_by is not null, i.last_seq, i.last_event_at, i.last_event_at_seq)`

// CensusPriorityMembers compares priority_members against the recursive walk over priority_tuples
// and issues on database, and the fields each of its rows stores against its issue's, in one
// repeatable-read read-only transaction. Zero differences means the projection equals its sources,
// counted and digested.
func CensusPriorityMembers(ctx context.Context, database *store.Store) (*PriorityMembersReport, error) {
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return nil, fmt.Errorf("begin priority_members census transaction: %w", err)
	}
	defer tx.Rollback(ctx)
	var report PriorityMembersReport
	if err := tx.QueryRow(ctx, priorityMembersWalkCTE+priorityMembersDifferenceTerms+`,
		`+priorityMembersSummary("tbl_summary", "tbl")+`,
		`+priorityMembersSummary("walk_summary", "walk")+`,
		fields_differing as (`+priorityMemberFieldsDifferingQuery+`
		)
		select (select cnt from tbl_summary),
		       (select digest from tbl_summary),
		       (select cnt from walk_summary),
		       (select digest from walk_summary),
		       (select count(*) from only_tbl),
		       (select count(*) from only_walk),
		       (select count(*) from fields_differing)
	`).Scan(
		&report.TableCount,
		&report.TableDigest,
		&report.WalkCount,
		&report.WalkDigest,
		&report.OnlyInTable,
		&report.OnlyInWalk,
		&report.FieldsDiffering,
	); err != nil {
		return nil, fmt.Errorf("read priority_members census summary: %w", err)
	}

	if report.OnlyInTable > 0 {
		diffs, err := readPriorityMemberDiffs(ctx, tx, "only_tbl")
		if err != nil {
			return nil, fmt.Errorf("read priority_members only_in_table samples: %w", err)
		}
		report.ReportedOnlyInTable = diffs
	}
	if report.OnlyInWalk > 0 {
		diffs, err := readPriorityMemberDiffs(ctx, tx, "only_walk")
		if err != nil {
			return nil, fmt.Errorf("read priority_members only_in_walk samples: %w", err)
		}
		report.ReportedOnlyInWalk = diffs
	}
	if report.FieldsDiffering > 0 {
		diffs, err := readPriorityMemberFieldsDiffs(ctx, tx)
		if err != nil {
			return nil, fmt.Errorf("read priority_members fields_differ samples: %w", err)
		}
		report.ReportedFieldsDiffering = diffs
	}
	return &report, nil
}

// readPriorityMemberFieldsDiffs reads the first reportedDifferences rows of
// priorityMemberFieldsDifferingQuery in the order the report prints them.
func readPriorityMemberFieldsDiffs(ctx context.Context, tx pgx.Tx) ([]PriorityMemberFieldsDifference, error) {
	rows, err := tx.Query(ctx, priorityMemberFieldsDifferingQuery+`
		order by m.priority_id collate "C", m.issue_key collate "C"
		limit `+strconv.Itoa(reportedDifferences))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (PriorityMemberFieldsDifference, error) {
		var d PriorityMemberFieldsDifference
		targets := append([]any{&d.PriorityID, &d.IssueKey}, d.Stored.scanTargets()...)
		err := row.Scan(append(targets, d.Issue.scanTargets()...)...)
		return d, err
	})
}

// priorityMembersSummary is the term name, which counts the rows of the term from, one of the two
// sides, and digests them in one order: the md5 of each row's fields, joined in (priority_id,
// issue_key) order under collate "C".
func priorityMembersSummary(name, from string) string {
	return name + ` as (
			select count(*) as cnt,
			       coalesce(
			         md5(string_agg(
			           md5(priority_id || E'\x1f' || issue_key || E'\x1f' || own::text || E'\x1f' || inherited::text),
			           ','
			           order by priority_id collate "C", issue_key collate "C"
			         )),
			         md5('')
			       ) as digest
			from ` + from + `
		)`
}

// readPriorityMemberDiffs reads the first reportedDifferences rows of term, one of the two
// difference terms of priorityMembersDifferenceTerms, in the order the report prints them.
func readPriorityMemberDiffs(ctx context.Context, tx pgx.Tx, term string) ([]PriorityMemberDifference, error) {
	rows, err := tx.Query(ctx, priorityMembersWalkCTE+priorityMembersDifferenceTerms+`
		select priority_id, issue_key, own, inherited
		from `+term+`
		order by priority_id collate "C", issue_key collate "C"
		limit `+strconv.Itoa(reportedDifferences))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[PriorityMemberDifference])
}
