package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// meaningIndexNames is the name of each of meaningIndexes, in their order.
func meaningIndexNames() []string {
	names := make([]string, len(meaningIndexes))
	for i, index := range meaningIndexes {
		names[i] = index.Name
	}
	return names
}

// dropMeaningIndexes drops both binary graphs of store's database and returns store.
func dropMeaningIndexes(t *testing.T, store *Store) *Store {
	t.Helper()
	for _, index := range meaningIndexes {
		if _, err := store.Pool.Exec(context.Background(), "drop index if exists "+index.Name); err != nil {
			t.Fatalf("drop %s: %v", index.Name, err)
		}
	}
	requireMeaningIndexesReady(t, store, false, "with both binary graphs dropped")
	return store
}

// requireMeaningIndexesReady holds MeaningIndexesReady to want.
func requireMeaningIndexesReady(t *testing.T, store *Store, want bool, when string) {
	t.Helper()
	ready, err := store.MeaningIndexesReady(context.Background())
	if err != nil {
		t.Fatalf("%s: read whether the binary graphs are built: %v", when, err)
	}
	if ready != want {
		t.Fatalf("%s: MeaningIndexesReady answered %t, want %t", when, ready, want)
	}
}

// meaningIndexOnTable is what the catalog holds of one binary graph on embeddings.
type meaningIndexOnTable struct {
	oid        uint32
	definition string
}

// meaningIndexesOnTable is each of meaningIndexes that the catalog holds on embeddings, valid or
// not, by its name.
func meaningIndexesOnTable(t *testing.T, store *Store) map[string]meaningIndexOnTable {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), `select c.relname, c.oid, pg_get_indexdef(c.oid)
		from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = 'embeddings'::regclass and c.relname = any($1::text[])`, meaningIndexNames())
	if err != nil {
		t.Fatalf("read the binary graphs on embeddings: %v", err)
	}
	found := map[string]meaningIndexOnTable{}
	for rows.Next() {
		var name string
		var index meaningIndexOnTable
		if err := rows.Scan(&name, &index.oid, &index.definition); err != nil {
			t.Fatal(err)
		}
		found[name] = index
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return found
}

// No migration builds a binary graph: BuildSearchIndexes does, after the boot's migrations, so a
// boot never waits on one. The test reads every migration this package ships and fails on one
// whose SQL names a graph of meaningIndexes or the graphs' key or operator class.
func TestNoMigrationBuildsABinaryMeaningGraph(t *testing.T) {
	t.Parallel()
	migrations := shippedMigrations(t)
	if len(migrations) == 0 {
		t.Fatal("the migration set holds no migration, so the test would read nothing")
	}
	needles := append(meaningIndexNames(), "binary_quantize", meaningGraphOps)
	for _, migration := range migrations {
		for _, needle := range needles {
			if strings.Contains(migration.SQL, needle) {
				t.Errorf("migration %s names %q: the binary meaning graphs are built after the boot's migrations (BuildSearchIndexes), not by one", migration.Name, needle)
			}
		}
	}
}

// On a database that ran every migration and holds neither the search indexes nor the binary
// graphs, BuildSearchIndexes builds every search index and then both graphs, in that order, each
// with the key, operator class and partial predicate meaningIndex gives it. Between the drop and
// the build both reads answer false, a control that each can say no; after it both answer true.
func TestBuildSearchIndexesBuildsTheBinaryGraphsAfterTheSearchIndexes(t *testing.T) {
	t.Parallel()
	store := dropMeaningIndexes(t, withoutSearchIndexes(t))
	built, err := store.BuildSearchIndexes(context.Background())
	if err != nil {
		t.Fatalf("the build: %v", err)
	}
	if want := append(searchIndexNames(), meaningIndexNames()...); !slices.Equal(built, want) {
		t.Fatalf("the build built %q; want every search index and then both binary graphs, in order: %q", built, want)
	}
	requireSearchIndexesReady(t, store, true, "after the build")
	requireMeaningIndexesReady(t, store, true, "after the build")
	on := meaningIndexesOnTable(t, store)
	for _, kind := range []string{"comment_block", "document_block"} {
		index, found := on["embeddings_hamming_"+kind]
		if !found {
			t.Fatalf("the build left no embeddings_hamming_%s on embeddings: %v", kind, on)
		}
		for _, part := range []string{"USING hnsw", "binary_quantize(embedding)", "bit(1536)", "bit_hamming_ops", "'" + kind + "'::text", "embedding IS NOT NULL"} {
			if !strings.Contains(index.definition, part) {
				t.Errorf("embeddings_hamming_%s is %s; want it to hold %q", kind, index.definition, part)
			}
		}
	}
}

// A search waits for no binary graph. While a writer's transaction holds ROW EXCLUSIVE on
// embeddings, as a writer of vectors does, and the store's concurrent builds wait under a
// lock_timeout of 200 ms (locking.IndexBuildTimeout), the build builds every search index on
// search_items, which the writer holds no lock on, and SearchIndexesReady answers true; then the
// first graph's build commits its catalog row, gives up waiting for the writer and leaves the
// index INVALID, and MeaningIndexesReady answers false. Once the writer is gone, the next build
// drops that leftover and builds both graphs, and builds no search index, since each is valid.
func TestAFailedBinaryGraphBuildLeavesTheSearchIndexesReadyAndBuildsAgain(t *testing.T) {
	t.Parallel()
	store := dropMeaningIndexes(t, withoutSearchIndexes(t))
	ctx := context.Background()
	writer, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { writer.Close(context.Background()) })
	holding, err := writer.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holding.Exec(ctx, "lock table embeddings in row exclusive mode"); err != nil {
		t.Fatalf("hold ROW EXCLUSIVE on embeddings: %v", err)
	}
	store.locking.IndexBuildTimeout = 200 * time.Millisecond
	built, err := store.BuildSearchIndexes(ctx)
	var timedOut *pgmigrate.LockTimeoutError
	if !errors.As(err, &timedOut) || !slices.Equal(built, searchIndexNames()) {
		t.Fatalf("the build while a writer holds embeddings answered %q, %v; want every search index built and then a lock timeout", built, err)
	}
	requireSearchIndexesReady(t, store, true, "while the first binary graph's build is cut short")
	requireMeaningIndexesReady(t, store, false, "while the first binary graph's build is cut short")
	first := meaningIndexes[0].Name
	leftover := meaningIndexesOnTable(t, store)
	if index, found := leftover[first]; len(leftover) != 1 || !found || index.oid == 0 {
		t.Fatalf("the build cut short left %v on embeddings; want %s alone", leftover, first)
	}
	state, err := withConn(t, store, func(conn *pgx.Conn) (searchIndexCondition, error) {
		return searchIndexState(ctx, conn, "embeddings", first)
	})
	if err != nil || state != searchIndexLeftover {
		t.Fatalf("the catalog reads %s as %d, %v; want an INVALID leftover (%d)", first, state, err, searchIndexLeftover)
	}
	if err := holding.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	store.locking.IndexBuildTimeout = 0
	built, err = store.BuildSearchIndexes(ctx)
	if err != nil {
		t.Fatalf("the build once the writer is gone: %v", err)
	}
	if want := meaningIndexNames(); !slices.Equal(built, want) {
		t.Fatalf("the build once the writer is gone built %q; want both binary graphs alone, the leftover among them: %q", built, want)
	}
	if rebuilt := meaningIndexesOnTable(t, store)[first]; rebuilt.oid == leftover[first].oid {
		t.Fatalf("%s kept the leftover's oid %d; want it dropped and built again", first, rebuilt.oid)
	}
	requireMeaningIndexesReady(t, store, true, "after the leftover was dropped and built again")
}

// InTransaction is each binary graph's statement with neither CONCURRENTLY nor IF NOT EXISTS, the
// form dispatch-seed builds them in inside its transaction, and a transaction runs it: the graph
// it builds there is the one BuildSearchIndexes builds, by pg_get_indexdef.
func TestABinaryGraphBuiltInATransactionIsTheOneTheBuildBuilds(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	built := meaningIndexesOnTable(t, store)
	if len(built) != len(meaningIndexes) {
		t.Fatalf("the head template holds %v; want both binary graphs", built)
	}
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, index := range meaningIndexes {
		if strings.Contains(index.InTransaction(), "concurrently") || strings.Contains(index.InTransaction(), "if not exists") {
			t.Fatalf("%s's statement in a transaction is %q; want neither CONCURRENTLY nor IF NOT EXISTS", index.Name, index.InTransaction())
		}
		if _, err := tx.Exec(ctx, "drop index "+index.Name); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, index.InTransaction()); err != nil {
			t.Fatalf("build %s in a transaction: %v", index.Name, err)
		}
		var definition string
		if err := tx.QueryRow(ctx, `select pg_get_indexdef(to_regclass($1))`, index.Name).Scan(&definition); err != nil {
			t.Fatal(err)
		}
		if definition != built[index.Name].definition {
			t.Errorf("%s built in a transaction is %s; want the build's %s", index.Name, definition, built[index.Name].definition)
		}
	}
}
