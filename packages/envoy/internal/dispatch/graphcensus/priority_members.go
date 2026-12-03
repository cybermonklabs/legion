package graphcensus

import (
	"context"
	"fmt"
	"io"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// PriorityMemberDifference is one disagreement between priority_members and the recursive walk
// over priority_tuples and issues.
type PriorityMemberDifference struct {
	PriorityID string
	IssueKey   string
	Own        bool
	Inherited  bool
	OtherOwn   *bool
	OtherInh   *bool
}

// PriorityMembersReport is the census of priority_members against the recursive walk over its two
// sources (`priority_tuples` and `issues.parent_key`), taken in one read-only repeatable-read
// transaction so both sides read one snapshot.
type PriorityMembersReport struct {
	TableCount          int64
	WalkCount           int64
	TableDigest         string
	WalkDigest          string
	OnlyInTable         int64
	OnlyInWalk          int64
	ReportedOnlyInTable []PriorityMemberDifference
	ReportedOnlyInWalk  []PriorityMemberDifference
}

// Differences is the total number of disagreements in both directions.
func (r *PriorityMembersReport) Differences() int64 {
	return r.OnlyInTable + r.OnlyInWalk
}

// Equal answers whether priority_members matches the walk with zero differences, equal counts,
// and identical digests.
func (r *PriorityMembersReport) Equal() bool {
	return r.OnlyInTable == 0 && r.OnlyInWalk == 0 &&
		r.TableCount == r.WalkCount && r.TableDigest == r.WalkDigest
}

// Write prints the census summary and up to reportedDifferences disagreements per direction.
func (r *PriorityMembersReport) Write(w io.Writer) {
	fmt.Fprintf(w, "census: priority_members table=%s walk=%s table_md5=%s walk_md5=%s only_in_table=%s only_in_walk=%s\n",
		pgmigrate.Thousands(r.TableCount), pgmigrate.Thousands(r.WalkCount),
		r.TableDigest, r.WalkDigest,
		pgmigrate.Thousands(r.OnlyInTable), pgmigrate.Thousands(r.OnlyInWalk))
	for _, d := range r.ReportedOnlyInTable {
		fmt.Fprintf(w, "census: priority_members only_in_table priority=%s issue=%s own=%t inherited=%t\n",
			d.PriorityID, d.IssueKey, d.Own, d.Inherited)
	}
	if r.OnlyInTable > int64(len(r.ReportedOnlyInTable)) {
		fmt.Fprintf(w, "census: priority_members and %s more only_in_table not printed\n",
			pgmigrate.Thousands(r.OnlyInTable-int64(len(r.ReportedOnlyInTable))))
	}
	for _, d := range r.ReportedOnlyInWalk {
		fmt.Fprintf(w, "census: priority_members only_in_walk priority=%s issue=%s own=%t inherited=%t\n",
			d.PriorityID, d.IssueKey, d.Own, d.Inherited)
	}
	if r.OnlyInWalk > int64(len(r.ReportedOnlyInWalk)) {
		fmt.Fprintf(w, "census: priority_members and %s more only_in_walk not printed\n",
			pgmigrate.Thousands(r.OnlyInWalk-int64(len(r.ReportedOnlyInWalk))))
	}
	if r.Equal() {
		fmt.Fprintln(w, "census: priority_members ok")
	} else {
		fmt.Fprintf(w, "census: priority_members REFUSED (%s difference(s))\n", pgmigrate.Thousands(r.Differences()))
	}
}

// priorityMembersWalkCTE computes the authoritative `advances` membership from priority_tuples
// and issues.parent_key using the downward walk (matching api/priority_queries.go's
// priorityMemberTerms), over live and gone priorities alike and restricted to existing issues,
// bounded by refs.IssueDepthCap (32).
var priorityMembersWalkCTE = `
with recursive member_children as materialized (
	select parent_key, key from issues where parent_key is not null
),
members_seed as (
	select newest.from_id as issue_key, newest.to_id as priority_id
	from (
		` + prioritystore.AdvancesTupleRead(`, t.asserted`, ``) + `
	) newest
	join issues i on i.key = newest.from_id
	where newest.asserted
),
members_spread as (
	select s.priority_id, s.issue_key, 0 as depth
	from members_seed s
	union all
	select m.priority_id, c.key, m.depth + 1
	from members_spread m
	join member_children c on c.parent_key = m.issue_key
	where m.depth < ` + strconv.Itoa(refs.IssueDepthCap) + `
),
walk as materialized (
	select priority_id,
	       issue_key,
	       bool_or(depth = 0) as own,
	       bool_or(depth > 0) as inherited
	from members_spread
	group by priority_id, issue_key
)`

// CensusPriorityMembers compares priority_members against the recursive walk over priority_tuples
// and issues on database, in one repeatable-read read-only transaction. Zero differences means
// the projection equals its sources, counted and digested.
func CensusPriorityMembers(ctx context.Context, database *store.Store) (*PriorityMembersReport, error) {
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return nil, fmt.Errorf("begin priority_members census transaction: %w", err)
	}
	defer tx.Rollback(ctx)
	return CensusPriorityMembersTx(ctx, tx)
}

// CensusPriorityMembersTx runs the priority_members census inside an existing read-only
// repeatable-read transaction so a caller (such as a combined store census Job) can read it in
// the same snapshot as other projections.
func CensusPriorityMembersTx(ctx context.Context, tx pgx.Tx) (*PriorityMembersReport, error) {
	var report PriorityMembersReport
	if err := tx.QueryRow(ctx, priorityMembersWalkCTE+`,
		tbl as materialized (
			select priority_id, issue_key, own, inherited from priority_members
		),
		tbl_summary as (
			select count(*) as cnt,
			       coalesce(
			         md5(string_agg(
			           md5(priority_id || E'\x1f' || issue_key || E'\x1f' || own::text || E'\x1f' || inherited::text),
			           ','
			           order by priority_id collate "C", issue_key collate "C"
			         )),
			         md5('')
			       ) as digest
			from tbl
		),
		walk_summary as (
			select count(*) as cnt,
			       coalesce(
			         md5(string_agg(
			           md5(priority_id || E'\x1f' || issue_key || E'\x1f' || own::text || E'\x1f' || inherited::text),
			           ','
			           order by priority_id collate "C", issue_key collate "C"
			         )),
			         md5('')
			       ) as digest
			from walk
		),
		only_tbl as (
			select t.priority_id, t.issue_key
			from tbl t
			left join walk w on w.priority_id = t.priority_id and w.issue_key = t.issue_key
			where w.priority_id is null
			   or t.own is distinct from w.own
			   or t.inherited is distinct from w.inherited
		),
		only_walk as (
			select w.priority_id, w.issue_key
			from walk w
			left join tbl t on t.priority_id = w.priority_id and t.issue_key = w.issue_key
			where t.priority_id is null
			   or w.own is distinct from t.own
			   or w.inherited is distinct from t.inherited
		)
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
		return nil, fmt.Errorf("read priority_members census summary: %w", err)
	}

	if report.OnlyInTable > 0 {
		diffs, err := readPriorityMemberDiffs(ctx, tx, priorityMembersWalkCTE+`
			select t.priority_id, t.issue_key, t.own, t.inherited, w.own, w.inherited
			from priority_members t
			left join walk w on w.priority_id = t.priority_id and w.issue_key = t.issue_key
			where w.priority_id is null
			   or t.own is distinct from w.own
			   or t.inherited is distinct from w.inherited
			order by t.priority_id collate "C", t.issue_key collate "C"
			limit `+strconv.Itoa(reportedDifferences))
		if err != nil {
			return nil, fmt.Errorf("read priority_members only_in_table samples: %w", err)
		}
		report.ReportedOnlyInTable = diffs
	}
	if report.OnlyInWalk > 0 {
		diffs, err := readPriorityMemberDiffs(ctx, tx, priorityMembersWalkCTE+`
			select w.priority_id, w.issue_key, w.own, w.inherited, t.own, t.inherited
			from walk w
			left join priority_members t on t.priority_id = w.priority_id and t.issue_key = w.issue_key
			where t.priority_id is null
			   or w.own is distinct from t.own
			   or w.inherited is distinct from t.inherited
			order by w.priority_id collate "C", w.issue_key collate "C"
			limit `+strconv.Itoa(reportedDifferences))
		if err != nil {
			return nil, fmt.Errorf("read priority_members only_in_walk samples: %w", err)
		}
		report.ReportedOnlyInWalk = diffs
	}
	return &report, nil
}

func readPriorityMemberDiffs(ctx context.Context, tx pgx.Tx, query string) ([]PriorityMemberDifference, error) {
	rows, err := tx.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var diffs []PriorityMemberDifference
	for rows.Next() {
		var d PriorityMemberDifference
		if err := rows.Scan(&d.PriorityID, &d.IssueKey, &d.Own, &d.Inherited, &d.OtherOwn, &d.OtherInh); err != nil {
			return nil, err
		}
		diffs = append(diffs, d)
	}
	return diffs, rows.Err()
}
