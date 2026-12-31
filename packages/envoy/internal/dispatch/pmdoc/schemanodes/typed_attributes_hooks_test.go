//go:build testhooks

package schemanodes

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestEverySupertagHasATypedStruct(t *testing.T) {
	ctx := context.Background()
	pool := storetest.Open(t).Pool
	shapes := [...]graphstore.Attributes{SupertagAttributes{}, AttributeAttributes{}}
	rows, err := pool.Query(ctx, `
		select name from (
			select id as name from graph_nodes where kind = 'supertag'
			union
			select supertag from graph_nodes
		) names order by name
	`)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(names) == 0 {
		t.Fatalf("read the migrated store's supertags: %v, %v", names, err)
	}
	for _, name := range names {
		count := graphstore.AttributeStructsDeclaring(name)
		for _, shape := range shapes {
			if shape.HasSupertag(name) {
				count++
			}
		}
		if count != 1 {
			t.Errorf("supertag %q is declared by %d attribute structs, want exactly one", name, count)
		}
	}
	rows, err = pool.Query(ctx, `select kind, id, supertag from graph_nodes order by kind, id`)
	if err != nil {
		t.Fatal(err)
	}
	type address struct{ Kind, ID, Supertag string }
	nodes, err := pgx.CollectRows(rows, pgx.RowToStructByPos[address])
	if err != nil {
		t.Fatal(err)
	}
	for _, node := range nodes {
		var held bool
		var err error
		switch node.Supertag {
		case KindSupertag:
			_, held, err = graphstore.ReadNode[SupertagAttributes](ctx, pool, node.Kind, node.ID)
		case KindAttribute:
			_, held, err = graphstore.ReadNode[AttributeAttributes](ctx, pool, node.Kind, node.ID)
		default:
			_, held, err = graphstore.ReadAnyNode(ctx, pool, node.Kind, node.ID)
		}
		if err != nil || !held {
			t.Errorf("read %s/%s (supertag %s): held %t, %v", node.Kind, node.ID, node.Supertag, held, err)
		}
	}
	t.Logf("checked %d supertags and decoded %d nodes from the migrated store", len(names), len(nodes))
}
