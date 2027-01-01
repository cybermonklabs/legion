package issuetree

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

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
		`insert into graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted)
			select 'interaction','child-'||n,'part_of','lens','parent-'||n%2000,now(),'{"kind":"user","id":"alice"}'::jsonb,0,true
			from generate_series(1,20000) n`,
		`analyze graph_tuples`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	source := NewStoreSource(database.Pool, "TREE-1", model.Actor{Kind: "user", ID: "alice"}, model.Viewer{Open: true, All: true})
	positions := []Position{{Kind: "lens", ID: "parent-1"}, {Kind: "lens", ID: "parent-2"}}
	for _, p := range positions {
		source.placed[branchOwner{p.Kind, p.ID}] = true
	}
	parents := source.arguments(positions)
	keys := explaintest.NewIndexKeys(database.Pool)
	byKey := map[string]string{"graph_tuples": explaintest.AnyIndex}
	const childrenOfAParent = " ran 2 time(s) under ((to_kind = p.kind) AND (to_id = p.id)"
	const placeOfANode = " under ((from_kind = child.kind) AND (from_id = child.id)"
	for _, read := range []struct {
		name string
		explaintest.Statement
		probe string
	}{
		{"the walk from each parent up to the issue", explaintest.Statement{SQL: placedOwners, Args: []any{
			[]string{"lens", "lens"}, []string{"parent-1", "parent-2"}, source.issue, source.actor, source.viewer,
		}}, placeOfANode},
		{"the count of each parent's children", explaintest.Statement{SQL: countTreeSource, Args: parents}, childrenOfAParent},
		{"the read of each parent's children", explaintest.Statement{SQL: readTreeSource, Args: append(parents, MaxChildren)}, childrenOfAParent},
	} {
		for _, mode := range explaintest.PlanCacheModes {
			plan := explaintest.ExplainAfter(t, ctx, database.Pool, nil, read.Statement, mode, "json")
			forbidden, allowed := explaintest.UnprobedReads(t, keys, plan, byKey)
			forbidden = slices.DeleteFunc(forbidden, func(line string) bool {
				return strings.HasPrefix(line, "CTE Scan on placed ran ") || strings.HasPrefix(line, "CTE Scan on stale_walk ran ")
			})
			if len(forbidden) > 0 {
				t.Errorf("%s under %s reads its batch more than once or a table other than by its key:\n  %s\nplan:\n%s",
					read.name, mode, strings.Join(forbidden, "\n  "), explaintest.Outline(t, plan))
			}
			if !slices.ContainsFunc(allowed, func(line string) bool {
				return strings.Contains(line, " on graph_tuples using ") && strings.Contains(line, read.probe)
			}) {
				t.Errorf("%s under %s does not find the edges of each node by an index:\n  %s", read.name, mode, strings.Join(allowed, "\n  "))
			}
			t.Logf("%s under %s:\n  %s", read.name, mode, strings.Join(allowed, "\n  "))
		}
	}
}
