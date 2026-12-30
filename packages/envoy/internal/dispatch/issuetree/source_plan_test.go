package issuetree

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestTheTreeFindsWhatIsPlacedUnderEachParentByTheIndexIntoANode(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted)
			select 'interaction','child-'||n,'part_of','lens','parent-'||n%2000,now(),'{"kind":"user","id":"alice"}'::jsonb,0,true
			from generate_series(1,20000) n`,
		`insert into graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted)
			select 'lens','lens-'||n,'part_of',case n%2 when 0 then 'comment' else 'message' end,'post-'||n%2000,now(),'{"kind":"user","id":"alice"}'::jsonb,0,true
			from generate_series(1,20000) n`,
		`analyze graph_tuples`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	source := NewStoreSource(database.Pool, "TREE-1", model.Actor{Kind: "user", ID: "alice"}, model.Viewer{Open: true, All: true})
	parents := source.arguments([]Position{{Kind: "lens", ID: "parent-1"}, {Kind: "lens", ID: "parent-2"}, {Kind: "comment", ID: "post-1"}, {Kind: "comment", ID: "post-2"}})
	keys := explaintest.NewIndexKeys(database.Pool)
	byKey := map[string]string{"graph_tuples": explaintest.AnyIndex}
	explaintest.RequireEachRowProbedOnce(t, ctx, database.Pool, keys, byKey, "the count of each parent's children", nil,
		explaintest.Statement{SQL: countTreeSource, Args: parents})
	explaintest.RequireEachRowProbedOnce(t, ctx, database.Pool, keys, byKey, "the read of each parent's children", nil,
		explaintest.Statement{SQL: readTreeSource, Args: append(parents, MaxChildren)})
}
