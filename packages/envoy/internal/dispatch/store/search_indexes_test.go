package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// withoutSearchIndexes is a store at the head whose search indexes are dropped, as a database
// that ran every migration and no boot's build holds it.
func withoutSearchIndexes(t *testing.T) *Store {
	t.Helper()
	return dropIndexes(t, openTestStore(t), keywordIndexGroup)
}

// dropIndexes drops every index of group from store's database, holds the catalog to none of them
// on the group's table (indexesOnTable), and returns store.
func dropIndexes(t *testing.T, store *Store, group searchIndexGroup) *Store {
	t.Helper()
	for _, index := range group.indexes {
		if _, err := store.Pool.Exec(context.Background(), "drop index if exists "+index.Name); err != nil {
			t.Fatalf("drop %s: %v", index.Name, err)
		}
	}
	if on := indexesOnTable(t, store, group); len(on) != 0 {
		t.Fatalf("after the drop the catalog holds %d indexes of %s: %v", len(on), group.table, on)
	}
	return store
}

// requireIndexesReady holds ready, the store's read of whether every index of one group is built
// (Store.SearchIndexesReady, Store.MeaningIndexesReady), to want; what names the indexes it reads.
func requireIndexesReady(t *testing.T, ready func(context.Context) (bool, error), what string, want bool, when string) {
	t.Helper()
	built, err := ready(context.Background())
	if err != nil {
		t.Fatalf("%s: read whether %s are built: %v", when, what, err)
	}
	if built != want {
		t.Fatalf("%s: the read of whether %s are built answered %t, want %t", when, what, built, want)
	}
}

// indexNames is the name of each index of group, in its order.
func indexNames(group searchIndexGroup) []string {
	names := make([]string, len(group.indexes))
	for i, index := range group.indexes {
		names[i] = index.Name
	}
	return names
}

// indexOnTable is what the catalog holds of one index of a group on its table.
type indexOnTable struct {
	oid        uint32
	definition string
}

// indexesOnTable is each index of group that the catalog holds on the group's table, valid or
// not, by its name.
func indexesOnTable(t *testing.T, store *Store, group searchIndexGroup) map[string]indexOnTable {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), `select c.relname, c.oid, pg_get_indexdef(c.oid)
		from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = to_regclass($1) and c.relname = any($2::text[])`, group.table, indexNames(group))
	if err != nil {
		t.Fatalf("read the indexes on %s: %v", group.table, err)
	}
	found := map[string]indexOnTable{}
	for rows.Next() {
		var name string
		var index indexOnTable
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

// On a database that ran every migration and holds none of the search indexes, BuildSearchIndexes
// builds every one of them, in searchIndexes' order, and SearchIndexesReady then answers true; a
// second call builds none, since each is valid. The head template of this package's tests holds
// them already (migratedTemplates' atHead), so the test drops them first, and SearchIndexesReady
// answers false between: a control that the read can say no.
func TestBuildSearchIndexesBuildsEachMissingIndexOnceAndThenNone(t *testing.T) {
	t.Parallel()
	store := withoutSearchIndexes(t)
	ctx := context.Background()
	built, err := store.BuildSearchIndexes(ctx)
	if err != nil {
		t.Fatalf("the first build: %v", err)
	}
	if want := indexNames(keywordIndexGroup); !slices.Equal(built, want) {
		t.Fatalf("the first build built %q; want every search index, in order: %q", built, want)
	}
	requireIndexesReady(t, store.SearchIndexesReady, "the search indexes", true, "after the first build")
	again, err := store.BuildSearchIndexes(ctx)
	if err != nil {
		t.Fatalf("the second build: %v", err)
	}
	if len(again) != 0 {
		t.Fatalf("the second build built %q; want none, since every search index is valid", again)
	}
	requireIndexesReady(t, store.SearchIndexesReady, "the search indexes", true, "after the second build")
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
	leftover := indexesOnTable(t, store, keywordIndexGroup)
	first := searchIndexes[0].Name
	index, found := leftover[first]
	if len(leftover) != 1 || !found {
		t.Fatalf("the build cut short left %v on search_items; want %s alone", leftover, first)
	}
	state, err := withConn(t, store, func(conn *pgx.Conn) (searchIndexCondition, error) {
		return searchIndexState(ctx, conn, "search_items", first)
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
	if want := indexNames(keywordIndexGroup); !slices.Equal(built, want) {
		t.Fatalf("the build once the writer is gone built %q; want every search index, the leftover among them: %q", built, want)
	}
	if rebuilt := indexesOnTable(t, store, keywordIndexGroup)[first]; rebuilt.oid == index.oid {
		t.Fatalf("%s kept the leftover's oid %d; want it dropped and built again", first, index.oid)
	}
	requireIndexesReady(t, store.SearchIndexesReady, "the search indexes", true, "after the leftover was dropped and built again")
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
	if on := indexesOnTable(t, store, keywordIndexGroup); len(on) != 0 {
		t.Fatalf("the build held off by the key left %v on search_items; want no search index", on)
	}
	requireIndexesReady(t, store.SearchIndexesReady, "the search indexes", false, "after the build the key held off")
	var freed bool
	if err := holder.QueryRow(ctx, "select pg_advisory_unlock($1)", SearchIndexLockKey).Scan(&freed); err != nil || !freed {
		t.Fatalf("let the key go: %t, %v", freed, err)
	}
	built, err = store.BuildSearchIndexes(ctx)
	if err != nil || len(built) != len(searchIndexes) {
		t.Fatalf("the build once the key is free built %q, %v; want every search index", built, err)
	}
	requireIndexesReady(t, store.SearchIndexesReady, "the search indexes", true, "after the build once the key was free")
}

// testOwnConnections is the application_name of the connections
// TestALongSearchIndexBuildHoldsNoConnectionOutsideItsPool opens of its own, so its count of the
// store's connections leaves them out.
const testOwnConnections = "search-index-budget-test"

// A search index build that waits past its lock watch's first reading, beside a shared pool every
// other connection of which is held, holds no connection to Postgres outside that pool: the watch
// waits for a connection of the pool (searchIndexWatchConn) rather than dial one of its own, so a
// build adds none to ConnectionsPerProcess. The store's pool has three connections and is the one
// pool the store opens, so three is its budget. The test holds two of them, and a writer's
// transaction of the test's own holds ROW EXCLUSIVE on search_items, so the first build takes the
// third and waits for that writer for as long as it lives, as a concurrent build waits for every
// older writer of its table. The store's clock is a fake, so the watch reads only when the test
// moves it, and pg_stat_activity, read on a connection of the test's own, lists every backend of
// the test's database but the test's own:
//   - at the watch's first reading, 12 s into the wait at pgmigrate.IndexBuildLockTimeout, the
//     watch waits for a connection of the pool, its wait bounded at pgmigrate.LockTimeout on the
//     fake, and three backends are listed, not four;
//   - past that bound the reading has failed and the next one is armed, and three are listed;
//   - once the test gives one of its two back, the next reading takes it: the pool lends all three
//     and three are listed.
//
// Once the writer ends, the build builds every index and answers no error: the reading the pool
// kept waiting failed no build. The control is the watch's own connection (the build's Locking
// with no WatchConn), which the watch dials at its first reading outside the pool and holds: four
// backends are listed, and the pool lends two at the last reading.
func TestALongSearchIndexBuildHoldsNoConnectionOutsideItsPool(t *testing.T) {
	t.Parallel()
	const budget = 3
	store := dropIndexes(t, openTestStoreWithPool(t, poolOf(budget)), keywordIndexGroup)
	start := time.Unix(0, 0).UTC()
	fake := clocktest.New(start)
	store.locking.Clock = fake
	ctx := context.Background()
	own := store.Pool.Config().ConnConfig
	own.RuntimeParams["application_name"] = testOwnConnections
	connectOwn := func() *pgx.Conn {
		t.Helper()
		conn, err := pgx.ConnectConfig(ctx, own)
		if err != nil {
			t.Fatalf("connect a connection of the test's own: %v", err)
		}
		t.Cleanup(func() { conn.Close(context.Background()) })
		return conn
	}
	reader := connectOwn()
	requireWithinBudget := func(when string) {
		t.Helper()
		var listed int
		if err := reader.QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname = current_database() and backend_type = 'client backend' and application_name <> $1`,
			testOwnConnections).Scan(&listed); err != nil {
			t.Fatalf("count the store's connections %s: %v", when, err)
		}
		t.Logf("%s, pg_stat_activity lists %d connections of the store", when, listed)
		if listed > budget {
			t.Errorf("%s, pg_stat_activity lists %d connections of the store, past its pool's %d: the build holds one outside the pool", when, listed, budget)
		}
	}
	writer := connectOwn()
	writing, err := writer.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writing.Exec(ctx, "lock table search_items in row exclusive mode"); err != nil {
		t.Fatalf("hold ROW EXCLUSIVE on search_items: %v", err)
	}
	held := make([]*pgxpool.Conn, budget-1)
	for i := range held {
		if held[i], err = store.Pool.Acquire(ctx); err != nil {
			t.Fatalf("hold connection %d of the pool: %v", i+1, err)
		}
	}
	// A connection's Release does nothing the second time, so this gives back whichever the test
	// still holds.
	t.Cleanup(func() {
		for _, conn := range held {
			conn.Release()
		}
	})
	type answer struct {
		built []string
		err   error
	}
	done := make(chan answer, 1)
	go func() {
		built, err := store.BuildSearchIndexes(ctx)
		done <- answer{built, err}
	}()
	testwait.Until(t, "the first build to wait for the writer", func() (bool, bool) {
		select {
		case got := <-done:
			t.Fatalf("the build answered %q, %v before it waited for the writer", got.built, got.err)
		default:
		}
		var waiting bool
		if err := reader.QueryRow(ctx, `select exists(select 1 from pg_stat_activity
			where datname = current_database() and `+lockwaittest.Waiting+` and query ilike 'create index concurrently%')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	// The watch's ticker is the one timer armed on the fake, and the ticker's grid starts at the
	// fake's start, so its interval is how far in its first reading is.
	first := fake.AwaitArmed(t, "the build's lock watch to arm its first reading", 1)[0]
	interval := first.Sub(start)
	t.Logf("the watch first reads %v into the wait", interval)
	fake.Set(first)
	armed := fake.AwaitArmed(t, "the watch's first reading to wait for a connection of the pool, or to return", 1)
	requireWithinBudget("at the watch's first reading")
	if bound := first.Add(pgmigrate.LockTimeout); !slices.ContainsFunc(armed, bound.Equal) {
		t.Errorf("at the watch's first reading the fake holds %v, want the watch's wait for a connection of the pool, due %v", armed, bound)
	}
	fake.Set(first.Add(pgmigrate.LockTimeout))
	second := first.Add(interval)
	fake.AwaitArmedAt(t, "the watch's next reading, once the reading the pool kept waiting has failed", second)
	requireWithinBudget("once the watch's first reading has failed")
	held[0].Release()
	fake.Set(second)
	fake.AwaitArmedAt(t, "the watch's reading after the test gave a connection back to return", second.Add(interval))
	requireWithinBudget("at the watch's reading after the test gave a connection back")
	if lent := store.Pool.Stat().AcquiredConns(); lent != budget {
		t.Errorf("at the watch's reading after the test gave a connection back, the pool lends %d; want all %d, the watch's among them", lent, budget)
	}
	if err := writing.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "the build to answer once the writer has ended", done)
	if want := indexNames(keywordIndexGroup); got.err != nil || !slices.Equal(got.built, want) {
		t.Fatalf("the build answered %q, %v; want every search index built: %q", got.built, got.err, want)
	}
	requireIndexesReady(t, store.SearchIndexesReady, "the search indexes", true, "after the build that outwaited its watch's readings")
}

// slowSearchIndexName is the name of slowSearchIndex's index.
const slowSearchIndexName = "search_index_test_slow"

// slowSearchIndex makes an index on search_items whose concurrent build takes seconds, for a test
// that ends a build in mid-way: 150 rows of search_items, and an expression index over an immutable
// SQL function that sleeps 20 ms a row, so its build sleeps about 3 s. A login that owns the
// database, as the stock test role does, may make both.
func slowSearchIndex(t *testing.T, store *Store) SearchIndex {
	t.Helper()
	ctx := context.Background()
	if _, err := store.Pool.Exec(ctx, `create function search_index_test_slow(n int) returns int
		language sql immutable as $$ select n from pg_sleep(0.02) $$`); err != nil {
		t.Fatalf("make the slow index's function: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
		select 'comment', 'slow-' || i, now(), 'comment', 'slow-' || i, 'a slow build', to_tsvector('english', 'a slow build')
		from generate_series(1, 150) i`); err != nil {
		t.Fatalf("write the slow index's rows of search_items: %v", err)
	}
	return SearchIndex{slowSearchIndexName, `on search_items ((search_index_test_slow(length(id))))`, ``}
}

// buildSlowIndex is buildSearchIndexGroups over the slow index alone (slowSearchIndex), on
// search_items under the runner's own memory, as the search indexes are built.
func buildSlowIndex(ctx context.Context, store *Store, slow SearchIndex) ([]string, error) {
	return store.buildSearchIndexGroups(ctx, []searchIndexGroup{{"search_items", []SearchIndex{slow}, nil}})
}

// awaitSlowIndexBuilding waits until a backend builds the slow index (slowSearchIndex) in its
// building phase (pg_stat_progress_create_index) and answers that backend's pid.
func awaitSlowIndexBuilding(t *testing.T, store *Store) int {
	t.Helper()
	return testwait.Until(t, "a backend building "+slowSearchIndexName, func() (int, bool) {
		var pid int
		err := store.Pool.QueryRow(context.Background(), `select p.pid
			from pg_stat_progress_create_index p join pg_class c on c.oid = p.index_relid
			where c.relname = $1 and p.phase like 'building index%'`, slowSearchIndexName).Scan(&pid)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false
		}
		if err != nil {
			t.Fatalf("read the slow index's build: %v", err)
		}
		return pid, true
	})
}

// backendState is pg_stat_activity's state of the backend pid, "" where no backend has it.
func backendState(t *testing.T, store *Store, pid int) string {
	t.Helper()
	var state string
	err := store.Pool.QueryRow(context.Background(), `select coalesce(state, '') from pg_stat_activity where pid = $1`, pid).Scan(&state)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read backend %d: %v", pid, err)
	}
	return state
}

// awaitBackendGone waits until no backend has the pid.
func awaitBackendGone(t *testing.T, store *Store, pid int) {
	t.Helper()
	testwait.Until(t, "backend "+strconv.Itoa(pid)+" to end", func() (string, bool) {
		state := backendState(t, store, pid)
		return state, state == ""
	})
}

// slowIndexOnTable answers the slow index's oid on search_items, whether pg_index reads it valid,
// and whether there is one.
func slowIndexOnTable(t *testing.T, store *Store) (oid uint32, valid, found bool) {
	t.Helper()
	err := store.Pool.QueryRow(context.Background(), `select i.indexrelid, i.indisvalid
		from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = 'search_items'::regclass and c.relname = $1`, slowSearchIndexName).Scan(&oid, &valid)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, false
	}
	if err != nil {
		t.Fatalf("read the slow index: %v", err)
	}
	return oid, valid, true
}

// endSlowBuildInMidway runs the build over the slow index alone (buildSlowIndex), ends
// its context once a backend builds the index, as a shutdown ends the process's, and requires the
// call to answer the context's end with nothing built while that backend is still building, the
// index still not valid. It answers the backend's pid and the index's oid.
func endSlowBuildInMidway(t *testing.T, store *Store, slow SearchIndex) (pid int, oid uint32) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type answer struct {
		built []string
		err   error
	}
	answered := make(chan answer, 1)
	go func() {
		built, err := buildSlowIndex(ctx, store, slow)
		answered <- answer{built, err}
	}()
	pid = awaitSlowIndexBuilding(t, store)
	cancel()
	got := testwait.Receive(t, "the build to answer once its context ended", answered)
	if !errors.Is(got.err, context.Canceled) || len(got.built) != 0 {
		t.Fatalf("the build whose context ended answered %q, %v; want nothing built and the context's end", got.built, got.err)
	}
	if state := backendState(t, store, pid); state != "active" {
		t.Fatalf("once the build answered, the build's backend %d is %q; want it active, building on", pid, state)
	}
	oid, valid, found := slowIndexOnTable(t, store)
	if !found || valid {
		t.Fatalf("once the build answered, the slow index is there: %t, valid: %t; want it there and not yet valid", found, valid)
	}
	return pid, oid
}

// awaitSlowIndexValid waits until the slow index is valid and requires it to be the index of oid,
// the one the ended build was building: no drop and no other build made it.
func awaitSlowIndexValid(t *testing.T, store *Store, oid uint32, pid int) {
	t.Helper()
	now := testwait.Until(t, "the slow index to be valid", func() (uint32, bool) {
		// The backend's state is read before the index's, so an index read not valid after the
		// backend has ended is one that backend left so.
		ended := backendState(t, store, pid) == ""
		oid, valid, found := slowIndexOnTable(t, store)
		switch {
		case !found:
			t.Fatalf("the slow index is gone from search_items while its build ran on")
		case !valid && ended:
			t.Fatalf("the build's backend %d ended and left the slow index INVALID; want it to finish the index", pid)
		}
		return oid, valid
	})
	if now != oid {
		t.Fatalf("the slow index turned valid under oid %d; want %d, the index the ended build was building", now, oid)
	}
}

// A search index build whose context ends in mid-build, as the process's shutdown ends it, runs
// on (buildOutlivingContext): buildSearchIndexGroups answers the context's end at once, the build's
// backend is still building after it, and the index then turns valid under the oid it was being
// built as, with no other call building it, before that backend ends and the key is free. The
// control, TestASearchIndexBuildCancelledOnPgxsOwnPathIsLeftInvalid, ends the same build on pgx's
// own cancel path and finds the index INVALID.
func TestASearchIndexBuildWhoseContextEndsRunsOnToAValidIndex(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	slow := slowSearchIndex(t, store)
	pid, oid := endSlowBuildInMidway(t, store, slow)
	awaitSlowIndexValid(t, store, oid, pid)
	awaitBackendGone(t, store, pid)
	var granted bool
	if err := store.Pool.QueryRow(context.Background(), "select pg_try_advisory_lock($1) and pg_advisory_unlock($1)", SearchIndexLockKey).Scan(&granted); err != nil || !granted {
		t.Fatalf("once the build's backend %d ended, the search index build's key is free: %t, %v; want free", pid, granted, err)
	}
}

// While a build whose context ended runs on in its backend, a second build finds the key held:
// it answers ErrSearchIndexBuildHeld, builds nothing, and drops nothing, so one backend alone
// builds the index, and the index then turns valid under the oid the first build was building.
func TestASecondSearchIndexBuildFindsTheKeyHeldWhileAnEndedBuildRunsOn(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	slow := slowSearchIndex(t, store)
	pid, oid := endSlowBuildInMidway(t, store, slow)
	built, err := buildSlowIndex(context.Background(), store, slow)
	if !errors.Is(err, ErrSearchIndexBuildHeld) || len(built) != 0 {
		t.Fatalf("the second build while the first build's backend runs on answered %q, %v; want nothing built and ErrSearchIndexBuildHeld", built, err)
	}
	var builders []int
	rows, err := store.Pool.Query(context.Background(), `select p.pid from pg_stat_progress_create_index p
		join pg_class c on c.oid = p.index_relid where c.relname = $1`, slowSearchIndexName)
	if err != nil {
		t.Fatal(err)
	}
	if builders, err = pgx.CollectRows(rows, pgx.RowTo[int]); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(builders, []int{pid}) {
		t.Fatalf("after the second build, the backends building the slow index are %v; want the first build's alone, %d", builders, pid)
	}
	awaitSlowIndexValid(t, store, oid, pid)
	awaitBackendGone(t, store, pid)
}

// The control of the two tests above: the same slow build, run as the store ran a build
// before BuildOutlivesCancel (pgmigrate.Locking.ExecNonTransactional on a connection of the pool,
// with the caller's context), ended by that context in mid-build. pgx breaks the statement's read
// and sends a CancelRequest, the backend stops the build, and the index is left INVALID for the
// next build to drop and build from the start.
func TestASearchIndexBuildCancelledOnPgxsOwnPathIsLeftInvalid(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	slow := slowSearchIndex(t, store)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pooled, err := store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	conn := pooled.Conn()
	done := make(chan error, 1)
	go func() {
		done <- pgmigrate.Locking{}.ExecNonTransactional(ctx, conn, pgmigrate.Migration{Name: "search index " + slow.Name, SQL: slow.Statement(), NonTransactional: true}, nil)
	}()
	pid := awaitSlowIndexBuilding(t, store)
	cancel()
	if err := testwait.Receive(t, "the build on pgx's own cancel path to answer", done); err == nil {
		t.Fatalf("the build whose context ended on pgx's own cancel path answered no error; want the cancellation")
	}
	pooled.Release()
	awaitBackendGone(t, store, pid)
	if _, valid, found := slowIndexOnTable(t, store); !found || valid {
		t.Fatalf("after the build cancelled on pgx's own path, the slow index is there: %t, valid: %t; want it there and INVALID", found, valid)
	}
}
