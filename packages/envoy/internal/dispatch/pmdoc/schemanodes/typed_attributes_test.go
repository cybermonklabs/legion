package schemanodes

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

const futureAttributeKey = "future_attribute_key"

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
