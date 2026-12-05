package graphcensus

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

func (d PriorityMemberDifference) censusFields() string {
	return fmt.Sprintf("priority=%s issue=%s own=%t inherited=%t", d.PriorityID, d.IssueKey, d.Own, d.Inherited)
}

// PriorityMembersReport is the census of priority_members against the recursive walk over its two
// sources (`priority_tuples` and `issues.parent_key`), taken in one read-only repeatable-read
// transaction so both sides read one snapshot.
type PriorityMembersReport = tableWalkReport[PriorityMemberDifference]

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
// with the same own and inherited, each with its own side's values.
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

// CensusPriorityMembers compares priority_members against the recursive walk over priority_tuples
// and issues on database, in one repeatable-read read-only transaction. Zero differences means
// the projection equals its sources, counted and digested.
func CensusPriorityMembers(ctx context.Context, database *store.Store) (*PriorityMembersReport, error) {
	return censusTableWalk[PriorityMemberDifference](ctx, database, "priority_members",
		priorityMembersWalkCTE+priorityMembersDifferenceTerms, priorityMembersSummary,
		`priority_id, issue_key, own, inherited`, `priority_id collate "C", issue_key collate "C"`)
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
