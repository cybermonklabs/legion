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

// priorityMembersCensus is the census of priority_members against the authoritative `advances`
// membership, which its walk computes from priority_tuples and issues.parent_key with the
// priorities read's own downward walk (prioritystore.AdvancesMemberWalk, which
// api/priority_queries.go's priorityMemberTerms splice), over live and gone priorities alike and
// restricted to existing issues, bounded by refs.IssueDepthCap (32). No field of a row is null, and
// each side's digest reads the rows in (priority_id, issue_key) order under collate "C".
var priorityMembersCensus = tableWalkCensus{
	table: "priority_members",
	terms: `member_children as materialized (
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
` + prioritystore.AdvancesMemberWalk("member_children", refs.IssueDepthCap),
	walk: `select priority as priority_id,
	       key as issue_key,
	       bool_or(depth = 0) as own,
	       bool_or(depth > 0) as inherited
	from members_spread
	group by priority, key`,
	keys:   []string{"priority_id", "issue_key"},
	values: []string{"own", "inherited"},
	digest: `priority_id, issue_key, own::text, inherited::text`,
	sample: `priority_id, issue_key, own, inherited`,
	order:  `priority_id collate "C", issue_key collate "C"`,
}

// CensusPriorityMembers compares priority_members against the recursive walk over priority_tuples
// and issues on database, in one repeatable-read read-only transaction (priorityMembersCensus).
// Zero differences means the projection equals its sources, counted and digested.
func CensusPriorityMembers(ctx context.Context, database *store.Store) (*PriorityMembersReport, error) {
	return censusTableWalk[PriorityMemberDifference](ctx, database, priorityMembersCensus)
}
