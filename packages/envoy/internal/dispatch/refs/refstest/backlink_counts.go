package refstest

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const EveryEdge = `
	select from_kind, kind, to_kind, to_id from graph_ties
	union all
	select case when l.block_id = '' then l.from_kind when l.from_kind = 'artifact' then 'block' else l.from_kind || '_block' end,
		l.kind,
		case when l.to_kind <> 'block' then l.to_kind when l.to_id like 'ask/%' then 'ask_block'
			when l.to_id like 'comment/%' then 'comment_block' when l.to_id like 'lens/%' then 'lens_block' else 'block' end,
		l.to_id
	from text_links l
	left join artifacts document on l.from_kind = 'artifact' and l.block_id <> '' and document.id = l.from_id
	where (l.kind = 'mentions' or block_ref_listed(block_pointer_targets(document.ref_key || '#' || l.block_id, l.kind), l.to_id))`

const edgesIntoItsBlocks = ` union all
	select part.%[1]s_id::text, e.from_kind, e.kind from edge e
	join %[1]s_blocks part on part.node_id = e.to_id and part.position is not null
	where e.to_kind = '%[1]s_block' and part.%[1]s_id::text = any($2)`

func EdgeBacklinkCounts(t testing.TB, q store.Queryer, toKind string, ids, nodeKinds, excludeKinds []string) map[string]int {
	t.Helper()
	into := `select e.to_id, e.from_kind, e.kind from edge e where e.to_kind = $1 and e.to_id = any($2)`
	switch toKind {
	case "ask", "comment":
		into += fmt.Sprintf(edgesIntoItsBlocks, toKind)
	}
	rows, err := q.Query(context.Background(), `
		with edge as (
			select from_kind, kind, case to_kind when 'message' then 'comment' when 'message_block' then 'comment_block' else to_kind end to_kind,
				case to_kind when 'message_block' then 'comment/' || substr(to_id, 9) else to_id end to_id
			from (`+EveryEdge+`) every_edge)
		select counted.id, count(*)::int from (`+into+`) counted (id, from_kind, kind)
		where counted.from_kind = any($3) and not (counted.kind = any(coalesce($4::text[], '{}')))
		group by counted.id`, toKind, ids, nodeKinds, excludeKinds)
	if err != nil {
		t.Fatalf("count the edges into %s nodes: %v", toKind, err)
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var id string
		var count int
		if err := rows.Scan(&id, &count); err != nil {
			t.Fatalf("scan a count of the edges into a %s: %v", toKind, err)
		}
		counts[id] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the counts of the edges into %s nodes: %v", toKind, err)
	}
	return counts
}
