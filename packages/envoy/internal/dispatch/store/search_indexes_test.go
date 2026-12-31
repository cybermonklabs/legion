package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

func withoutSearchIndexes(t *testing.T) *Store {
	t.Helper()
	return dropSearchIndexes(t, openTestStore(t))
}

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

func searchIndexNames() []string {
	names := make([]string, len(searchIndexes))
	for i, index := range searchIndexes {
		names[i] = index.Name
	}
	return names
}

func searchIndexBuildResults() []SearchIndexBuildResult {
	results := make([]SearchIndexBuildResult, len(searchIndexes))
	for i, index := range searchIndexes {
		results[i] = SearchIndexBuildResult{Name: index.Name, Outcome: SearchIndexBuilt}
	}
	return results
}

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

func TestBuildSearchIndexesBuildsEachMissingIndexOnceAndThenNone(t *testing.T) {
	t.Parallel()
	store := withoutSearchIndexes(t)
	ctx := context.Background()
	built, err := store.BuildSearchIndexes(ctx)
	if err != nil {
		t.Fatalf("the first build: %v", err)
	}
	if want := searchIndexBuildResults(); !slices.Equal(built, want) {
		t.Fatalf("the first build returned %+v; want every search index built, in order: %+v", built, want)
	}
	requireSearchIndexesReady(t, store, true, "after the first build")
	again, err := store.BuildSearchIndexes(ctx)
	if err != nil {
		t.Fatalf("the second build: %v", err)
	}
	if len(again) != 0 {
		t.Fatalf("the second build returned %+v; want none, since every search index is valid", again)
	}
	requireSearchIndexesReady(t, store, true, "after the second build")
}

func TestMissingSearchIndexesNamesEachIndexThatIsNotBuilt(t *testing.T) {
	t.Parallel()
	store := withoutSearchIndexes(t)
	ctx := context.Background()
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
	present := make([]string, len(searchIndexesOfThePresent))
	for i, index := range searchIndexesOfThePresent {
		present[i] = index.Name
	}
	requireMissing(present, "with every search index dropped")
	if _, err := store.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("build the search indexes: %v", err)
	}
	requireMissing(nil, "once every search index is built")
	const passIndex = "search_items_project_kind_author"
	if _, err := store.Pool.Exec(ctx, "drop index "+passIndex); err != nil {
		t.Fatalf("drop %s, an index of the filtered count pass: %v", passIndex, err)
	}
	requireMissing(nil, "with "+passIndex+" alone dropped")
	requireSearchIndexesReady(t, store, false, "with "+passIndex+" alone dropped")
	rebuilt, err := store.BuildSearchIndexes(ctx)
	if want := []SearchIndexBuildResult{{Name: passIndex, Outcome: SearchIndexBuilt}}; err != nil || !slices.Equal(rebuilt, want) {
		t.Fatalf("the build with %s alone dropped returned %+v, %v; want %+v", passIndex, rebuilt, err, want)
	}
	requireSearchIndexesReady(t, store, true, "once "+passIndex+" is built again")
	dropped := []string{searchIndexesOfThePresent[1].Name, searchIndexesOfThePresent[len(searchIndexesOfThePresent)-1].Name}
	for _, name := range dropped {
		if _, err := store.Pool.Exec(ctx, "drop index "+name); err != nil {
			t.Fatalf("drop %s: %v", name, err)
		}
	}
	requireMissing(dropped, "with "+strings.Join(dropped, " and ")+" dropped")
}

// The first form of the filtered count pass's author index served a test of author ->> 'id'
// (FilteredPassAuthorIDSQL). The build replaces it, and the index it leaves serves the pass and no such
// test; a query by project and kind can still read it.
func TestTheFilteredPassAuthorIndexServesNoTestOfAuthorArrowArrowID(t *testing.T) {
	t.Parallel()
	store := withoutSearchIndexes(t)
	ctx := context.Background()
	const index = "search_items_project_kind_author"
	const ofOneKind = `select ctid from search_items where kind = 'comment' and author ->> 'id' = 'someone@example.com'`
	const ofThePass = `select ctid from search_items where project_key = 'CORE' and kind = 'comment' and (` + FilteredPassAuthorIDSQL + `) = 'someone@example.com'`
	onlyIndex := func() []string {
		t.Helper()
		rows, err := store.Pool.Query(ctx, `select 'drop index ' || c.relname from pg_index i join pg_class c on c.oid = i.indexrelid
			where i.indrelid = 'search_items'::regclass and not i.indisprimary and c.relname <> $1`, index)
		if err != nil {
			t.Fatalf("read the other indexes of search_items: %v", err)
		}
		drops, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the other indexes of search_items: %v", err)
		}
		return append(drops, `alter table search_items drop constraint search_items_pkey cascade`)
	}
	requireServes := func(query, condition string, want bool, when string) {
		t.Helper()
		plan := explainWithoutSeqScan(t, store, query, onlyIndex()...)
		if !strings.Contains(plan, index) {
			t.Fatalf("%s: the plan reads no %s, so it shows nothing of it:\n%s", when, index, plan)
		}
		served := false
		for line := range strings.Lines(plan) {
			served = served || strings.Contains(line, "Index Cond:") && strings.Contains(line, condition)
		}
		if served != want {
			t.Fatalf("%s: %s serves %q: %t, want %t:\n%s", when, index, condition, served, want, plan)
		}
	}
	if _, err := store.Pool.Exec(ctx, "create index "+index+" on search_items (project_key, kind, (author ->> 'id'))"); err != nil {
		t.Fatalf("build the index's first form: %v", err)
	}
	requireServes(ofOneKind, "author ->> 'id'", true, "with the first form")

	built, err := store.BuildSearchIndexes(ctx)
	if want := (SearchIndexBuildResult{Name: index, Outcome: SearchIndexBuilt}); err != nil || !slices.Contains(built, want) {
		t.Fatalf("the build over the first form returned %+v, %v; want it to hold %+v", built, err, want)
	}
	requireSearchIndexesReady(t, store, true, "after the build over the first form")
	var forms int
	if err := store.Pool.QueryRow(ctx, `select count(*) from pg_class where relname like $1 || '%'`, index).Scan(&forms); err != nil {
		t.Fatalf("count the indexes named after %s: %v", index, err)
	}
	if forms != 1 {
		t.Fatalf("%d indexes are named after %s once the first form is replaced, want 1", forms, index)
	}
	requireServes(ofOneKind, "author ->> 'id'", false, "with the index of this build")
	requireServes(ofThePass, FilteredPassAuthorIDSQL, true, "with the index of this build")
}

// FilteredPassIndexesCurrentSQL holds only while each of the filtered count pass's four indexes is
// valid, ready and live: the three on search_items the builder builds, and issues_project_status,
// which a migration builds. Which of the twelve present indexes are built does not change it.
func TestFilteredPassIndexesCurrentSQLHoldsOnlyWhileEachPassIndexIsBuilt(t *testing.T) {
	t.Parallel()
	store := withoutSearchIndexes(t)
	ctx := context.Background()
	requireCurrent := func(want bool, when string) {
		t.Helper()
		var current bool
		if err := store.Pool.QueryRow(ctx, "select "+FilteredPassIndexesCurrentSQL).Scan(&current); err != nil {
			t.Fatalf("%s: read whether the filtered pass's indexes are current: %v", when, err)
		}
		if current != want {
			t.Fatalf("%s: FilteredPassIndexesCurrentSQL answered %t, want %t", when, current, want)
		}
	}
	build := func(when string) {
		t.Helper()
		if _, err := store.BuildSearchIndexes(ctx); err != nil {
			t.Fatalf("%s: build the search indexes: %v", when, err)
		}
	}
	drop := func(name string) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, "drop index "+name); err != nil {
			t.Fatalf("drop %s: %v", name, err)
		}
	}
	requireCurrent(false, "with every search index dropped")
	build("with every search index dropped")
	requireCurrent(true, "once every search index is built")
	drop("search_items_bm25")
	requireCurrent(true, "with search_items_bm25, an index of the present, dropped")
	for _, name := range []string{"search_items_project_kind_author", "search_items_project_kind_written_at", "search_items_project_kind_issue_key"} {
		drop(name)
		requireCurrent(false, "with "+name+" dropped")
		build("with " + name + " dropped")
		requireCurrent(true, "once "+name+" is built again")
	}

	const invalid = "search_items_project_kind_written_at"
	drop(invalid)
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
	builder, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { builder.Close(context.Background()) })
	if _, err := builder.Exec(ctx, "set statement_timeout = '200ms'"); err != nil {
		t.Fatal(err)
	}
	_, err = builder.Exec(ctx, "create index concurrently "+invalid+" on search_items (project_key, kind, written_at)")
	if pgErr := (*pgconn.PgError)(nil); !errors.As(err, &pgErr) || pgErr.Code != "57014" {
		t.Fatalf("the build while a writer holds search_items answered %v; want a statement timeout (57014)", err)
	}
	if err := holding.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	state, err := withConn(t, store, func(conn *pgx.Conn) (searchIndexCondition, error) {
		return searchIndexStateOn(ctx, conn, "search_items", invalid)
	})
	if err != nil || state != searchIndexLeftover {
		t.Fatalf("the catalog reads %s as %d, %v; want an INVALID leftover (%d)", invalid, state, err, searchIndexLeftover)
	}
	requireCurrent(false, "with "+invalid+" INVALID")
	build("with " + invalid + " INVALID")
	requireCurrent(true, "once the INVALID "+invalid+" is built again")

	drop("issues_project_status")
	requireCurrent(false, "with issues_project_status dropped")
}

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
		t.Fatalf("the build while a writer holds search_items returned %+v, %v; want no index built and a lock timeout", built, err)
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
	if want := searchIndexBuildResults(); !slices.Equal(built, want) {
		t.Fatalf("the build once the writer is gone returned %+v; want every search index built, the leftover among them: %+v", built, want)
	}
	if rebuilt := searchIndexesOnTable(t, store)[first]; rebuilt == oid {
		t.Fatalf("%s kept the leftover's oid %d; want it dropped and built again", first, oid)
	}
	requireSearchIndexesReady(t, store, true, "after the leftover was dropped and built again")
}

func loggedLines(records *logtest.Recorder, message string) []slog.Record {
	var matched []slog.Record
	for _, record := range records.Records() {
		if record.Message == message {
			matched = append(matched, record)
		}
	}
	return matched
}

func oneLine(t *testing.T, records *logtest.Recorder, message string) slog.Record {
	t.Helper()
	matched := loggedLines(records, message)
	if len(matched) != 1 {
		t.Fatalf("the log holds %d lines reading %q, want exactly one", len(matched), message)
	}
	return matched[0]
}

func loggedAttr(t *testing.T, record slog.Record, key string) slog.Value {
	t.Helper()
	var found slog.Value
	var ok bool
	record.Attrs(func(attr slog.Attr) bool {
		if attr.Key == key {
			found, ok = attr.Value, true
			return false
		}
		return true
	})
	if !ok {
		t.Fatalf("the line %q carries no %s attribute", record.Message, key)
	}
	return found
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the build's lines.
func TestABM25IndexBuiltOverRowsLogsTheRepackItNeeds(t *testing.T) {
	ctx := context.Background()
	empty := withoutSearchIndexes(t)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	if built, err := empty.BuildSearchIndexes(ctx); err != nil || !slices.Equal(built, searchIndexBuildResults()) {
		t.Fatalf("the build over an empty search_items returned %+v, %v; want every search index built", built, err)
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

func withConn[T any](t *testing.T, store *Store, read func(conn *pgx.Conn) (T, error)) (T, error) {
	t.Helper()
	conn, err := store.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	return read(conn.Conn())
}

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
		t.Fatalf("the build while another session holds the key returned %+v, %v; want nothing built and ErrSearchIndexBuildHeld", built, err)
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
		t.Fatalf("the build once the key is free returned %+v, %v; want every search index built", built, err)
	}
	requireSearchIndexesReady(t, store, true, "after the build once the key was free")
}

func TestASearchIndexBuildDefersToAPartialIndexBuild(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	if _, err := store.Pool.Exec(ctx, "drop index search_items_kind_written_at"); err != nil {
		t.Fatal(err)
	}
	fillScanned(t, store)
	_, end := startPartialScan(t, store, "scanned", "id")
	built, err := store.BuildSearchIndexes(ctx)
	if !errors.Is(err, ErrIndexBuildDeferred) || len(built) != 0 {
		t.Fatalf("the search build beside S answered %+v, %v; want nothing built and ErrIndexBuildDeferred", built, err)
	}
	if _, _, found := indexValidity(t, store, "search_items_kind_written_at"); found {
		t.Fatal("search_items_kind_written_at stands after the deferred build, want no build started")
	}
	end()
	if built, err := store.BuildSearchIndexes(ctx); err != nil || !slices.Equal(built, []SearchIndexBuildResult{{Name: "search_items_kind_written_at", Outcome: SearchIndexBuilt}}) {
		t.Fatalf("the search build once S ended answered %+v, %v; want search_items_kind_written_at built", built, err)
	}
}

// A search build takes the meaning vector index build's key (MVECIDXB) and the index retirement's
// key (IndexRetirementLockKey) on its session before its first build and holds them until it ends,
// so a meaning vector build or a retirement of a process of the release before this one, which reads
// no search key, finds its own key held and queues no statement whose snapshot the search build's
// last wait would wait for. It frees each with pg_advisory_unlock before it frees its own key and
// closes its session: a close frees a key only once Postgres has ended the backend, which pgx's Close
// does not wait for, so a retirement that follows in the same process, as storetest's template build
// runs one, would find the key held. With the search build of search_items_kind_written_at held in
// its read right before its statement (pgmigrate.ExecOptions.Before), another session's
// pg_try_advisory_lock of each key answers false; with it held at the unlock of its own key, its
// session still open, each answers true. The controls are a search build that reads those keys
// rather than taking them, beside which the first try answers true, and one that frees them by its
// close alone, beside which the second answers false.
func TestASearchBuildHoldsTheMeaningVectorAndRetirementKeysUntilItEnds(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	if _, err := database.Pool.Exec(ctx, "drop index search_items_kind_written_at"); err != nil {
		t.Fatal(err)
	}
	partialReads := 0
	building := newOwedBoundaryGate(func(data pgx.TraceQueryStartData) bool {
		if !strings.Contains(data.SQL, partialIndexBuildsSQL) {
			return false
		}
		partialReads++
		return partialReads == 2
	})
	freeingOwn := newOwedBoundaryGate(func(data pgx.TraceQueryStartData) bool {
		return data.SQL == keyUnlock && slices.Contains(data.Args, any(int64(SearchIndexLockKey)))
	})
	store := owedStoreAtBoundary(t, database, multitracer.New(building, freeingOwn))
	defer building.open()
	defer freeingOwn.open()
	answered := make(chan searchBuildAnswer, 1)
	go func() {
		built, err := store.BuildSearchIndexes(ctx)
		answered <- searchBuildAnswer{built, err}
	}()
	testwait.Receive(t, "the search build's read right before its statement", building.arrived)
	tryer := connectForTest(t, ctx, database)
	keys := []indexBuildKey{meaningVectorsIndexBuildKey, indexRetirementKey}
	for _, key := range keys {
		if keyFree(t, tryer, key.key) {
			t.Errorf("another session took %s beside the search build held right before its statement; want the build to hold it", key.name)
		}
	}
	building.open()
	testwait.Receive(t, "the search build's unlock of its own key", freeingOwn.arrived)
	for _, key := range keys {
		if !keyFree(t, tryer, key.key) {
			t.Errorf("another session could not take %s beside the search build held at the unlock of its own key; want the build to have freed it on its open session", key.name)
		}
	}
	freeingOwn.open()
	if got := testwait.Receive(t, "the search build", answered); got.err != nil || !slices.Equal(got.built, []SearchIndexBuildResult{{Name: "search_items_kind_written_at", Outcome: SearchIndexBuilt}}) {
		t.Fatalf("the search build answered %+v, %v; want search_items_kind_written_at built", got.built, got.err)
	}
}

const testOwnConnections = "search-index-budget-test"

// TestALongSearchIndexBuildHoldsNoConnectionOutsideItsPool runs the build in a store whose roles do
// not include worker, as those of envoy-dispatch migrate run with DISPATCH_ROLES=api do not, whose
// build takes its session and its lock watch from the shared pool.
func TestALongSearchIndexBuildHoldsNoConnectionOutsideItsPool(t *testing.T) {
	t.Parallel()
	const budget = 3
	builds := &buildBackend{}
	store := dropSearchIndexes(t, openTestStoreWithPool(t, func(config *pgxpool.Config) {
		poolOf(budget)(config)
		config.ConnConfig.Tracer = builds
	}))
	store.Pool.roles = roles.Of(roles.API)
	start := time.Unix(0, 0).UTC()
	fake := clocktest.New(start)
	store.locking.Clock = fake
	ctx := context.Background()
	own := store.Pool.Config().ConnConfig
	own.Tracer = nil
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
	t.Cleanup(func() {
		for _, conn := range held {
			conn.Release()
		}
	})
	type answer struct {
		built []SearchIndexBuildResult
		err   error
	}
	done := make(chan answer, 1)
	go func() {
		built, err := store.BuildSearchIndexes(ctx)
		done <- answer{built, err}
	}()
	writerPID := writer.PgConn().PID()
	testwait.Until(t, "the first build's backend to wait for the writer", func() (string, bool) {
		select {
		case got := <-done:
			t.Fatalf("the build returned %+v, %v before it waited for the writer", got.built, got.err)
		default:
		}
		pid := builds.pid.Load()
		if pid == 0 {
			return "the build has sent no create index concurrently", false
		}
		var waiting bool
		if err := reader.QueryRow(ctx, `select $1::integer = any(pg_blocking_pids($2))`, int32(writerPID), int32(pid)).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("the build's backend %d waits for the writer's %d: %t", pid, writerPID, waiting), waiting
	})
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
	if want := searchIndexBuildResults(); got.err != nil || !slices.Equal(got.built, want) {
		t.Fatalf("the build returned %+v, %v; want every search index built: %+v", got.built, got.err, want)
	}
	requireSearchIndexesReady(t, store, true, "after the build that outwaited its watch's readings")
}

// TestBuildSearchIndexesOnKeepsItsWatchOnTheBoundedCopy runs the build in a store whose roles do not
// include worker, whose lock watch waits for a connection of the shared pool.
func TestBuildSearchIndexesOnKeepsItsWatchOnTheBoundedCopy(t *testing.T) {
	t.Parallel()
	const bound = 2 * pgmigrate.IndexBuildLockTimeout
	database := dropSearchIndexes(t, openTestStoreWithPool(t, poolOf(3)))
	database.Pool.roles = roles.Of(roles.API)
	ctx := testwait.Context(t)
	start := time.Unix(0, 0).UTC()
	fake := clocktest.New(start)
	connect := func() *pgx.Conn {
		t.Helper()
		conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
		if err != nil {
			t.Fatalf("connect outside the saturated pool: %v", err)
		}
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
		return conn
	}
	reader, writer := connect(), connect()
	holder, err := writer.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, "lock table search_items in row exclusive mode"); err != nil {
		t.Fatalf("hold the build's writer: %v", err)
	}
	held := make([]*pgxpool.Conn, 2)
	for i := range held {
		held[i], err = database.Pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("hold pool connection %d: %v", i+1, err)
		}
		t.Cleanup(held[i].Release)
	}
	type answer struct {
		built []SearchIndexBuildResult
		err   error
	}
	done := make(chan answer, 1)
	go func() {
		built, err := database.BuildSearchIndexesOn(ctx, fake, bound, bound+time.Minute)
		done <- answer{built, err}
	}()
	backend := testwait.Until(t, "the bounded build to queue behind its writer", func() (uint32, bool) {
		select {
		case got := <-done:
			t.Fatalf("the bounded build answered %+v, %v before queuing", got.built, got.err)
		default:
		}
		var pid uint32
		err := reader.QueryRow(ctx, `select pid from pg_stat_activity
			where datname = current_database() and query = $1 and $2 = any(pg_blocking_pids(pid))`,
			searchIndexes[0].Statement, writer.PgConn().PID()).Scan(&pid)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false
		}
		if err != nil {
			t.Fatalf("read the bounded build's backend: %v", err)
		}
		return pid, true
	})
	first := fake.AwaitArmed(t, "the bounded build's watch to arm its first reading", 1)[0]
	fake.Set(first)
	watchEnd := first.Add(bound)
	fake.AwaitArmedAt(t, "the bounded copy's watch to wait for a pooled connection", watchEnd)
	fake.Set(start.Add(pgmigrate.IndexBuildLockTimeout + time.Second))
	fake.AwaitArmedAt(t, "the watch to remain waiting past production's five-minute bound on the Go clock", watchEnd)
	var queued bool
	if err := reader.QueryRow(ctx, "select $1 = any(pg_blocking_pids($2))", writer.PgConn().PID(), backend).Scan(&queued); err != nil || !queued {
		t.Fatalf("the same build no longer waits behind its writer after moving the Go clock: queued=%t, %v", queued, err)
	}
	fake.Set(watchEnd)
	held[0].Release()
	next := watchEnd.Add(first.Sub(start))
	fake.AwaitArmedAt(t, "the bounded watch to resume after its pool wait ends", next)
	fake.Set(next)
	fake.AwaitArmedAt(t, "the next watch reading to finish on the released pool connection", next.Add(first.Sub(start)))
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the build's writer: %v", err)
	}
	got := testwait.Receive(t, "the bounded build to finish after its writer ends", done)
	if got.err != nil || !slices.Equal(got.built, searchIndexBuildResults()) {
		t.Fatalf("the bounded build answered %+v, %v; want every search index built", got.built, got.err)
	}
	requireSearchIndexesReady(t, database, true, "after the bounded build")
}

func TestABoundedSearchIndexBuildUnlockEndsOnItsClock(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	gate := &holdSearchIndexUnlock{started: make(chan context.Context, 1), release: make(chan struct{})}
	traced := storeWithPool(t, database.Pool.Config().ConnString(), func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = gate
	})
	defer close(gate.release)
	fake := clocktest.New(time.Unix(0, 0))
	type answer struct {
		built []SearchIndexBuildResult
		err   error
	}
	done := make(chan answer, 1)
	go func() {
		built, err := traced.BuildSearchIndexesOn(testwait.Context(t), fake, time.Minute, 2*time.Minute)
		done <- answer{built, err}
	}()
	unlock := testwait.Receive(t, "the build to send its advisory unlock", gate.started)
	armed := fake.Armed()
	if len(armed) != 1 {
		t.Fatalf("the unlock has no single timeout on the build's clock: %v", armed)
	}
	cut := armed[0]
	fake.Set(cut.Add(-time.Nanosecond))
	if err := unlock.Err(); err != nil {
		t.Fatalf("the unlock ended before its clock reached the cut: %v", err)
	}
	select {
	case got := <-done:
		t.Fatalf("the build returned before its unlock's cut: %+v, %v", got.built, got.err)
	default:
	}
	fake.Set(cut)
	got := testwait.Receive(t, "the build to return its timed-out unlock", done)
	if !errors.Is(got.err, context.DeadlineExceeded) || !strings.Contains(got.err.Error(), "was not freed") {
		t.Fatalf("the build answered %+v, %v; want the returned unlock deadline and the key not freed", got.built, got.err)
	}
}

type holdSearchIndexUnlock struct {
	started chan context.Context
	release chan struct{}
}

func (g *holdSearchIndexUnlock) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == keyUnlock {
		g.started <- ctx
		select {
		case <-ctx.Done():
		case <-g.release:
		}
	}
	return ctx
}

func (*holdSearchIndexUnlock) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type buildBackend struct{ pid atomic.Uint32 }

func (b *buildBackend) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(data.SQL)), "create index concurrently") {
		b.pid.CompareAndSwap(0, conn.PgConn().PID())
	}
	return ctx
}

func (*buildBackend) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

const slowSearchIndexName = "search_index_test_slow"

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
	return searchIndexOf(slowSearchIndexName, fmt.Sprintf(`USING btree (search_index_test_slow(id, %t))`, failing))
}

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

func backendState(t *testing.T, store *Store, pid int32) string {
	t.Helper()
	var state string
	err := store.Pool.QueryRow(context.Background(), `select coalesce(state, '') from pg_stat_activity where pid = $1`, pid).Scan(&state)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read backend %d: %v", pid, err)
	}
	return state
}

func requireSearchIndexKeyFree(t *testing.T, store *Store, when string) {
	t.Helper()
	var granted bool
	if err := store.Pool.QueryRow(context.Background(), "select pg_try_advisory_lock($1) and pg_advisory_unlock($1)", SearchIndexLockKey).Scan(&granted); err != nil || !granted {
		t.Fatalf("%s, the search index build's key is free: %t, %v; want free", when, granted, err)
	}
}

func stopBuild(t *testing.T, store *Store, index SearchIndex, reached func() int32) (pid int32, built []SearchIndexBuildResult, err error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type answer struct {
		built []SearchIndexBuildResult
		err   error
	}
	answered := make(chan answer, 1)
	go func() {
		built, err := store.buildSearchIndexes(ctx, []SearchIndex{index})
		answered <- answer{built, err}
	}()
	pid = reached()
	cancel()
	got := testwait.Receive(t, "buildSearchIndexes to answer once its context ended", answered)
	return pid, got.built, got.err
}

func endSlowBuildInMidway(t *testing.T, store *Store, index SearchIndex) (pid int32, oid uint32) {
	t.Helper()
	pid, built, err := stopBuild(t, store, index, func() int32 { return awaitIndexBuildPhase(t, store, index.Name, "building index") })
	if !errors.Is(err, context.Canceled) || len(built) != 0 {
		t.Fatalf("the build whose context ended returned %+v, %v; want nothing built and the context's end", built, err)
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

func awaitIndexValid(t *testing.T, store *Store, name string, oid uint32, pid int32) {
	t.Helper()
	now := testwait.Until(t, name+" to be valid", func() (uint32, bool) {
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

func TestASearchIndexBuildWhoseContextEndsRunsOnToAValidIndex(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	slow := slowSearchIndex(t, store, false)
	pid, oid := endSlowBuildInMidway(t, store, slow)
	awaitIndexValid(t, store, slow.Name, oid, pid)
	waitForGoneBackend(t, store, pid, "the build's backend runs on past the build")
	requireSearchIndexKeyFree(t, store, fmt.Sprintf("once the build's backend %d ended", pid))
}

func TestASecondSearchIndexBuildFindsTheKeyHeldWhileAnEndedBuildRunsOn(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	slow := slowSearchIndex(t, store, false)
	pid, oid := endSlowBuildInMidway(t, store, slow)
	built, err := store.buildSearchIndexes(context.Background(), []SearchIndex{slow})
	if !errors.Is(err, ErrSearchIndexBuildHeld) || len(built) != 0 {
		t.Fatalf("the second build while the first build's backend runs on returned %+v, %v; want nothing built and ErrSearchIndexBuildHeld", built, err)
	}
	if builders := slices.Collect(maps.Keys(indexBuilds(t, store, slow.Name))); !slices.Equal(builders, []int32{pid}) {
		t.Fatalf("after the second build, the backends building the slow index are %v; want the first build's alone, %d", builders, pid)
	}
	awaitIndexValid(t, store, slow.Name, oid, pid)
	waitForGoneBackend(t, store, pid, "the build's backend runs on past the build")
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read that the build logs no searchIndexBuildOutlivedLine.
func TestASearchIndexBuildStoppedBeforeItsStatementIsSentLeavesNothingRunning(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	slow := slowSearchIndex(t, store, false)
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
		t.Fatalf("the build stopped in its leftover's drop returned %+v, %v; want nothing built and the context's end", built, err)
	}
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

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the build's lines.
func TestAnOutlivedBM25BuildOverRowsLogsTheRepackItNeeds(t *testing.T) {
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

type buildFault struct {
	index     string
	atRun     func()
	atRestore func()
	ends      string
	answered  atomic.Bool
	built     atomic.Bool
	ended     atomic.Bool
}

type buildFaultKey struct{}

func (f *buildFault) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	switch {
	case strings.HasPrefix(data.SQL, "create index concurrently if not exists "+f.index):
		if f.atRun != nil {
			f.atRun()
		}
		return context.WithValue(ctx, buildFaultKey{}, true)
	case f.atRestore != nil && f.answered.Load() && f.ended.CompareAndSwap(false, true):
		f.atRestore()
	case f.ends != "" && f.built.Load() && slices.Contains(data.Args, any(f.ends)) && f.ended.CompareAndSwap(false, true):
		past, cancel := context.WithTimeout(ctx, 0)
		cancel()
		return past
	}
	return ctx
}

func (f *buildFault) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if building, _ := ctx.Value(buildFaultKey{}).(bool); building {
		f.answered.Store(true)
		f.built.Store(data.Err == nil)
	}
}

type losableConn struct {
	net.Conn
	lost *atomic.Bool
}

func (c losableConn) Read(p []byte) (int, error) {
	if c.lost.Load() {
		return 0, io.ErrUnexpectedEOF
	}
	return c.Conn.Read(p)
}

func losable(config *pgxpool.Config) (lose func()) {
	var lost atomic.Bool
	dial := config.ConnConfig.DialFunc
	config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		if lost.Load() {
			return nil, io.ErrUnexpectedEOF
		}
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return losableConn{Conn: conn, lost: &lost}, nil
	}
	return func() { lost.Store(true) }
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the build's lines.
func TestABM25BuildThatFailsAfterItsStatementLogsTheRepackItNeeds(t *testing.T) {
	const name = "search_items_bm25_comment"
	for _, row := range []struct {
		name    string
		fault   func(*pgxpool.Config) *buildFault
		failure string
	}{
		{
			name:    "the restore of its session's settings",
			fault:   func(*pgxpool.Config) *buildFault { return &buildFault{index: name, ends: "role"} },
			failure: "restore role",
		},
		{
			name:    "the connection, before the answer",
			fault:   func(config *pgxpool.Config) *buildFault { return &buildFault{index: name, atRun: losable(config)} },
			failure: pgconn.ErrConnClosed.Error(),
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			store := withoutSearchIndexes(t)
			index := commentBM25Index(t, store)
			failing := storeWithPool(t, store.Pool.Config().ConnString(), func(config *pgxpool.Config) {
				config.ConnConfig.Tracer = row.fault(config)
			})
			records := &logtest.Recorder{}
			logtest.SetDefault(t, records)
			built, err := failing.buildSearchIndexes(context.Background(), []SearchIndex{index})
			if err == nil || !strings.Contains(err.Error(), row.failure) || len(built) != 0 {
				t.Fatalf("the build answered %+v, %v; want nothing built and an error that holds %q", built, err, row.failure)
			}
			line := oneLine(t, records, searchIndexBM25RepackLine)
			if named := loggedAttr(t, line, "index").String(); line.Level != slog.LevelError || named != name {
				t.Fatalf("the failed build's repack line names %q at %s; want %q at ERROR", named, line.Level, name)
			}
			testwait.Until(t, name+" to be valid, so that no later build builds it or logs its repack", func() (bool, bool) {
				_, valid, _ := indexValidity(t, store, name)
				return valid, valid
			})
		})
	}
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the build's lines.
func TestABM25BuildThatPostgresRefusesLogsNoRepack(t *testing.T) {
	refused := searchIndexOf("search_index_test_failing_bm25", `USING bm25 (((length(id) / 0)::text)) `+searchBM25ConfigOption)
	for _, row := range []struct {
		name  string
		stops bool
	}{
		{name: "its process serves on"},
		{name: "its process stops while the session's settings are restored", stops: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			store := withoutSearchIndexes(t)
			commentBM25Index(t, store)
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			if row.stops {
				store = storeWithPool(t, store.Pool.Config().ConnString(), func(config *pgxpool.Config) {
					config.ConnConfig.Tracer = &buildFault{index: refused.Name, atRestore: stop}
				})
			}
			records := &logtest.Recorder{}
			logtest.SetDefault(t, records)
			built, err := store.buildSearchIndexes(ctx, []SearchIndex{refused})
			if err == nil || !strings.Contains(err.Error(), "division by zero") || len(built) != 0 {
				t.Errorf("the build answered %+v, %v; want nothing built and Postgres's division by zero", built, err)
			}
			if stopped := ctx.Err() != nil; stopped != row.stops {
				t.Fatalf("the process stopped during the build: %t, want %t", stopped, row.stops)
			}
			if lines := loggedLines(records, searchIndexBM25RepackLine); len(lines) != 0 {
				t.Fatalf("the refused build logged %d lines reading %q; want none", len(lines), searchIndexBM25RepackLine)
			}
		})
	}
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the builds' lines.
func TestABM25BuildLogsTheRepackForRowsThatCameAfterAnEarlierBuildOfItsPass(t *testing.T) {
	store := withoutSearchIndexes(t)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	const empty, filled = "search_items_bm25_ask", "search_items_bm25_comment"
	store.searchIndexHooks.afterStatement = func(_ context.Context, statement string) error {
		if strings.Contains(statement, empty) {
			commentBM25Index(t, store)
		}
		return nil
	}
	built, err := store.buildSearchIndexes(context.Background(), []SearchIndex{searchIndexNamed(t, empty), searchIndexNamed(t, filled)})
	if err != nil || len(built) != 2 {
		t.Fatalf("the pass answered %+v, %v; want both indexes built", built, err)
	}
	if named := loggedAttr(t, oneLine(t, records, searchIndexBM25RepackLine), "index").String(); named != filled {
		t.Errorf("the repack line names %q, want %q, the one index built over rows", named, filled)
	}
}

const slowBM25SearchIndexName = "search_index_test_slow_bm25"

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
	return searchIndexOf(slowBM25SearchIndexName, `USING bm25 (search_index_test_slow_text(id)) `+searchBM25ConfigOption)
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the build's lines.
func TestASearchIndexBuildThatRunsOnAndFailsLogsItsError(t *testing.T) {
	store := openTestStore(t)
	failing := slowSearchIndex(t, store, true)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	pid, _ := endSlowBuildInMidway(t, store, failing)
	oneLine(t, records, searchIndexBuildOutlivedLine)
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

type closeAfterBuild struct{}

type closeAfterBuildKey struct{}

func (closeAfterBuild) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, closeAfterBuildKey{}, strings.HasPrefix(data.SQL, "create index concurrently if not exists "+slowSearchIndexName))
}

func (closeAfterBuild) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if watched, _ := ctx.Value(closeAfterBuildKey{}).(bool); watched && data.Err == nil {
		_ = conn.PgConn().Conn().Close()
	}
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the build's lines.
func TestAnOutlivedSearchIndexBuildThatBuiltItsIndexAndThenFailedSaysSo(t *testing.T) {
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
	adminExec(t, adminDatabaseURL(t), "alter role current_user in database "+pgx.Identifier{database}.Sanitize()+" reset statement_timeout")
	defaulted := storeWithPool(t, store.Pool.Config().ConnString(), func(*pgxpool.Config) {})
	var statement, transaction string
	if err := defaulted.Pool.QueryRow(ctx, "select current_setting('statement_timeout'), current_setting('transaction_timeout')").Scan(&statement, &transaction); err != nil || statement != "1s" || transaction != "1s" {
		t.Fatalf("a new session's statement_timeout and transaction_timeout are %q and %q, %v; want the database's 1s, or the build cannot meet them", statement, transaction, err)
	}
	built, err := defaulted.buildSearchIndexes(ctx, []SearchIndex{slow})
	if err != nil || !slices.Equal(built, []SearchIndexBuildResult{{Name: slow.Name, Outcome: SearchIndexBuilt}}) {
		t.Fatalf("the build under the database's 1 s timeouts returned %+v, %v; want %s built", built, err, slow.Name)
	}
	if _, valid, found := indexValidity(t, store, slow.Name); !found || !valid {
		t.Fatalf("after the build, %s is there: %t, valid: %t; want it valid", slow.Name, found, valid)
	}
}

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

func searchIndexNamed(t testing.TB, name string) SearchIndex {
	t.Helper()
	at := slices.IndexFunc(searchIndexes, func(index SearchIndex) bool { return index.Name == name })
	if at < 0 {
		t.Fatalf("no search index is named %q", name)
	}
	return searchIndexes[at]
}

func commentBM25Index(t *testing.T, store *Store) SearchIndex {
	t.Helper()
	if _, err := store.Pool.Exec(context.Background(), `insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
		select 'comment', 'built-' || i, now(), 'comment', 'built-' || i, 'a comment the build indexes', to_tsvector('english', 'a comment the build indexes')
		from generate_series(1, 200) i`); err != nil {
		t.Fatalf("write the comments the build indexes: %v", err)
	}
	return searchIndexNamed(t, "search_items_bm25_comment")
}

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
	if err != nil || !slices.Equal(built, []SearchIndexBuildResult{{Name: index.Name, Outcome: SearchIndexBuilt}}) {
		t.Fatalf("the build returned %+v, %v; want %s built", built, err, index.Name)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(notices) != 0 {
		t.Fatalf("the build of %s sent its client %q; want no message before its answer", index.Name, notices)
	}
}

const killedBuildChildEnv, killedBuildIndexEnv = "STORE_KILLED_SEARCH_INDEX_BUILD_URL", "STORE_KILLED_SEARCH_INDEX_BUILD_INDEX"

func TestASearchIndexBuildsSessionNeverChecksForItsClient(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	opened := openTestStore(t)
	config := opened.Pool.Config()
	config.ConnConfig.RuntimeParams["client_connection_check_interval"] = "100ms"
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open a pool whose sessions check for their client: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the checking pool to come back, so the pool closes", pool.Close)
	})
	store := &Store{Pool: NewPool(pool), storeSettings: opened.storeSettings}
	conns, err := store.backgroundBuildConns()
	if err != nil {
		t.Fatal(err)
	}
	session, err := store.acquireIndexBuildSession(ctx, conns, SearchIndexLockKey, ErrSearchIndexBuildHeld)
	if err != nil {
		t.Fatalf("take the build's session: %v", err)
	}
	var interval, before string
	read := session.QueryRow(ctx, `select setting, reset_val from pg_settings where name = 'client_connection_check_interval'`).Scan(&interval, &before)
	if err := store.finishIndexBuildSession(ctx, session, SearchIndexLockKey, searchIndexKeyName, read); err != nil {
		t.Fatalf("read the setting of the build's session and end it: %v", err)
	}
	if interval != "0" || before != "100" {
		t.Fatalf("the build's session checks for its client every %s ms, and its pool's sessions every %s ms; want 0, which never checks, and 100", interval, before)
	}
}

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
	waitForAClosedClientsCheck(t, store)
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

func waitForAClosedClientsCheck(t *testing.T, store *Store) {
	t.Helper()
	ctx := context.Background()
	for range 2 {
		connected, err := pgconn.Connect(ctx, store.Pool.Config().ConnString())
		if err != nil {
			t.Fatalf("connect the client whose close Postgres checks: %v", err)
		}
		client, err := connected.Hijack()
		if err != nil {
			t.Fatalf("take the connection from pgx, which cancels a statement whose connection breaks, so that a check alone ends it: %v", err)
		}
		pid := int32(client.PID)
		client.Frontend.SendQuery(&pgproto3.Query{String: "select pg_sleep(3600)"})
		if err := client.Frontend.Flush(); err != nil {
			t.Fatalf("send the statement of backend %d: %v", pid, err)
		}
		testwait.Until(t, fmt.Sprintf("backend %d to sleep in its client's statement", pid), func() (string, bool) {
			var waits string
			if err := store.Pool.QueryRow(ctx, "select coalesce(wait_event, '') from pg_stat_activity where pid = $1", pid).Scan(&waits); err != nil {
				t.Fatalf("read what backend %d waits for: %v", pid, err)
			}
			return waits, waits == "PgSleep"
		})
		if err := client.Conn.Close(); err != nil {
			t.Fatalf("close the client of backend %d: %v", pid, err)
		}
		waitForGoneBackend(t, store, pid, "Postgres has not checked for its client's close")
	}
}

//nolint:paralleltest // it runs only as the child process TestASearchIndexBuildWhoseProcessIsKilledBeforeItsScanEndsValid starts with -test.run naming this test alone, and kills.
func TestASearchIndexBuildInAProcessThatIsKilledChild(t *testing.T) {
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
	t.Fatalf("the build the parent kills returned %+v, %v; want it killed while it waits", built, err)
}
