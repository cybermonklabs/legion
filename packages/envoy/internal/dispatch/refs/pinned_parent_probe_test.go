package refs

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestALensOnARetiredHiddenDocumentNamesNoParent(t *testing.T) {
	t.Parallel()
	ctx := WithResultNodes(context.Background())
	database := storetest.Open(t)
	seedNodeAccess(t, ctx, database.Pool)
	seedInOneTransaction(t, ctx, database.Pool, "lens on a document of PRIV", []struct{ what, statement string }{
		{"place the lens", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('lens', '` + accessPublicLens + `', 'part_of', 'artifact', 'PRIV-1/secret', now(), '{"kind":"user","id":"alice"}', 0)`},
	})
	for _, retired := range []bool{false, true} {
		if retired {
			if _, err := database.Pool.Exec(ctx, `insert into artifact_retirements (artifact_id) values ($1::uuid)`, accessPrivateDocument); err != nil {
				t.Fatal(err)
			}
		}
		for _, reader := range []struct {
			who   model.Actor
			reads bool
		}{{accessOutsider, false}, {accessInsider, true}} {
			node, found, err := Node(ctx, database.Pool, reader.who, graphstore.KindLens, accessPublicLens, false)
			if err != nil || !found {
				t.Fatalf("%s reads the lens: found %t, %v", reader.who.ID, found, err)
			}
			t.Logf("retired %t: %s reads the parent %+v", retired, reader.who.ID, node.Parent)
			if (node.Parent != nil) != reader.reads {
				t.Errorf("retired %t: %s reads the parent %+v, want one %t", retired, reader.who.ID, node.Parent, reader.reads)
			}
		}
	}
}
