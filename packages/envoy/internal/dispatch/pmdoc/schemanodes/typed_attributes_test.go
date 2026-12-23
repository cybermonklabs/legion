package schemanodes

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const futureAttributeKey = "future_attribute_key"

// contentShapeSince is the version from which a build reads and creates a requirement, plan task,
// check or reading whose children keep block+ and break the type's own paragraph+, the since and
// the creatable_since of each of their content_versions entries: this build's own version.
func contentShapeSince() int { return pmdoc.BuiltSchemaVersion() }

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
	// The store holds the block schema at this build's version, so each type node decodes strictly,
	// a content_versions entry and its creatable_since included.
	if version := readSchemaVersion(t, ctx, pool); version != pmdoc.BuiltSchemaVersion() {
		t.Fatalf("the migrated store holds block schema version %d, want this build's %d", version, pmdoc.BuiltSchemaVersion())
	}
	for _, name := range []string{"requirement", "plan_task", "check", "reading"} {
		node, held, err := graphstore.ReadNode[SupertagAttributes](ctx, pool, KindSupertag, name)
		if err != nil || !held {
			t.Fatalf("read the supertag %s strictly: held %t, %v", name, held, err)
		}
		entry, declared := node.Attributes.(SupertagAttributes).ContentVersions[string(pmdoc.BlockContentBlocks)]
		if since := contentShapeSince(); !declared || entry.Since != since || entry.CreatableSince == nil || *entry.CreatableSince != since {
			t.Errorf("supertag %s carries content_versions %+v, want %s read and created from %d",
				name, node.Attributes.(SupertagAttributes).ContentVersions, pmdoc.BlockContentBlocks, since)
		}
	}
}

// readSchemaVersion is the block schema version the store holds, as Read reads it.
func readSchemaVersion(t *testing.T, ctx context.Context, pool *store.Pool) int {
	t.Helper()
	var version int
	batch := &pgx.Batch{}
	queueSchemaVersion(batch, &version)
	if err := pool.SendBatch(ctx, batch).Close(); err != nil {
		t.Fatalf("read the block schema version: %v", err)
	}
	return version
}

// A store a newer build migrated, above this build's version, installs at this build's version. It
// keeps each content_versions entry, since this build declares the key and the read of a newer store
// skips only a key the build does not declare, and ignores a member of the entry that a later
// release adds; the install then reads a requirement holding a list and creates one, as the entry
// is created from this build's version.
func TestANewerSchemaStoreInstallsAtTheBuiltVersion(t *testing.T) {
	pool := storetest.Open(t).Pool
	ctx := context.Background()
	plantFutureSchemaAttribute(t, ctx, pool, "callout")
	if tag, err := pool.Exec(ctx, `
		update graph_nodes set attributes = jsonb_set(attributes, '{content_versions,block+,kept_when_read}', 'false'::jsonb)
		where kind = 'supertag' and id = 'requirement' and state = 'live' and attributes #> '{content_versions,block+}' is not null
	`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("add a later release's member to requirement's content_versions entry: %v, %v", tag, err)
	}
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
	widened := pmdoc.Element{Kind: pmdoc.ContentElement, Block: "requirement", Name: string(pmdoc.BlockContentBlocks)}
	if entry, declared := widened.ContentVersions(); !declared || entry.Since != contentShapeSince() || entry.CreatableSince == nil || *entry.CreatableSince != contentShapeSince() {
		t.Errorf("the newer store installs %s as %+v, %t; want it read and created from %d", widened, entry, declared, contentShapeSince())
	}
	const listed = ":::requirement{#r1}\nThe rule.\n\n- one\n:::\n"
	if _, err := pmdoc.Parse(listed); err != nil {
		t.Errorf("read a requirement holding a list under the newer store's schema: %v", err)
	}
	if _, err := pmdoc.ParseForWrite(listed, nil); err != nil {
		t.Errorf("create a requirement holding a list under the newer store's schema: %v", err)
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
