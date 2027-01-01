package issuetree

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// TestTheTreeFindsWhatIsPlacedUnderEachParentByTheIndexIntoANode reads what is placed under two
// lenses and two comments, one of them named message by what is placed on it, out of many placements.
func TestTheTreeFindsWhatIsPlacedUnderEachParentByTheIndexIntoANode(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into projects (key,name,default_assignee) values ('TREE','Tree fixtures','alice')`,
		`insert into issues (key,project_key,number,title,created_by,rank)
			values ('TREE-1','TREE',1,'Placed nodes','{"kind":"user","id":"alice"}','a')`,
		`insert into graph_nodes (kind,id,supertag,visibility,state,attributes,made_at,made_by,source_event,project_key)
			select 'lens','parent-'||n,'lens','project','live','{}',now(),'{"kind":"user","id":"alice"}',0,'TREE'
			from generate_series(1,2) n`,
		`insert into graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted)
			select 'lens','parent-'||n,'part_of','issue','TREE-1',now(),'{"kind":"user","id":"alice"}'::jsonb,0,true
			from generate_series(1,2) n`,
		`insert into comments (id,issue_key,author,body)
			select ('00000000-0000-4000-8000-'||lpad(n::text,12,'0'))::uuid,'TREE-1','{"kind":"user","id":"alice"}','A post with nodes'
			from generate_series(1,2) n`,
		`insert into graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted)
			select 'interaction','child-'||n,'part_of','lens','parent-'||n%2000,now(),'{"kind":"user","id":"alice"}'::jsonb,0,true
			from generate_series(1,20000) n`,
		`insert into graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted)
			select 'lens','lens-'||n,'part_of',case n%2 when 0 then 'comment' else 'message' end,'00000000-0000-4000-8000-'||lpad((n%2000)::text,12,'0'),
				now(),'{"kind":"user","id":"alice"}'::jsonb,0,true
			from generate_series(1,20000) n`,
		`analyze graph_tuples`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	source := NewStoreSource(database.Pool, "TREE-1", model.Actor{Kind: "user", ID: "alice"}, model.Viewer{Open: true, All: true})
	parents := source.arguments([]Position{{Kind: "lens", ID: "parent-1"}, {Kind: "lens", ID: "parent-2"},
		{Kind: "comment", ID: "00000000-0000-4000-8000-000000000001"}, {Kind: "comment", ID: "00000000-0000-4000-8000-000000000002"}})
	keys := explaintest.NewIndexKeys(database.Pool)
	byKey := map[string]string{"graph_tuples": explaintest.AnyIndex}
	for _, read := range []struct {
		name string
		explaintest.Statement
	}{
		{"the count of each parent's children", explaintest.Statement{SQL: countTreeSource, Args: parents}},
		{"the read of each parent's children", explaintest.Statement{SQL: readTreeSource, Args: append(parents, MaxChildren)}},
	} {
		for _, mode := range explaintest.PlanCacheModes {
			plan := explaintest.ExplainAfter(t, ctx, database.Pool, nil, read.Statement, mode, "json")
			forbidden, allowed := explaintest.UnprobedReads(t, keys, plan, byKey)
			// Each of these walks holds the ancestors of one node alone, so a scan of it for each parent reads no batch again.
			forbidden = slices.DeleteFunc(forbidden, func(line string) bool {
				return strings.HasPrefix(line, "CTE Scan on placed ran ") || strings.HasPrefix(line, "CTE Scan on stale_walk ran ")
			})
			if len(forbidden) > 0 {
				t.Errorf("%s under %s reads its batch more than once or a table other than by its key:\n  %s\nplan:\n%s",
					read.name, mode, strings.Join(forbidden, "\n  "), explaintest.Outline(t, plan))
			}
			if !slices.ContainsFunc(allowed, func(line string) bool {
				return strings.Contains(line, " on graph_tuples") && strings.Contains(line, " ran 4 time(s)") &&
					strings.Contains(line, " under ((to_kind = ANY (ARRAY[p.kind, ") && strings.Contains(line, " AND (to_id = p.id)")
			}) {
				t.Errorf("%s under %s does not find what is placed under each parent by the index into a node:\n  %s", read.name, mode, strings.Join(allowed, "\n  "))
			}
			t.Logf("%s under %s:\n  %s", read.name, mode, strings.Join(allowed, "\n  "))
		}
	}
}
