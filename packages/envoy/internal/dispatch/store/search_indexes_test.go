package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/longtx"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// withoutSearchIndexes is a store at the head whose search indexes are dropped, as a database
// that ran every migration and no boot's build holds it.
func withoutSearchIndexes(t *testing.T) *Store {
	t.Helper()
	return dropSearchIndexes(t, openTestStore(t))
}

// dropSearchIndexes drops every search index of store's database and returns store.
func dropSearchIndexes(t *testing.T, store *Store) *Store {
	t.Helper()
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

// MissingSearchIndexes answers which of the searchIndexes on search_items are not valid there,
// which a search of the present reads around: every one on a database whose indexes are dropped,
// none once BuildSearchIndexes has built them, and exactly the two of them the test drops after
// that, each by its own bit, so the set says which indexes are missing and not just that one is.
// No set holds the name of an index that is none of searchIndexes, such as search_items' primary
// key, nor of one of searchIndexes that no search of the present reads around, on another table
// or the small items' partial GIN index: the first reading and the last find such an index missing
// too. search_items_search is missing only while the partial GIN does not serve in its place
// (SearchItemsSmallForm): once the item fill is done and the partial GIN is valid, its drop leaves
// no index missing, and the fill undone leaves it missing again.
func TestMissingSearchIndexesNamesEachIndexThatIsNotBuilt(t *testing.T) {
	t.Parallel()
	store := withoutSearchIndexes(t)
	ctx := context.Background()
	var onSearchItems []string
	for _, index := range searchIndexes {
		if index.Table == "search_items" && index.Name != SearchItemsSmallSearchIndex {
			onSearchItems = append(onSearchItems, index.Name)
		}
	}
	requireMissing := func(want []string, when string) {
		t.Helper()
		missing, err := store.MissingSearchIndexes(ctx)
		if err != nil {
			t.Fatalf("%s: read which search indexes are missing: %v", when, err)
		}
		var named []string
		for _, name := range searchIndexNames() {
			if missing.Has(name) {
				named = append(named, name)
			}
		}
		if !slices.Equal(named, want) || (missing == 0) != (len(want) == 0) {
			t.Fatalf("%s: MissingSearchIndexes answered %b, naming %q; want %q", when, missing, named, want)
		}
		if missing.Has("search_items_pkey") {
			t.Fatalf("%s: MissingSearchIndexes answered %b, which holds search_items_pkey, no search index", when, missing)
		}
	}
	exec := func(statement string) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	requireMissing(onSearchItems, "with every search index dropped")
	if _, err := store.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("build the search indexes: %v", err)
	}
	requireMissing(nil, "once every search index is built")
	dropped := []string{onSearchItems[1], onSearchItems[len(onSearchItems)-1]}
	unread := []string{SearchDocumentsNewestIndex, SearchItemsSmallSearchIndex}
	for _, name := range append(slices.Clone(dropped), unread...) {
		exec("drop index " + name)
	}
	requireMissing(dropped, "with "+strings.Join(dropped, " and ")+" dropped, and "+strings.Join(unread, ", "))
	if _, err := store.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("build the search indexes again: %v", err)
	}
	exec(`update search_chunk_cutover set filled_at = now() where family = 'item'`)
	exec("drop index " + searchItemsSearchIndex)
	requireMissing(nil, "with the item fill done, the partial GIN built and "+searchItemsSearchIndex+" dropped")
	exec(`update search_chunk_cutover set filled_at = null where family = 'item'`)
	requireMissing([]string{searchItemsSearchIndex}, "with the item fill not done and "+searchItemsSearchIndex+" dropped")
}

// A build cut short leaves an INVALID index of its name, which IF NOT EXISTS alone would skip over
// for good. The test makes one in a way any login may: a transaction of its own holds ROW
// EXCLUSIVE on search_items, as a writer's does, and the store's concurrent builds wait under a
// lock_timeout of 200 ms (locking.IndexBuildTimeout), so the first build, search_items_kind_written_at,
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
	state, err := withConn(t, store, func(conn *pgx.Conn) (searchIndexCondition, error) {
		return searchIndexStateOn(ctx, conn, "search_items", first)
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
	if want := searchIndexNames(); !slices.Equal(built, want) {
		t.Fatalf("the build once the writer is gone built %q; want every search index, the leftover among them: %q", built, want)
	}
	if rebuilt := searchIndexesOnTable(t, store)[first]; rebuilt == oid {
		t.Fatalf("%s kept the leftover's oid %d; want it dropped and built again", first, oid)
	}
	requireSearchIndexesReady(t, store, true, "after the leftover was dropped and built again")
}

// A bm25 index built over a search_items that holds rows can hold the pg_textsearch 1.5.1 defect
// "Multi-term scores leave out a term after a merge when the index was built over HOT-updated
// rows": the build numbers its documents by their HOT chains' roots, out of CTID order, and a later
// segment merge then drops a query term from some rows' scores. So BuildSearchIndexes logs, after
// each bm25 index it builds over rows, one ERROR (searchIndexBM25RepackLine) naming the index, the
// defect and the README section of the repack that rebuilds every index over a rewritten heap; and
// it logs none for an index that is not bm25, nor for any index built over an empty table.
// Control: the same build over the empty table, first, logs no such line.
func TestABM25IndexBuiltOverRowsLogsTheRepackItNeeds(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault) to read the build's lines.
	ctx := context.Background()
	empty := withoutSearchIndexes(t)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	if built, err := empty.BuildSearchIndexes(ctx); err != nil || !slices.Equal(built, searchIndexNames()) {
		t.Fatalf("the build over an empty search_items built %q, %v; want every search index", built, err)
	}
	if lines := loggedLines(records, searchIndexBM25RepackLine); len(lines) != 0 {
		t.Fatalf("the build over an empty search_items logged %d lines reading %q; want none", len(lines), searchIndexBM25RepackLine)
	}

	held := withoutSearchIndexes(t)
	if _, err := held.Pool.Exec(ctx, `insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
		values ('comment', '7d1c1a4e-0000-4000-8000-000000000001', now(), 'comment', '7d1c1a4e-0000-4000-8000-000000000001',
		        'runners queued', to_tsvector('english', 'runners queued'))`); err != nil {
		t.Fatalf("write a row to search_items: %v", err)
	}
	after := &logtest.Recorder{}
	restore := logtest.Swap(t, after)
	defer restore()
	if _, err := held.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("the build over a search_items that holds a row: %v", err)
	}
	// The nine bm25 indexes of searchIndexes, named outright so the expectation is not derived from
	// the test the code under test uses.
	bm25 := []string{"search_items_name_bm25_issue", "search_items_name_bm25_document", "search_items_name_bm25",
		"search_items_bm25_ask", "search_items_bm25_message", "search_items_bm25_issue", "search_items_bm25_comment",
		"search_items_bm25_document", "search_items_bm25"}
	lines := loggedLines(after, searchIndexBM25RepackLine)
	var named []string
	for _, line := range lines {
		if line.Level != slog.LevelError {
			t.Fatalf("the repack line for %s is at %s; want ERROR", loggedAttr(t, line, "index").String(), line.Level)
		}
		if defect := loggedAttr(t, line, "defect").String(); defect != searchBM25HOTRootDefect {
			t.Fatalf("the repack line names the defect %q; want %q", defect, searchBM25HOTRootDefect)
		}
		if procedure := loggedAttr(t, line, "procedure").String(); procedure != searchBM25RepackProcedure {
			t.Fatalf("the repack line names the procedure %q; want %q", procedure, searchBM25RepackProcedure)
		}
		named = append(named, loggedAttr(t, line, "index").String())
	}
	if !slices.Equal(named, bm25) {
		t.Fatalf("the build over a row logged the repack line for %q; want one line for each bm25 index, in build order: %q", named, bm25)
	}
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
	store := dropSearchIndexes(t, openTestStoreWithPool(t, poolOf(budget)))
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
	done := buildInBackground(func() ([]string, error) { return store.BuildSearchIndexes(ctx) })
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
	if want := searchIndexNames(); got.err != nil || !slices.Equal(got.built, want) {
		t.Fatalf("the build answered %q, %v; want every search index built: %q", got.built, got.err, want)
	}
	requireSearchIndexesReady(t, store, true, "after the build that outwaited its watch's readings")
}

// A search index build whose CREATE INDEX CONCURRENTLY stays open past longtx.After writes no line
// of the transaction log for the build's backend, and builds every index valid: a concurrent index
// build is outside the transactions the log covers, and buildOutlivingContext sends it under
// withoutTransactionWatch. The store is a watched copy of the head template (openWatched) whose
// search indexes are dropped. Before the build starts, a REPEATABLE READ transaction on a
// connection of the test's own, outside the store's pools, reads search_items and so holds a
// snapshot, which the first build waits for before it ends (Postgres's WaitForOlderSnapshots, a
// wait on that transaction's virtualxid). The test ends that transaction once the build's statement
// has run 6 s by Postgres's clock; the build then builds every search index, SearchIndexesReady
// answers true, and the store's log holds no line with the build's pid. Control: without
// withoutTransactionWatch on buildOutlivingContext's call, the log holds the build's open line,
// past 5 s, and its end line, each with that pid.
func TestASearchIndexBuildOpenPast5sLogsNoLongTransactionAndEndsValid(t *testing.T) {
	t.Parallel()
	database := latestTemplateCopy(t)
	store, log := openWatched(t, database, false)
	dropSearchIndexes(t, store)
	ctx := context.Background()
	reader, err := pgx.Connect(ctx, database)
	if err != nil {
		t.Fatalf("connect a connection of the test's own: %v", err)
	}
	t.Cleanup(func() { reader.Close(context.Background()) })
	snapshot, err := reader.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = snapshot.Rollback(context.Background()) }()
	var items int
	if err := snapshot.QueryRow(ctx, "select count(*) from search_items").Scan(&items); err != nil {
		t.Fatalf("hold a snapshot that read search_items: %v", err)
	}
	done := buildInBackground(func() ([]string, error) { return store.BuildSearchIndexes(ctx) })
	pid := testwait.Until(t, "the first build to wait for the test's snapshot", func() (int32, bool) {
		select {
		case got := <-done:
			t.Fatalf("the build answered %q, %v before it waited for the test's snapshot", got.built, got.err)
		default:
		}
		var pid int32
		err := store.Pool.QueryRow(ctx, `select pid from pg_stat_activity
			where datname = current_database() and query ilike 'create index concurrently%' and `+lockwaittest.WaitingOn("virtualxid")).Scan(&pid)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false
		}
		if err != nil {
			t.Fatalf("read the build's wait: %v", err)
		}
		return pid, true
	})
	const held = 6 * time.Second
	time.Sleep(held - buildStatementAge(t, store, pid))
	if age := buildStatementAge(t, store, pid); age <= longtx.After {
		t.Fatalf("the build's statement has run %v when the test ends its snapshot; want past %v", age, longtx.After)
	}
	if err := snapshot.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "the build to answer once the test's snapshot has ended", done)
	if want := searchIndexNames(); got.err != nil || !slices.Equal(got.built, want) {
		t.Fatalf("the build answered %q, %v; want every search index built: %q", got.built, got.err, want)
	}
	requireSearchIndexesReady(t, store, true, "after the build that waited past 5 s")
	for _, line := range readLines(t, log.text.String(), time.Time{}, endOfTime) {
		if line.PID == int(pid) {
			t.Errorf("the transaction log holds a line of the build's backend %d: %+v\nthe log:\n%s", pid, line, log.text.String())
		}
	}
}

// buildStatementAge is how long the backend pid's CREATE INDEX CONCURRENTLY has run, by Postgres's
// clock; t fails where pid runs none.
func buildStatementAge(t *testing.T, store *Store, pid int32) time.Duration {
	t.Helper()
	var seconds float64
	if err := store.Pool.QueryRow(context.Background(), `select extract(epoch from clock_timestamp() - query_start)::float8
		from pg_stat_activity where pid = $1 and query ilike 'create index concurrently%'`, pid).Scan(&seconds); err != nil {
		t.Fatalf("read how long backend %d's build has run: %v", pid, err)
	}
	return time.Duration(seconds * float64(time.Second))
}

// slowSearchIndexName is the name of slowSearchIndex's index.
const slowSearchIndexName = "search_index_test_slow"

// slowSearchIndex makes an index on search_items whose concurrent build takes seconds, for a test
// that ends a build in mid-way: 150 rows of search_items, and an expression index over an immutable
// function that sleeps 20 ms a row, so its build sleeps about 3 s. Where failing, the function
// raises at the last of those rows, so the build fails after about 3 s. A login that owns the
// database, as the stock test role does, may make both.
func slowSearchIndex(t *testing.T, store *Store, failing bool) SearchIndex {
	t.Helper()
	ctx := context.Background()
	if _, err := store.Pool.Exec(ctx, `create function search_index_test_slow(id text, fail boolean) returns int
		language plpgsql immutable as $$
		begin
			perform pg_sleep(0.02);
			if fail and id = 'slow-150' then
				raise exception 'search_index_test_slow: the build fails at its last row';
			end if;
			return length(id);
		end $$`); err != nil {
		t.Fatalf("make the slow index's function: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
		select 'comment', 'slow-' || i, now(), 'comment', 'slow-' || i, 'a slow build', to_tsvector('english', 'a slow build')
		from generate_series(1, 150) i`); err != nil {
		t.Fatalf("write the slow index's rows of search_items: %v", err)
	}
	return SearchIndex{slowSearchIndexName, "search_items", fmt.Sprintf(`create index concurrently if not exists search_index_test_slow
    on search_items ((search_index_test_slow(id, %t)));`, failing)}
}

// indexBuilds reads pg_stat_progress_create_index for the builds of the index of the given name:
// each building backend's pid, and its phase.
func indexBuilds(t *testing.T, store *Store, name string) map[int32]string {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), `select p.pid, p.phase
		from pg_stat_progress_create_index p join pg_class c on c.oid = p.index_relid where c.relname = $1`, name)
	if err != nil {
		t.Fatalf("read the builds of %s: %v", name, err)
	}
	builds := map[int32]string{}
	var pid int32
	var phase string
	if _, err := pgx.ForEachRow(rows, []any{&pid, &phase}, func() error {
		builds[pid] = phase
		return nil
	}); err != nil {
		t.Fatalf("read the builds of %s: %v", name, err)
	}
	return builds
}

// awaitIndexBuildPhase waits until a backend builds the index of the given name in a phase that
// begins with phase (indexBuilds), and answers that backend's pid.
func awaitIndexBuildPhase(t *testing.T, store *Store, name, phase string) int32 {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("a backend building %s in the phase %q", name, phase), func() (int32, bool) {
		for pid, now := range indexBuilds(t, store, name) {
			if strings.HasPrefix(now, phase) {
				return pid, true
			}
		}
		return 0, false
	})
}

// backendState is pg_stat_activity's state of the backend pid, "" where no backend has it.
func backendState(t *testing.T, store *Store, pid int32) string {
	t.Helper()
	var state string
	err := store.Pool.QueryRow(context.Background(), `select coalesce(state, '') from pg_stat_activity where pid = $1`, pid).Scan(&state)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read backend %d: %v", pid, err)
	}
	return state
}

// requireSearchIndexKeyFree fails t unless another session takes SearchIndexLockKey at once.
func requireSearchIndexKeyFree(t *testing.T, store *Store, when string) {
	t.Helper()
	var granted bool
	if err := store.Pool.QueryRow(context.Background(), "select pg_try_advisory_lock($1) and pg_advisory_unlock($1)", SearchIndexLockKey).Scan(&granted); err != nil || !granted {
		t.Fatalf("%s, the search index build's key is free: %t, %v; want free", when, granted, err)
	}
}

// stopBuild runs buildSearchIndexes over index alone, ends its context once reached answers the
// pid of the backend it waited for, as a shutdown ends the process's, and answers that pid and
// what the call answered.
func stopBuild(t *testing.T, store *Store, index SearchIndex, reached func() int32) (pid int32, built []string, err error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	answered := buildInBackground(func() ([]string, error) { return store.buildSearchIndexes(ctx, []SearchIndex{index}) })
	pid = reached()
	cancel()
	got := testwait.Receive(t, "buildSearchIndexes to answer once its context ended", answered)
	return pid, got.built, got.err
}

// searchIndexBuildAnswer is what a search index build answered: the names it built and its error.
type searchIndexBuildAnswer struct {
	built []string
	err   error
}

// buildInBackground runs build on a goroutine of its own and answers the channel its answer comes
// on.
func buildInBackground(build func() ([]string, error)) <-chan searchIndexBuildAnswer {
	done := make(chan searchIndexBuildAnswer, 1)
	go func() {
		built, err := build()
		done <- searchIndexBuildAnswer{built, err}
	}()
	return done
}

// endSlowBuildInMidway runs buildSearchIndexes over index alone (slowSearchIndex), ends its
// context once a backend builds the index (stopBuild), and requires the call to answer the
// context's end with nothing built while that backend is still building, the index still not
// valid. It answers the backend's pid and the index's oid.
func endSlowBuildInMidway(t *testing.T, store *Store, index SearchIndex) (pid int32, oid uint32) {
	t.Helper()
	pid, built, err := stopBuild(t, store, index, func() int32 { return awaitIndexBuildPhase(t, store, index.Name, "building index") })
	if !errors.Is(err, context.Canceled) || len(built) != 0 {
		t.Fatalf("the build whose context ended answered %q, %v; want nothing built and the context's end", built, err)
	}
	if state := backendState(t, store, pid); state != "active" {
		t.Fatalf("once buildSearchIndexes answered, the build's backend %d is %q; want it active, building on", pid, state)
	}
	oid, valid, found := indexValidity(t, store, index.Name)
	if !found || valid {
		t.Fatalf("once buildSearchIndexes answered, %s is there: %t, valid: %t; want it there and not yet valid", index.Name, found, valid)
	}
	return pid, oid
}

// awaitIndexValid waits until the index of the given name is valid and requires it to be the index
// of oid, the one the build of backend pid was building: no drop and no other build made it.
func awaitIndexValid(t *testing.T, store *Store, name string, oid uint32, pid int32) {
	t.Helper()
	now := testwait.Until(t, name+" to be valid", func() (uint32, bool) {
		// The backend's state is read before the index's, so an index read not valid after the
		// backend has ended is one that backend left so.
		ended := backendState(t, store, pid) == ""
		oid, valid, found := indexValidity(t, store, name)
		switch {
		case !found:
			t.Fatalf("%s is gone while its build ran on", name)
		case !valid && ended:
			t.Fatalf("the build's backend %d ended and left %s INVALID; want it to finish the index", pid, name)
		}
		return oid, valid
	})
	if now != oid {
		t.Fatalf("%s turned valid under oid %d; want %d, the index the build was building", name, now, oid)
	}
}

// A search index build whose context ends in mid-build, as the process's shutdown ends it, runs
// on (buildOutlivingContext): buildSearchIndexes answers the context's end at once, the build's
// backend is still building after it, and the index then turns valid under the oid it was being
// built as, with no other call building it, before that backend ends and the key is free. The
// control, TestExecNonTransactionalUnderTheCallersContextLeavesABuildItEndsInvalid, ends the same
// build under ExecNonTransactional and finds the index INVALID.
func TestASearchIndexBuildWhoseContextEndsRunsOnToAValidIndex(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	slow := slowSearchIndex(t, store, false)
	pid, oid := endSlowBuildInMidway(t, store, slow)
	awaitIndexValid(t, store, slow.Name, oid, pid)
	waitForGoneBackend(t, store, pid, "the build's backend runs on past the build")
	requireSearchIndexKeyFree(t, store, fmt.Sprintf("once the build's backend %d ended", pid))
}

// While a build whose context ended runs on in its backend, a second build finds the key held:
// it answers ErrSearchIndexBuildHeld, builds nothing, and drops nothing, so one backend alone
// builds the index, and the index then turns valid under the oid the first build was building.
func TestASecondSearchIndexBuildFindsTheKeyHeldWhileAnEndedBuildRunsOn(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	slow := slowSearchIndex(t, store, false)
	pid, oid := endSlowBuildInMidway(t, store, slow)
	built, err := store.buildSearchIndexes(context.Background(), []SearchIndex{slow})
	if !errors.Is(err, ErrSearchIndexBuildHeld) || len(built) != 0 {
		t.Fatalf("the second build while the first build's backend runs on answered %q, %v; want nothing built and ErrSearchIndexBuildHeld", built, err)
	}
	if builders := slices.Collect(maps.Keys(indexBuilds(t, store, slow.Name))); !slices.Equal(builders, []int32{pid}) {
		t.Fatalf("after the second build, the backends building the slow index are %v; want the first build's alone, %d", builders, pid)
	}
	awaitIndexValid(t, store, slow.Name, oid, pid)
	waitForGoneBackend(t, store, pid, "the build's backend runs on past the build")
}

// A stop that comes before a build's CREATE INDEX CONCURRENTLY is sent leaves nothing running:
// the build waits in the drop of its INVALID leftover, which a reader of search_items holds up,
// when its context ends. pgx cancels the drop and closes the connection, as it closes one whose
// context ended inside a statement, and buildSearchIndexes answers the context's end with nothing
// built, logs no searchIndexBuildOutlivedLine, and ends the connection itself (freeKeyThenClose,
// whose error says the closed connection kept the key) rather than hijack it; the key is free once
// the backend has ended, the leftover stands, INVALID, and no build of the index ever started.
// Control: a buildOutlivingContext that hijacks the connection at any end of ctx, without waiting
// for the statement to be sent, logs that line here for a build that never began, and answers the
// context's end alone.
func TestASearchIndexBuildStoppedBeforeItsStatementIsSentLeavesNothingRunning(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault) to read that the build logs no searchIndexBuildOutlivedLine.
	ctx := context.Background()
	store := openTestStore(t)
	slow := slowSearchIndex(t, store, false)
	// A build of the index's name that fails at its first row leaves the INVALID leftover.
	if _, err := store.Pool.Exec(ctx, "create index concurrently search_index_test_slow on search_items ((length(id) / 0))"); err == nil {
		t.Fatal("the build meant to fail at its first row built the index")
	}
	leftover := waitForInvalidIndex(t, store, slow.Name)
	reading, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reading.Rollback(context.Background()) }()
	if _, err := reading.Exec(ctx, "select count(*) from search_items"); err != nil {
		t.Fatalf("read search_items in the transaction that holds the leftover's drop up: %v", err)
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	pid, built, err := stopBuild(t, store, slow, func() int32 {
		return testwait.Until(t, "the build's drop of its leftover to wait for the reader", func() (int32, bool) {
			var pid int32
			err := store.Pool.QueryRow(ctx, `select pid from pg_stat_activity
				where query like 'drop index concurrently%search_index_test_slow%' and `+lockwaittest.Waiting).Scan(&pid)
			if errors.Is(err, pgx.ErrNoRows) {
				return 0, false
			}
			if err != nil {
				t.Fatalf("read the build's drop: %v", err)
			}
			return pid, true
		})
	})
	if !errors.Is(err, context.Canceled) || len(built) != 0 {
		t.Fatalf("the build stopped in its leftover's drop answered %q, %v; want nothing built and the context's end", built, err)
	}
	// freeKeyThenClose's error is joined to the answer only where buildSearchIndexes ended the
	// connection itself; a hijacked connection skips it.
	if !strings.Contains(err.Error(), searchIndexKeyName) {
		t.Fatalf("the build stopped in its leftover's drop answered %v; want freeKeyThenClose's word on %s, which a hijacked connection never gives", err, searchIndexKeyName)
	}
	if lines := loggedLines(records, searchIndexBuildOutlivedLine); len(lines) != 0 {
		t.Fatalf("the build stopped before its statement was sent logged %d lines reading %q; want none, since no build runs on", len(lines), searchIndexBuildOutlivedLine)
	}
	waitForGoneBackend(t, store, pid, "the build's connection went back to the pool, or out of it, open")
	requireSearchIndexKeyFree(t, store, "once the stopped build's backend ended")
	if oid, valid, found := indexValidity(t, store, slow.Name); !found || valid || oid != leftover {
		t.Fatalf("after the stop, %s is there: %t, valid: %t, oid %d; want the INVALID leftover %d, neither dropped nor built", slow.Name, found, valid, oid, leftover)
	}
	if builds := indexBuilds(t, store, slow.Name); len(builds) != 0 {
		t.Fatalf("after the stop, backends build %s: %v; want none", slow.Name, builds)
	}
}

// A bm25 build over rows that runs on past its process's context logs searchIndexBM25RepackLine as
// buildSearchIndexes leaves it to run: no later call logs it, since the next finds the index valid
// and skips it. The index is slowBM25SearchIndex's, a bm25 index over rows whose build takes about
// 3 s; the test ends the call's context mid-build (endSlowBuildInMidway) and waits for the backend
// to finish the index.
func TestAnOutlivedBM25BuildOverRowsLogsTheRepackItNeeds(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault) to read the build's lines.
	store := openTestStore(t)
	slow := slowBM25SearchIndex(t, store)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	pid, oid := endSlowBuildInMidway(t, store, slow)
	oneLine(t, records, searchIndexBuildOutlivedLine)
	line := oneLine(t, records, searchIndexBM25RepackLine)
	if line.Level != slog.LevelError {
		t.Fatalf("the outlived bm25 build's repack line is at %s; want ERROR", line.Level)
	}
	if index := loggedAttr(t, line, "index").String(); index != slow.Name {
		t.Fatalf("the outlived bm25 build's repack line names the index %q; want %q", index, slow.Name)
	}
	awaitIndexValid(t, store, slow.Name, oid, pid)
}

// slowBM25SearchIndexName is the name of slowBM25SearchIndex's index.
const slowBM25SearchIndexName = "search_index_test_slow_bm25"

// slowBM25SearchIndex makes a bm25 index on search_items whose concurrent build takes seconds, as
// slowSearchIndex does for a btree: 150 rows of search_items, and a bm25 index over an immutable
// function that sleeps 20 ms a row. Its statement holds searchBM25ConfigMarker, as every bm25
// index of searchIndexes does, so buildSearchIndexes treats it as one.
func slowBM25SearchIndex(t *testing.T, store *Store) SearchIndex {
	t.Helper()
	ctx := context.Background()
	if _, err := store.Pool.Exec(ctx, `create function search_index_test_slow_text(id text) returns text
		language plpgsql immutable as $$
		begin
			perform pg_sleep(0.02);
			return 'a slow build of ' || id;
		end $$`); err != nil {
		t.Fatalf("make the slow bm25 index's function: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
		select 'comment', 'slow-bm25-' || i, now(), 'comment', 'slow-bm25-' || i, 'a slow build', to_tsvector('english', 'a slow build')
		from generate_series(1, 150) i`); err != nil {
		t.Fatalf("write the slow bm25 index's rows of search_items: %v", err)
	}
	return SearchIndex{slowBM25SearchIndexName, "search_items", `create index concurrently if not exists search_index_test_slow_bm25
    on search_items using bm25 ((search_index_test_slow_text(id)))
    with (text_config = ` + searchBM25ConfigMarker + `);`}
}

// A build that runs on past its context's end and then fails, in a process that still runs, logs
// its error at ERROR (searchIndexOutlivedBuildFailedLine) with the index, and no other ending line,
// once its connection is closed and the catalog, read on a connection of the pool, holds the index
// not valid; the index is left INVALID for the next build. Control: a buildOutlivingContext that
// drops the outlived build's error logs no such line.
func TestASearchIndexBuildThatRunsOnAndFailsLogsItsError(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault) to read the build's lines.
	store := openTestStore(t)
	failing := slowSearchIndex(t, store, true)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	pid, _ := endSlowBuildInMidway(t, store, failing)
	oneLine(t, records, searchIndexBuildOutlivedLine)
	// The backend ends at the close, and the build's end is logged only after the close and
	// logOutlivedBuildEnd's read of the catalog, so the test waits for that line.
	waitForGoneBackend(t, store, pid, "the failed build's connection stays open")
	endings := []string{searchIndexOutlivedBuildFailedLine, searchIndexOutlivedBuildEndedLine, searchIndexOutlivedBuildUnreadLine}
	testwait.Until(t, "the outlived build's end to be logged", func() (int, bool) {
		logged := 0
		for _, line := range endings {
			logged += len(loggedLines(records, line))
		}
		return logged, logged > 0
	})
	for _, line := range endings[1:] {
		if logged := loggedLines(records, line); len(logged) != 0 {
			t.Fatalf("the failed build logged %q; want %q alone", line, endings[0])
		}
	}
	failed := oneLine(t, records, searchIndexOutlivedBuildFailedLine)
	if failed.Level != slog.LevelError {
		t.Fatalf("the failed build's line is at %s; want ERROR", failed.Level)
	}
	if index := loggedAttr(t, failed, "index").String(); index != failing.Name {
		t.Fatalf("the failed build's line names the index %q; want %q", index, failing.Name)
	}
	if err := loggedAttr(t, failed, "error").String(); !strings.Contains(err, "the build fails at its last row") {
		t.Fatalf("the failed build's line carries the error %q; want the build's own", err)
	}
	if _, valid, found := indexValidity(t, store, failing.Name); !found || valid {
		t.Fatalf("after the failed build, %s is there: %t, valid: %t; want it there and INVALID", failing.Name, found, valid)
	}
}

// closeAfterBuild is a pgx tracer that closes the network connection of a session whose CREATE
// INDEX CONCURRENTLY of slowSearchIndexName has just succeeded, so what the session runs next
// fails, as on a connection that broke once its build had committed.
type closeAfterBuild struct{}

// closeAfterBuildKey marks, in a statement's context, whether closeAfterBuild watches it.
type closeAfterBuildKey struct{}

func (closeAfterBuild) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, closeAfterBuildKey{}, strings.HasPrefix(data.SQL, "create index concurrently if not exists "+slowSearchIndexName))
}

func (closeAfterBuild) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if watched, _ := ctx.Value(closeAfterBuildKey{}).(bool); watched && data.Err == nil {
		_ = conn.PgConn().Conn().Close()
	}
}

// An outlived build that built its index and then answered an error, as one whose session broke
// before the restore of its settings does, logs searchIndexOutlivedBuildEndedLine at WARN with that
// error, and no searchIndexOutlivedBuildFailedLine: the catalog, read on a connection of the pool,
// holds the index valid under the oid the build was building. The build runs on a pool whose
// sessions close their network connection once the slow index's build has succeeded
// (closeAfterBuild), so the restore that follows it fails. Control: a logOutlivedBuildEnd that logs
// searchIndexOutlivedBuildFailedLine for every error logs it here, over a valid index.
func TestAnOutlivedSearchIndexBuildThatBuiltItsIndexAndThenFailedSaysSo(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault) to read the build's lines.
	store := openTestStore(t)
	slow := slowSearchIndex(t, store, false)
	breaking := storeWithPool(t, store.Pool.Config().ConnString(), func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = closeAfterBuild{}
	})
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	pid, oid := endSlowBuildInMidway(t, breaking, slow)
	endings := []string{searchIndexOutlivedBuildEndedLine, searchIndexOutlivedBuildFailedLine, searchIndexOutlivedBuildUnreadLine}
	testwait.Until(t, "the outlived build's end to be logged", func() (int, bool) {
		logged := 0
		for _, line := range endings {
			logged += len(loggedLines(records, line))
		}
		return logged, logged > 0
	})
	for _, line := range endings[1:] {
		if logged := loggedLines(records, line); len(logged) != 0 {
			t.Fatalf("the build that built its index and then failed logged %q; want %q alone", line, endings[0])
		}
	}
	ended := oneLine(t, records, searchIndexOutlivedBuildEndedLine)
	if ended.Level != slog.LevelWarn {
		t.Fatalf("the line of the build that built its index and then failed is at %s; want WARN", ended.Level)
	}
	if err := loggedAttr(t, ended, "error").String(); !strings.Contains(err, "restore") {
		t.Fatalf("the line of the build that built its index and then failed carries the error %q; want the failed restore's", err)
	}
	if now, valid, found := indexValidity(t, store, slow.Name); !found || !valid || now != oid {
		t.Fatalf("after the build that then failed, %s is there: %t, valid: %t, oid %d (the build's %d); want it valid under the build's oid", slow.Name, found, valid, now, oid)
	}
	waitForGoneBackend(t, store, pid, "the broken session's backend stays")
}

// A statement_timeout and a transaction_timeout that a database default sets, shorter than a build,
// do not end it: the build's settings set both to 0 for its session (pgmigrate's
// indexBuildSettings). The slow index's build takes about 3 s, and the database's new sessions take
// both at 1 s, which a session of the pool the build runs on reads first. Control: without the two
// in indexBuildSettings, the build answers "FATAL: terminating connection due to transaction
// timeout (SQLSTATE 25P04)".
func TestASearchIndexBuildOutlastsTheTimeoutsADatabaseDefaultSets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	slow := slowSearchIndex(t, store, false)
	var database string
	if err := store.Pool.QueryRow(ctx, "select current_database()").Scan(&database); err != nil {
		t.Fatal(err)
	}
	for _, setting := range []string{"statement_timeout", "transaction_timeout"} {
		if _, err := store.Pool.Exec(ctx, "alter database "+pgx.Identifier{database}.Sanitize()+" set "+setting+" = '1s'"); err != nil {
			t.Fatalf("set the database's default %s: %v", setting, err)
		}
	}
	// A pool of its own, opened after the defaults, so every session the build takes holds them.
	defaulted := storeWithPool(t, store.Pool.Config().ConnString(), func(*pgxpool.Config) {})
	var statement, transaction string
	if err := defaulted.Pool.QueryRow(ctx, "select current_setting('statement_timeout'), current_setting('transaction_timeout')").Scan(&statement, &transaction); err != nil || statement != "1s" || transaction != "1s" {
		t.Fatalf("a new session's statement_timeout and transaction_timeout are %q and %q, %v; want the database's 1s, or the build cannot meet them", statement, transaction, err)
	}
	built, err := defaulted.buildSearchIndexes(ctx, []SearchIndex{slow})
	if err != nil || !slices.Equal(built, []string{slow.Name}) {
		t.Fatalf("the build under the database's 1 s timeouts answered %q, %v; want %s built", built, err, slow.Name)
	}
	if _, valid, found := indexValidity(t, store, slow.Name); !found || !valid {
		t.Fatalf("after the build, %s is there: %t, valid: %t; want it valid", slow.Name, found, valid)
	}
}

// The control of TestASearchIndexBuildWhoseContextEndsRunsOnToAValidIndex: the same slow build run
// by ExecNonTransactional, without the outliving path, on a pooled connection, under the caller's
// context, which ends in mid-build. pgx breaks the statement's read and sends a CancelRequest, the
// backend stops the build, and the index is left INVALID for the next build to drop and build from
// the start.
func TestExecNonTransactionalUnderTheCallersContextLeavesABuildItEndsInvalid(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	slow := slowSearchIndex(t, store, false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pooled, err := store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	conn := pooled.Conn()
	done := make(chan error, 1)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		done <- pgmigrate.Locking{}.ExecNonTransactional(ctx, conn, pgmigrate.Migration{Name: "search index " + slow.Name, SQL: slow.Statement, NonTransactional: true}, nil)
	}()
	// The connection goes back to the pool only once the build has returned, however the test
	// ends: released while the build still reads on it, the pool would lend it out mid-statement,
	// and never released, it holds the pool's close (openTestStore's cleanup, registered earlier
	// and so run after this one) until the binary's deadline. A second Release does nothing.
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the build under the caller's context to return", returned)
		pooled.Release()
	})
	pid := awaitIndexBuildPhase(t, store, slow.Name, "building index")
	cancel()
	if err := testwait.Receive(t, "the build under the caller's context to answer", done); err == nil {
		t.Fatalf("the build whose context ended answered no error; want the cancellation")
	}
	pooled.Release()
	waitForGoneBackend(t, store, pid, "the cancelled build's backend runs on")
	if _, valid, found := indexValidity(t, store, slow.Name); !found || valid {
		t.Fatalf("after the build cancelled under the caller's context, the slow index is there: %t, valid: %t; want it there and INVALID", found, valid)
	}
}

// searchIndexNamed is the one of searchIndexes named name; t fails where none is.
func searchIndexNamed(t testing.TB, name string) SearchIndex {
	t.Helper()
	at := slices.IndexFunc(searchIndexes, func(index SearchIndex) bool { return index.Name == name })
	if at < 0 {
		t.Fatalf("no search index is named %q", name)
	}
	return searchIndexes[at]
}

// commentBM25Index writes 200 comments to search_items and answers search_items_bm25_comment, a
// real bm25 index of searchIndexes, for a test that builds it.
func commentBM25Index(t *testing.T, store *Store) SearchIndex {
	t.Helper()
	if _, err := store.Pool.Exec(context.Background(), `insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
		select 'comment', 'built-' || i, now(), 'comment', 'built-' || i, 'a comment the build indexes', to_tsvector('english', 'a comment the build indexes')
		from generate_series(1, 200) i`); err != nil {
		t.Fatalf("write the comments the build indexes: %v", err)
	}
	return searchIndexNamed(t, "search_items_bm25_comment")
}

// A real bm25 build sends its client no message before its answer: client_min_messages at error
// has Postgres send none of the NOTICEs pg_textsearch raises in a build, which pgmigrate's
// indexBuildSettings lists, so a client that has gone, as a stopped or killed process's has, is
// never written to before the index is valid
// (TestASearchIndexBuildWhoseProcessIsKilledBeforeItsScanEndsValid). The build runs on a pool whose
// connections record every notice they receive; a NOTICE raised on that pool first shows that the
// record sees one. Control: without client_min_messages in the build settings, the record holds
// "BM25 index build started for relation search_items_bm25_comment" and the three after it.
func TestASearchIndexBuildSendsItsClientNoMessage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := withoutSearchIndexes(t)
	index := commentBM25Index(t, store)
	var mu sync.Mutex
	var notices []string
	recording := storeWithPool(t, store.Pool.Config().ConnString(), func(config *pgxpool.Config) {
		config.ConnConfig.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
			mu.Lock()
			defer mu.Unlock()
			notices = append(notices, notice.Message)
		}
	})
	if _, err := recording.Pool.Exec(ctx, `do $$ begin raise notice 'the record sees a notice'; end $$`); err != nil {
		t.Fatalf("raise the notice that shows the record works: %v", err)
	}
	mu.Lock()
	seen := slices.Clone(notices)
	notices = nil
	mu.Unlock()
	if !slices.Equal(seen, []string{"the record sees a notice"}) {
		t.Fatalf("the pool's record holds %q after the probe; want the probe's notice alone, or the record cannot see the build's", seen)
	}
	built, err := recording.buildSearchIndexes(ctx, []SearchIndex{index})
	if err != nil || !slices.Equal(built, []string{index.Name}) {
		t.Fatalf("the build answered %q, %v; want %s built", built, err, index.Name)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(notices) != 0 {
		t.Fatalf("the build of %s sent its client %q; want no message before its answer", index.Name, notices)
	}
}

// killedBuildChildEnv carries the database URL into
// TestASearchIndexBuildInAProcessThatIsKilledChild, and killedBuildIndexEnv the name of the search
// index it builds; unset, that test skips.
const killedBuildChildEnv, killedBuildIndexEnv = "STORE_KILLED_SEARCH_INDEX_BUILD_URL", "STORE_KILLED_SEARCH_INDEX_BUILD_INDEX"

// A real bm25 build whose process is killed while the build waits for a writer before its scan, as
// a pod's stop can kill it, still ends VALID, though the database's default turns the client
// connection check on. The child process builds search_items_bm25_comment (buildSearchIndexes)
// while a transaction holds ROW EXCLUSIVE on search_items; it is killed with SIGKILL while the
// build waits, which closes its socket and sends Postgres no CancelRequest; then the writer ends.
// The database's default client_connection_check_interval of 100 ms would have Postgres poll the
// socket and end the backend FATAL, the index INVALID; the build's session sets it to 0, and sends
// the client no message (TestASearchIndexBuildSendsItsClientNoMessage), so Postgres learns of the
// close only at the build's answer: the backend finishes the index under the oid it was building,
// ends, and frees the key. Control: without buildSearchIndexes' set of
// client_connection_check_interval, the backend logs "FATAL: connection to client lost" while it
// waits and leaves the index INVALID.
func TestASearchIndexBuildWhoseProcessIsKilledBeforeItsScanEndsValid(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := withoutSearchIndexes(t)
	index := commentBM25Index(t, store)
	var database string
	if err := store.Pool.QueryRow(ctx, "select current_database()").Scan(&database); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool.Exec(ctx, "alter database "+pgx.Identifier{database}.Sanitize()+" set client_connection_check_interval = '100ms'"); err != nil {
		t.Fatalf("turn the client connection check on for the database's new sessions: %v", err)
	}
	writing, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writing.Rollback(context.Background()) }()
	if _, err := writing.Exec(ctx, "lock table search_items in row exclusive mode"); err != nil {
		t.Fatalf("take the writer's lock the build waits for: %v", err)
	}
	child := exec.CommandContext(testwait.Context(t), os.Args[0], "-test.run=^TestASearchIndexBuildInAProcessThatIsKilledChild$", "-test.count=1", "-test.v")
	// The child runs a named case, which belongs to a different shard.
	child.Env = append(os.Environ(), "TEST_TOTAL_SHARDS=", killedBuildChildEnv+"="+store.Pool.Config().ConnString(), killedBuildIndexEnv+"="+index.Name)
	var output bytes.Buffer
	child.Stdout, child.Stderr = &output, &output
	if err := child.Start(); err != nil {
		t.Fatalf("start the child that builds %s: %v", index.Name, err)
	}
	pid := awaitIndexBuildPhase(t, store, index.Name, "waiting for writers before build")
	oid, _, _ := indexValidity(t, store, index.Name)
	if err := child.Process.Kill(); err != nil {
		t.Fatalf("kill the child that builds %s: %v", index.Name, err)
	}
	_ = child.Wait()
	// The writer holds the build for a second more, ten of the database's connection check
	// intervals, so a check the build's session left on ends the backend here. With no write to the
	// client and no check, Postgres cannot see the close, and the backend waits on.
	testwait.Span(t, time.Second, "a backend that ended stays gone, so one read after the second shows whether a connection check ended it within it; nothing reports a check that does not come")
	if backendState(t, store, pid) == "" {
		t.Fatalf("the killed build's backend %d ended while the build waited for the writer, so Postgres saw its client's close; want it to wait on. The child's output:\n%s", pid, output.String())
	}
	if err := writing.Rollback(ctx); err != nil {
		t.Fatalf("end the writer: %v", err)
	}
	waitForGoneBackend(t, store, pid, "the killed build's backend runs on past the build")
	if now, valid, found := indexValidity(t, store, index.Name); !found || !valid || now != oid {
		t.Fatalf("after its process was killed before its scan, the build's backend %d ended with %s there: %t, valid: %t, oid %d (the build's %d); want it valid under the build's oid. The child's output:\n%s",
			pid, index.Name, found, valid, now, oid, output.String())
	}
	requireSearchIndexKeyFree(t, store, fmt.Sprintf("once the killed build's backend %d ended", pid))
}

// TestASearchIndexBuildInAProcessThatIsKilledChild builds the search index killedBuildIndexEnv
// names on the database killedBuildChildEnv names, for
// TestASearchIndexBuildWhoseProcessIsKilledBeforeItsScanEndsValid, which kills this process while
// the build waits; it skips where killedBuildChildEnv is unset.
func TestASearchIndexBuildInAProcessThatIsKilledChild(t *testing.T) {
	// Not parallel: it runs only as the child process TestASearchIndexBuildWhoseProcessIsKilledBeforeItsScanEndsValid starts with -test.run naming this test alone, and kills.
	databaseURL := os.Getenv(killedBuildChildEnv)
	if databaseURL == "" {
		t.Skip("runs only as the child of TestASearchIndexBuildWhoseProcessIsKilledBeforeItsScanEndsValid")
	}
	ctx := context.Background()
	store, err := Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}
	built, err := store.buildSearchIndexes(ctx, []SearchIndex{searchIndexNamed(t, os.Getenv(killedBuildIndexEnv))})
	t.Fatalf("the build the parent kills answered %q, %v; want it killed while it waits", built, err)
}
