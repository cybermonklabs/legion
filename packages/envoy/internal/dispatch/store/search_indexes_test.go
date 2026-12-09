package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// withoutSearchIndexes is a store at the head whose search indexes are dropped, as a database
// that ran every migration and no boot's build holds it.
func withoutSearchIndexes(t *testing.T) *Store {
	t.Helper()
	store := openTestStore(t)
	for _, index := range searchIndexes {
		if _, err := store.Pool.Exec(context.Background(), "drop index if exists "+index.Name); err != nil {
			t.Fatalf("drop %s: %v", index.Name, err)
		}
	}
	requireSearchIndexesReady(t, store, false, "with every search index dropped")
	return store
}

// requireSearchIndexesReady holds SearchIndexesReady to want.
func requireSearchIndexesReady(t *testing.T, store *Store, want bool, when string) {
	t.Helper()
	ready, err := store.SearchIndexesReady(context.Background())
	if err != nil {
		t.Fatalf("%s: read whether the search indexes are built: %v", when, err)
	}
	if ready != want {
		t.Fatalf("%s: SearchIndexesReady answered %t, want %t", when, ready, want)
	}
}

// searchIndexNames is the name of each of searchIndexes, in their order.
func searchIndexNames() []string {
	names := make([]string, len(searchIndexes))
	for i, index := range searchIndexes {
		names[i] = index.Name
	}
	return names
}

// searchIndexesOnTable is the oid of each of searchIndexes that the catalog holds on
// search_items, valid or not, by its name.
func searchIndexesOnTable(t *testing.T, store *Store) map[string]uint32 {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), `select c.relname, c.oid
		from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = 'search_items'::regclass and c.relname = any($1::text[])`, searchIndexNames())
	if err != nil {
		t.Fatalf("read the search indexes on search_items: %v", err)
	}
	found := map[string]uint32{}
	for rows.Next() {
		var name string
		var oid uint32
		if err := rows.Scan(&name, &oid); err != nil {
			t.Fatal(err)
		}
		found[name] = oid
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return found
}

// On a database that ran every migration and holds none of the search indexes, BuildSearchIndexes
// builds all ten, in searchIndexes' order, and SearchIndexesReady then answers true; a second call
// builds none, since each is valid. The head template of this package's tests holds them already
// (migratedTemplates' atHead), so the test drops them first, and SearchIndexesReady answers false
// between: a control that the read can say no.
func TestBuildSearchIndexesBuildsEachMissingIndexOnceAndThenNone(t *testing.T) {
	t.Parallel()
	store := withoutSearchIndexes(t)
	ctx := context.Background()
	built, err := store.BuildSearchIndexes(ctx)
	if err != nil {
		t.Fatalf("the first build: %v", err)
	}
	if want := searchIndexNames(); !slices.Equal(built, want) {
		t.Fatalf("the first build built %q; want every search index, in order: %q", built, want)
	}
	requireSearchIndexesReady(t, store, true, "after the first build")
	again, err := store.BuildSearchIndexes(ctx)
	if err != nil {
		t.Fatalf("the second build: %v", err)
	}
	if len(again) != 0 {
		t.Fatalf("the second build built %q; want none, since every search index is valid", again)
	}
	requireSearchIndexesReady(t, store, true, "after the second build")
}

// A build cut short leaves an INVALID index of its name, which IF NOT EXISTS alone would skip over
// for good. The test makes one in a way any login may: a transaction of its own holds ROW
// EXCLUSIVE on search_items, as a writer's does, and the store's concurrent builds wait under a
// lock_timeout of 200 ms (locking.IndexBuildTimeout), so the first build, search_items_bm25_issue,
// commits its catalog row, then gives up waiting for that writer and leaves the index INVALID.
// Once the writer is gone, the next BuildSearchIndexes drops that leftover and builds it again
// with every other index: the index is then valid, under an oid other than the leftover's, and
// SearchIndexesReady answers true.
func TestBuildSearchIndexesDropsAnInvalidLeftoverAndBuildsItAgain(t *testing.T) {
	t.Parallel()
	store := withoutSearchIndexes(t)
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
	if _, err := holding.Exec(ctx, "lock table search_items in row exclusive mode"); err != nil {
		t.Fatalf("hold ROW EXCLUSIVE on search_items: %v", err)
	}
	store.locking.IndexBuildTimeout = 200 * time.Millisecond
	built, err := store.BuildSearchIndexes(ctx)
	var timedOut *pgmigrate.LockTimeoutError
	if !errors.As(err, &timedOut) || len(built) != 0 {
		t.Fatalf("the build while a writer holds search_items answered %q, %v; want no index built and a lock timeout", built, err)
	}
	leftover := searchIndexesOnTable(t, store)
	first := searchIndexes[0].Name
	oid, found := leftover[first]
	if len(leftover) != 1 || !found {
		t.Fatalf("the build cut short left %v on search_items; want %s alone", leftover, first)
	}
	state, err := withConn(t, store, func(conn *pgx.Conn) (searchIndexCondition, error) { return searchIndexState(ctx, conn, first) })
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
	if want := searchIndexNames(); !slices.Equal(built, want) {
		t.Fatalf("the build once the writer is gone built %q; want every search index, the leftover among them: %q", built, want)
	}
	if rebuilt := searchIndexesOnTable(t, store)[first]; rebuilt == oid {
		t.Fatalf("%s kept the leftover's oid %d; want it dropped and built again", first, oid)
	}
	requireSearchIndexesReady(t, store, true, "after the leftover was dropped and built again")
}

// withConn runs read on one connection of store's pool.
func withConn[T any](t *testing.T, store *Store, read func(conn *pgx.Conn) (T, error)) (T, error) {
	t.Helper()
	conn, err := store.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	return read(conn.Conn())
}

// While another session holds SearchIndexLockKey, BuildSearchIndexes answers
// ErrSearchIndexBuildHeld and builds nothing: no index is on search_items after it, and
// SearchIndexesReady still answers false. Once that session lets the key go, the same call builds
// every index: the refusal was the key's, not the database's.
func TestBuildSearchIndexesBuildsNothingWhileAnotherSessionHoldsItsKey(t *testing.T) {
	t.Parallel()
	store := withoutSearchIndexes(t)
	ctx := context.Background()
	holder, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { holder.Close(context.Background()) })
	if _, err := holder.Exec(ctx, "select pg_advisory_lock($1)", SearchIndexLockKey); err != nil {
		t.Fatalf("hold the search index build's key: %v", err)
	}
	built, err := store.BuildSearchIndexes(ctx)
	if !errors.Is(err, ErrSearchIndexBuildHeld) || len(built) != 0 {
		t.Fatalf("the build while another session holds the key answered %q, %v; want nothing built and ErrSearchIndexBuildHeld", built, err)
	}
	if on := searchIndexesOnTable(t, store); len(on) != 0 {
		t.Fatalf("the build held off by the key left %v on search_items; want no search index", on)
	}
	requireSearchIndexesReady(t, store, false, "after the build the key held off")
	var freed bool
	if err := holder.QueryRow(ctx, "select pg_advisory_unlock($1)", SearchIndexLockKey).Scan(&freed); err != nil || !freed {
		t.Fatalf("let the key go: %t, %v", freed, err)
	}
	built, err = store.BuildSearchIndexes(ctx)
	if err != nil || len(built) != len(searchIndexes) {
		t.Fatalf("the build once the key is free built %q, %v; want every search index", built, err)
	}
	requireSearchIndexesReady(t, store, true, "after the build once the key was free")
}
