package api

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// keyedMemberTerms is the walk over the members of each priority keyed through
// issues_parent_key, in the place of priorityMemberTerms: the seed (members_seed), which reads the
// relations from two arrays by their subscripts ($1 the issue keys, $2 the priority ids) where
// priorityMemberTerms reads them from the tuple log for the live priorities ($1), the step from
// each member to its children by a lateral probe of issues_parent_key that `offset 0` keeps the
// planner from flattening into a join it may hash (members_spread), and the distinct members
// (members). It is the one text of that walk, which priorityNewestEventKeyedWalkQuery,
// keyedWalkOverMainsNewestEventQuery and keyedMemberWalkQuery are each built from, so the three
// take the same walk by construction. It is written out whole, with the depth cap
// (parentDepthCapSQL) as it stands at this commit, for the reason
// priorityNewestEventKeyedWalkQuery is.
const keyedMemberTerms = `members_seed as (
		select ($1::text[])[i] as key, ($2::text[])[i] as priority
		from generate_subscripts($1::text[], 1) as seed(i)
	), members_spread as (
		select s.key, s.priority, 0 as depth from members_seed s
		union all
		select c.key, m.priority, m.depth + 1
		from members_spread m
		cross join lateral (
			select c.key from issues c where c.parent_key = m.key offset 0
		) c
		where m.depth < 32
	), members as (
		select distinct key, priority from members_spread
	)`

// priorityNewestEventKeyedWalkQuery is the newest event alone, as #5316 read it in a statement of
// its own, with every read of issues keyed: a candidate that TestStatementTimings measures beside
// the priorities read's statement, on the seed and on production, and that the plan test
// (TestPriorityNewestEventReadsOneEventOfEachMember) holds to one event of each member issue and
// an index condition on every scan (requireOneEventOfEachMember, requireEveryScanKeyed). The walk
// steps from each member to its children through issues_parent_key, and each member issue's own
// issues row is read through issues_pkey, each written as a lateral probe that `offset 0` keeps
// the planner from flattening into a join it may hash; the event of last_seq is read by a probe
// like that of priorityReadQuery (last_seq_event). The issues row and the event are read inside a
// materialized CTE (member_event) for the distinct keys of `members` (member_issue), and the one
// time of each issue is joined back to `members`. The event's probe names i alone, but i is
// itself a lateral on member_issue, so the probe too runs only after the walk and its dedupe; the
// fence keeps the join to `members` above both probes, so each runs once for each member issue.
// Its walk is keyedMemberTerms, the walk keyedMemberWalkQuery reads alone. It takes the relations
// as two arrays ($1 the issue keys, $2 the priority ids) and the projects as $3. The text and its
// walk are written out rather than built from the server's constants, with the depth cap
// (parentDepthCapSQL) and the project filter as they stand at this commit, because a run on
// production takes the text from the measurement's log and checks it by its sha256.
const priorityNewestEventKeyedWalkQuery = `with recursive ` + keyedMemberTerms + `, member_event as materialized (
		select member_issue.key, last_seq_event.created_at
		from (select distinct key from members) member_issue
		cross join lateral (
			select i.key, i.last_seq, i.project_key from issues i where i.key = member_issue.key offset 0
		) i
		cross join lateral (
			select last_seq_event.created_at
			from events last_seq_event
			where last_seq_event.issue_key = i.key and last_seq_event.seq = i.last_seq
			limit 1
		) last_seq_event
		where (cardinality($3::text[]) = 0 or i.project_key = any($3::text[]))
	)
	select m.priority, max(member_event.created_at)
	from members m
	join member_event on member_event.key = m.key
	group by m.priority`

// livePriorityIDs is the id of each live priority of database, in the order the priorities read
// lists them (prioritystore.List).
func livePriorityIDs(t *testing.T, database *store.Store) []string {
	t.Helper()
	nodes, err := prioritystore.List(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("read the live priorities: %v", err)
	}
	ids := make([]string, 0, len(nodes))
	for _, node := range nodes {
		ids = append(ids, node.ID)
	}
	return ids
}

// newestEventWalkCTE is the name EXPLAIN gives the plan of the walk over each priority's members,
// the recursive CTE every newest event text descends through.
const newestEventWalkCTE = "CTE members_spread"
