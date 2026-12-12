package schemanodes

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const futureAttributeKey = "future_attribute_key"

// decodeSchema reads body, a block schema's JSON, failing the test when it does not decode.
func decodeSchema(t *testing.T, body []byte) pmdoc.BlockSchema {
	t.Helper()
	var value pmdoc.BlockSchema
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatalf("decode a block schema: %v", err)
	}
	return value
}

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

func TestANewerSchemaStoreInstallsAtTheBuiltVersion(t *testing.T) {
	pool := storetest.Open(t).Pool
	ctx := context.Background()
	plantFutureSchemaAttribute(t, ctx, pool, "callout")
	if err := InstallFromStore(ctx, pool); err != nil {
		t.Fatalf("install the newer block schema: %v", err)
	}
	if got, want := pmdoc.SchemaVersion(), pmdoc.BuiltSchemaVersion(); got != want {
		t.Errorf("installed schema version %d, want %d", got, want)
	}
	// The install can ignore the unknown key, but the ordinary graph read must still see it.
	if _, _, err := graphstore.ReadNode[AttributeAttributes](ctx, pool, KindAttribute, "callout/kind"); err == nil || !strings.Contains(err.Error(), futureAttributeKey) {
		t.Fatalf("read the unmodified row directly: %v, want an error naming %q", err, futureAttributeKey)
	}
}

func TestStoreTypesInReadsAStoreANewerBuildMigrated(t *testing.T) {
	pool := storetest.Open(t).Pool
	ctx := context.Background()
	plantFutureSchemaAttribute(t, ctx, pool, "callout")
	if err := InstallFromStore(ctx, pool); err != nil {
		t.Fatalf("install the newer block schema: %v", err)
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := StoreTypesIn(ctx, tx); err != nil {
		t.Fatalf("StoreTypesIn on a newer store: %v", err)
	}
}

func TestANewerSupertagThatIsNoBlockTypeKeepsTheDecodeStrict(t *testing.T) {
	pool := storetest.Open(t).Pool
	ctx := context.Background()
	plantFutureSchemaAttribute(t, ctx, pool, "issue")
	if err := InstallFromStore(ctx, pool); err == nil || !strings.Contains(err.Error(), futureAttributeKey) {
		t.Fatalf("install with only a newer non-block supertag: %v, want an error naming %q", err, futureAttributeKey)
	}
}

func plantFutureSchemaAttribute(t *testing.T, ctx context.Context, pool *store.Pool, supertag string) {
	t.Helper()
	before := decodeSchema(t, pmdoc.SchemaJSON())
	t.Cleanup(func() {
		if err := pmdoc.Install(before); err != nil {
			t.Errorf("restore the installed schema: %v", err)
		}
	})
	if tag, err := pool.Exec(ctx, `
		update graph_nodes set attributes = attributes || jsonb_build_object('version', $2::int)
		where kind = 'supertag' and id = $1 and state = 'live'
	`, supertag, pmdoc.BuiltSchemaVersion()+1); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("raise the version of %s: %v, %v", supertag, tag, err)
	}
	if tag, err := pool.Exec(ctx, `
		update graph_nodes set attributes = attributes || jsonb_build_object($1::text, true)
		where kind = 'attribute' and id = 'callout/kind' and state = 'live'
	`, futureAttributeKey); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set the unknown key on callout/kind: %v, %v", tag, err)
	}
}
