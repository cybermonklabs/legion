package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// thingsRows creates things and writes 100 rows into it, so each marked build of things is recorded
// as owed under WithLargeTableBytes(1).
const thingsRows = "create table things (id integer, kind text); insert into things select i, 'kind ' || i % 7 from generate_series(1, 100) i"

// markedSQL is markedBuildText as a string.
func markedSQL(index, on string) string { return string(markedBuildText(index, on)) }

// migrationFS lays files out as a set's directory, each under migrations/.
func migrationFS(files map[string]string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for name, text := range files {
		fsys["migrations/"+name] = &fstest.MapFile{Data: []byte(text)}
	}
	return fsys
}

// loadSet is files as Migrate loads a set (pgmigrate.LoadBuilt), for a store's set (Store.migrations).
func loadSet(t *testing.T, files map[string]string) []pgmigrate.Migration {
	t.Helper()
	set, err := pgmigrate.LoadBuilt(migrationFS(files), "migrations")
	if err != nil {
		t.Fatalf("load the test's set: %v", err)
	}
	return set
}

// owedStore is a store on an empty database of the test's own, opened with WithLargeTableBytes(1)
// and opts, whose set is files, migrated: each marked build of a table that holds a row is recorded
// as owed and not built. It answers the database's URL too, for a second store on it.
func owedStore(t *testing.T, files map[string]string, opts ...OpenOption) (*Store, string) {
	t.Helper()
	store, databaseURL := openStepTestStore(t, append([]OpenOption{WithLargeTableBytes(1)}, opts...)...)
	store.migrations = loadSet(t, files)
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate the test's set: %v", err)
	}
	return store, databaseURL
}

// openSecondStore is a store Open returns with opts on databaseURL, whose set is files.
func openSecondStore(t *testing.T, databaseURL string, files map[string]string, opts ...OpenOption) *Store {
	t.Helper()
	store, err := Open(context.Background(), databaseURL, opts...)
	if err != nil {
		t.Fatalf("open a second store on the test's database: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the second store's pool to come back, so the pool closes", store.Pool.Close)
	})
	store.migrations = loadSet(t, files)
	return store
}

// owedNames is the schema-qualified name of each index OwedIndexes answers, in its order.
func owedNames(t *testing.T, store *Store) []string {
	t.Helper()
	owed, err := store.OwedIndexes(context.Background())
	if err != nil {
		t.Fatalf("OwedIndexes: %v", err)
	}
	names := []string{}
	for _, index := range owed {
		names = append(names, index.Schema+"."+index.Index)
	}
	return names
}

// declaredNames is the schema-qualified name of each index DeclaredIndexes answers, in its order.
func declaredNames(t *testing.T, store *Store) []string {
	t.Helper()
	declared, err := store.DeclaredIndexes(context.Background())
	if err != nil {
		t.Fatalf("DeclaredIndexes: %v", err)
	}
	names := []string{}
	for _, index := range declared {
		names = append(names, index.Schema+"."+index.Index)
	}
	return names
}

// holdKey takes the advisory key on a connection of its own to store's database, shared or
// exclusive, and answers the function that frees it.
func holdKey(t *testing.T, store *Store, key int64, shared bool) (free func()) {
	t.Helper()
	ctx := context.Background()
	conn := connectForTest(t, ctx, store)
	lock, unlock := "pg_advisory_lock", "pg_advisory_unlock"
	if shared {
		lock, unlock = lock+"_shared", unlock+"_shared"
	}
	if _, err := conn.Exec(ctx, "select "+lock+"($1)", key); err != nil {
		t.Fatalf("take the advisory key %#x: %v", key, err)
	}
	return func() {
		t.Helper()
		var freed bool
		if err := conn.QueryRow(ctx, "select "+unlock+"($1)", key).Scan(&freed); err != nil || !freed {
			t.Fatalf("free the advisory key %#x: %t, %v", key, freed, err)
		}
	}
}

// lockTable opens a transaction on a connection of its own that has run only lock table in mode,
// and answers the function that commits it, once however often it is called; the test's end commits
// it too. A read committed transaction that ran only a lock holds no snapshot, so it holds up only
// a statement that waits for its lock.
func lockTable(t *testing.T, store *Store, table, mode string) (commit func() error) {
	t.Helper()
	ctx := context.Background()
	holder := connectForTest(t, ctx, store)
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	var committed error
	commit = func() error {
		once.Do(func() { committed = tx.Commit(context.Background()) })
		return committed
	}
	t.Cleanup(func() { _ = commit() })
	if _, err := tx.Exec(ctx, "lock table "+table+" in "+mode+" mode"); err != nil {
		t.Fatalf("lock %s in %s mode: %v", table, mode, err)
	}
	return commit
}

// leaveInvalidIndex leaves an INVALID index name on table, as a concurrent build that failed leaves
// one: a unique build over column * 0, which every two rows of table share, fails with SQLSTATE
// 23505 once its catalog entry is made. It answers the index's oid.
func leaveInvalidIndex(t *testing.T, store *Store, name, table, column string) uint32 {
	t.Helper()
	_, err := store.Pool.Exec(context.Background(), "create unique index concurrently "+name+" on "+table+" (("+column+" * 0))")
	if !ReadSQLState(err).Is(pgerrcode.UniqueViolation) {
		t.Fatalf("the unique build of %s over shared keys answered %v, want SQLSTATE 23505", name, err)
	}
	oid, valid, found := indexValidity(t, store, name)
	if !found || valid {
		t.Fatalf("%s found %t, valid %t after its failed build; want an INVALID index", name, found, valid)
	}
	return oid
}

// invalidOn says whether an INVALID index name stands on table in store's database.
func invalidOn(t *testing.T, store *Store, name, table string) bool {
	t.Helper()
	var invalid bool
	if err := store.Pool.QueryRow(context.Background(), `select exists (select from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = to_regclass($1) and c.relname = $2 and not i.indisvalid)`, table, name).Scan(&invalid); err != nil {
		t.Fatalf("read whether an INVALID %s stands on %s: %v", name, table, err)
	}
	return invalid
}

// waitForBuild waits until pg_stat_progress_create_index lists a build of table in store's database
// in a phase that begins with phase, and answers its backend's pid.
func waitForBuild(t *testing.T, store *Store, table, phase string) int32 {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("a build of %s in the phase %q", table, phase), func() (int32, bool) {
		var pid int32
		err := store.Pool.QueryRow(context.Background(), `select pid from pg_stat_progress_create_index
			where relid = to_regclass($1) and starts_with(phase, $2)
			  and datid = (select oid from pg_database where datname = current_database())
			order by pid limit 1`, table, phase).Scan(&pid)
		return pid, err == nil
	})
}

// buildsOf is the pid of each backend pg_stat_progress_create_index lists building an index of table
// in store's database.
func buildsOf(t *testing.T, store *Store, table string) []int32 {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), `select pid from pg_stat_progress_create_index
		where relid = to_regclass($1) and datid = (select oid from pg_database where datname = current_database())
		order by pid`, table)
	if err != nil {
		t.Fatalf("read the builds of %s: %v", table, err)
	}
	pids, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		t.Fatalf("read the builds of %s: %v", table, err)
	}
	return pids
}

// jobSessions is the pid of each session of store's database whose application_name is
// IndexBuildApplication.
func jobSessions(t *testing.T, store *Store) []int32 {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), `select pid from pg_stat_activity
		where datname = current_database() and application_name = $1 order by pid`, IndexBuildApplication)
	if err != nil {
		t.Fatalf("read the sessions of %s: %v", IndexBuildApplication, err)
	}
	pids, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		t.Fatalf("read the sessions of %s: %v", IndexBuildApplication, err)
	}
	return pids
}

// fillScanned creates the table scanned on store's database and writes 6,000 rows into it, for
// startPartialScan.
func fillScanned(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.Pool.Exec(context.Background(), "create table scanned (id integer); insert into scanned select generate_series(1, 6000)"); err != nil {
		t.Fatalf("make scanned: %v", err)
	}
}

// startPartialScan starts, on a connection of its own, a concurrent build of a partial index of
// table's integer column, whose predicate calls ib_sleep_row, an immutable function that sleeps
// 5 ms for each row, so the build stays in its table scan for 5 ms a row. It waits until
// pg_stat_progress_create_index shows that build scanning table, and answers its pid and the
// function that cancels it and waits for its end; the test's end cancels it too.
func startPartialScan(t *testing.T, store *Store, table, column string) (pid uint32, end func()) {
	t.Helper()
	ctx := context.Background()
	if _, err := store.Pool.Exec(ctx, `create or replace function ib_sleep_row(i integer) returns boolean
		language plpgsql immutable as $$ begin perform pg_sleep(0.005); return true; end $$`); err != nil {
		t.Fatalf("make ib_sleep_row: %v", err)
	}
	conn := connectForTest(t, ctx, store)
	pid = conn.PgConn().PID()
	done := startStatement(t, conn, store, "create index concurrently "+table+"_scan on "+table+" ("+column+") where ib_sleep_row("+column+")")
	if scanning := waitForBuild(t, store, table, "building index: scanning table"); scanning != int32(pid) {
		t.Fatalf("pid %d scans %s, want the partial build's pid %d", scanning, table, pid)
	}
	return pid, func() {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, "select pg_cancel_backend($1)", pid); err != nil {
			t.Fatalf("cancel the partial build of pid %d: %v", pid, err)
		}
		if err := testwait.Receive(t, "the cancelled partial build to return", done); !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
			t.Fatalf("the cancelled partial build of pid %d returned %v, want SQLSTATE 57014", pid, err)
		}
	}
}

// buildAnswer is what a call of BuildOwedIndexes answered.
type buildAnswer struct {
	built []string
	err   error
}

// startBuildOwedIndexes calls BuildOwedIndexes on a goroutine of its own and answers the channel
// its answer comes on.
func startBuildOwedIndexes(ctx context.Context, store *Store, leftAlone func(string) bool, last []string) <-chan buildAnswer {
	answered := make(chan buildAnswer, 1)
	go func() {
		built, err := store.BuildOwedIndexes(ctx, leftAlone, last)
		answered <- buildAnswer{built, err}
	}()
	return answered
}

// requireDeferred fails t unless err is ErrIndexBuildDeferred whose message holds why, and built
// is empty.
func requireDeferred(t *testing.T, built []string, err error, why string) {
	t.Helper()
	if !errors.Is(err, ErrIndexBuildDeferred) || !strings.Contains(err.Error(), why) || len(built) != 0 {
		t.Fatalf("BuildOwedIndexes answered %q, %v; want nothing built and ErrIndexBuildDeferred naming %q", built, err, why)
	}
	t.Logf("the deferral: %v", err)
}

// requireFailure fails t unless err is an *IndexBuildFailure of index on table, and answers it.
func requireFailure(t *testing.T, err error, index, table string) *IndexBuildFailure {
	t.Helper()
	var failure *IndexBuildFailure
	if !errors.As(err, &failure) || failure.Index != index || failure.Table != table {
		t.Fatalf("BuildOwedIndexes answered %v; want an *IndexBuildFailure of %s on %s", err, index, table)
	}
	return failure
}

// A marked build's declaration outlives the build that wrote it: the first store's step records
// things_kind as owed and declares it, and builds small_k in the step and declares it too, but
// declares no row for listed_k, which its own WithNoLongerOwedIndexes lists. A second store on the
// same database whose set lacks things_kind's migration reads its declaration (DeclaredIndexes) and
// does not owe it (OwedIndexes), and its job builds nothing. Once the first store's job has built
// things_kind, neither store reads a declaration, and both rows stay; a hand drop of things_kind
// makes the second read it again. A drop of small makes the next read delete small_k's row, and a
// third store that lists things_kind as no longer owed deletes things_kind's. A database migrated
// from empty through the embedded set reads no declaration. The controls: a read of the store's own
// owed set alone reads nothing in the second store; a table of owed builds alone, its row deleted
// once the index is valid, reads nothing after the hand drop.
func TestTheDeclarationsOutliveTheBuildThatWroteThem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	files := map[string]string{
		"0001_tables.up.sql":      thingsRows + "; create table small (k integer); create table listed (k integer)",
		"0002_things_kind.up.sql": markedSQL("things_kind", "things (kind)"),
		"0003_small_k.up.sql":     markedSQL("small_k", "small (k)"),
		"0004_listed_k.up.sql":    markedSQL("listed_k", "listed (k)"),
	}
	first, databaseURL := owedStore(t, files, WithNoLongerOwedIndexes("public.listed_k"))
	rows := declarations(t, first)
	want := []declaration{
		{Version: 3, Schema: "public", Table: "small", Index: "small_k", OwedSinceApplied: true},
		{Version: 2, Schema: "public", Table: "things", Index: "things_kind", OwedSinceApplied: true},
	}
	if !slices.Equal(rows, want) {
		t.Fatalf("index_build_declarations holds %+v, want %+v", rows, want)
	}
	without := map[string]string{}
	for name, text := range files {
		if name != "0002_things_kind.up.sql" {
			without[name] = text
		}
	}
	second := openSecondStore(t, databaseURL, without)
	declared, err := second.DeclaredIndexes(ctx)
	if err != nil {
		t.Fatalf("the second store's DeclaredIndexes: %v", err)
	}
	var applied time.Time
	if err := second.Pool.QueryRow(ctx, "select applied_at from schema_migrations where version = 2").Scan(&applied); err != nil {
		t.Fatal(err)
	}
	if len(declared) != 1 || declared[0].Version != 2 || declared[0].Schema != "public" || declared[0].Table != "things" ||
		declared[0].Index != "things_kind" || !declared[0].OwedSince.Equal(applied) || declared[0].Building || declared[0].Age < 0 {
		t.Fatalf("the second store reads the declarations %+v, want things_kind's alone, version 2, owed since %v, not building", declared, applied)
	}
	if got := owedNames(t, second); len(got) != 0 {
		t.Errorf("the second store owes %v, want none: its set lacks things_kind's migration", got)
	}
	if built, err := second.BuildOwedIndexes(ctx, nil, nil); err != nil || len(built) != 0 {
		t.Fatalf("the second store's BuildOwedIndexes answered %q, %v; want nothing built", built, err)
	}
	if _, _, found := indexValidity(t, first, "things_kind"); found {
		t.Fatal("things_kind stands after the second store's job, which does not declare it")
	}
	if built, err := first.BuildOwedIndexes(ctx, nil, nil); err != nil || !slices.Equal(built, []string{"public.things_kind"}) {
		t.Fatalf("the first store's BuildOwedIndexes answered %q, %v; want [public.things_kind]", built, err)
	}
	for which, store := range map[string]*Store{"first": first, "second": second} {
		if got := declaredNames(t, store); len(got) != 0 {
			t.Errorf("once things_kind is valid, the %s store reads the declarations %v, want none", which, got)
		}
	}
	if got := declarations(t, first); !slices.Equal(got, want) {
		t.Errorf("once things_kind is valid, index_build_declarations holds %+v, want both rows still %+v", got, want)
	}
	if _, err := first.Pool.Exec(ctx, "drop index things_kind"); err != nil {
		t.Fatal(err)
	}
	if got := declaredNames(t, second); !slices.Equal(got, []string{"public.things_kind"}) {
		t.Errorf("after a hand drop of things_kind the second store reads %v, want [public.things_kind]", got)
	}
	if _, err := first.Pool.Exec(ctx, "drop table small"); err != nil {
		t.Fatal(err)
	}
	if got := declaredNames(t, second); !slices.Equal(got, []string{"public.things_kind"}) {
		t.Errorf("after the drop of small the second store reads %v, want [public.things_kind]", got)
	}
	if got := declarations(t, first); !slices.Equal(got, want[1:]) {
		t.Errorf("once a read followed the drop of small, index_build_declarations holds %+v, want %+v", got, want[1:])
	}
	third := openSecondStore(t, databaseURL, without, WithNoLongerOwedIndexes("public.things_kind"))
	if got := declaredNames(t, third); len(got) != 0 {
		t.Errorf("a store that lists things_kind as no longer owed reads %v, want none", got)
	}
	if got := declarations(t, first); len(got) != 0 {
		t.Errorf("once that store read the declarations, index_build_declarations holds %+v, want none", got)
	}
	if got := declaredNames(t, openTestStore(t)); len(got) != 0 {
		t.Errorf("a database migrated from empty through the embedded set reads the declarations %v, want none", got)
	}
}

// A marked build recorded as owed is owed: OwedIndexes answers things_kind, owed since its version's
// applied_at, with its version, table and migration, and not building. A marked build whose version
// is not recorded, things_id of 0003 beyond MigrateThrough(2), is not owed. The control is an owed
// set read from the store's owable set alone, which holds things_id too.
func TestTheOwedSetHoldsAMarkedBuildThatIsNotValid(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := openStepTestStore(t, WithLargeTableBytes(1))
	store.migrations = loadSet(t, map[string]string{
		"0001_things.up.sql":      thingsRows,
		"0002_things_kind.up.sql": markedSQL("things_kind", "things (kind)"),
		"0003_things_id.up.sql":   markedSQL("things_id", "things (id)"),
	})
	if err := store.MigrateThrough(ctx, 2); err != nil {
		t.Fatalf("migrate through 0002: %v", err)
	}
	owed, err := store.OwedIndexes(ctx)
	if err != nil {
		t.Fatalf("OwedIndexes: %v", err)
	}
	var applied time.Time
	if err := store.Pool.QueryRow(ctx, "select applied_at from schema_migrations where version = 2").Scan(&applied); err != nil {
		t.Fatal(err)
	}
	if len(owed) != 1 {
		t.Fatalf("OwedIndexes answered %+v, want things_kind alone", owed)
	}
	index := owed[0]
	if index.Schema != "public" || index.Index != "things_kind" || index.Table != "things" || index.Version != 2 ||
		!strings.HasPrefix(index.Migration, "0002_things_kind") || !index.OwedSince.Equal(applied) || index.Building || index.Age < 0 {
		t.Errorf("OwedIndexes answered %+v; want things_kind of things, version 2, owed since its applied_at %v, not building", index, applied)
	}
}

// The owed set leaves out a marked build whose index a later migration drops, marked (b1) or
// transactional (b2), one whose table a later migration drops (b3), one whose index is valid (b4)
// and one the store lists as no longer owed (b5), and the declarations hold none of them: b1, b2
// and b5 are declared by no step, b3's row goes at the read once its table is gone, and b4 is
// valid. OwableIndexes still holds b3 and b4, so the set leaves them out by the catalog. The control
// is an owed set of every recorded marked build, which holds all five.
func TestTheOwedSetLeavesOutTheDroppedLaterTheGoneAndTheValid(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var tables []string
	for i := 1; i <= 5; i++ {
		tables = append(tables, fmt.Sprintf("create table t%d (k integer); insert into t%d select generate_series(1, 10)", i, i))
	}
	store, _ := owedStore(t, map[string]string{
		"0001_tables.up.sql":  strings.Join(tables, "; "),
		"0002_b1.up.sql":      markedSQL("b1", "t1 (k)"),
		"0003_b2.up.sql":      markedSQL("b2", "t2 (k)"),
		"0004_b3.up.sql":      markedSQL("b3", "t3 (k)"),
		"0005_b4.up.sql":      markedSQL("b4", "t4 (k)"),
		"0006_b5.up.sql":      markedSQL("b5", "t5 (k)"),
		"0007_drop_b1.up.sql": "-- pgmigrate:non-transactional\ndrop index concurrently if exists b1;",
		"0008_drop_b2.up.sql": "drop index if exists b2",
		"0009_drop_t3.up.sql": "drop table t3",
	}, WithNoLongerOwedIndexes("public.b5"))
	if _, err := store.Pool.Exec(ctx, "create index b4 on t4 (k)"); err != nil {
		t.Fatal(err)
	}
	owable, err := store.OwableIndexes()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, index := range owable {
		names = append(names, index.qualified())
	}
	if !slices.Equal(names, []string{"public.b3", "public.b4"}) {
		t.Errorf("OwableIndexes holds %v, want [public.b3 public.b4]", names)
	}
	if got := owedNames(t, store); len(got) != 0 {
		t.Errorf("OwedIndexes answered %v, want none", got)
	}
	if got := declaredNames(t, store); len(got) != 0 {
		t.Errorf("DeclaredIndexes answered %v, want none", got)
	}
	if got := declarations(t, store); len(got) != 1 || got[0].Index != "b4" {
		t.Errorf("index_build_declarations holds %+v, want b4's row alone", got)
	}
}

// An index an operator built by hand is not owed: graph_tuples_current_in, dropped and built again
// by its own definition without concurrently, is not in OwedIndexes, and BuildOwedIndexes builds
// nothing. While it is dropped, the control, OwedIndexes holds it.
func TestAnIndexBuiltByHandIsNotOwed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	var definition string
	if err := store.Pool.QueryRow(ctx, "select pg_get_indexdef('graph_tuples_current_in'::regclass)").Scan(&definition); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool.Exec(ctx, "drop index graph_tuples_current_in"); err != nil {
		t.Fatal(err)
	}
	if got := owedNames(t, store); !slices.Equal(got, []string{"public.graph_tuples_current_in"}) {
		t.Fatalf("with graph_tuples_current_in dropped OwedIndexes answered %v, want it alone", got)
	}
	if _, err := store.Pool.Exec(ctx, definition); err != nil {
		t.Fatalf("build graph_tuples_current_in by hand: %v", err)
	}
	if got := owedNames(t, store); len(got) != 0 {
		t.Errorf("with graph_tuples_current_in built by hand OwedIndexes answered %v, want none", got)
	}
	if built, err := store.BuildOwedIndexes(ctx, nil, nil); err != nil || len(built) != 0 {
		t.Errorf("BuildOwedIndexes answered %q, %v; want nothing built", built, err)
	}
}

// The job defers while a session holds SearchIndexLockKey, as a search build does: BuildOwedIndexes
// of an owed partial build answers ErrIndexBuildDeferred naming that key and starts no build; once
// the key is free, the next call builds it. The control is a job that reads the run key alone.
func TestTheJobDefersWhileASearchIndexBuildHoldsItsKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := owedStore(t, map[string]string{
		"0001_t.up.sql":      "create table t (k integer); insert into t select generate_series(1, 100)",
		"0002_t_part.up.sql": markedSQL("t_part", "t (k) where k > 0"),
	})
	free := holdKey(t, store, SearchIndexLockKey, false)
	built, err := store.BuildOwedIndexes(ctx, nil, nil)
	requireDeferred(t, built, err, "SearchIndexLockKey")
	if _, _, found := indexValidity(t, store, "t_part"); found {
		t.Fatal("t_part stands after the deferred call, want no build started")
	}
	free()
	if built, err := store.BuildOwedIndexes(ctx, nil, nil); err != nil || !slices.Equal(built, []string{"public.t_part"}) {
		t.Fatalf("BuildOwedIndexes once the key was free answered %q, %v; want [public.t_part]", built, err)
	}
	if _, valid, _ := indexValidity(t, store, "t_part"); !valid {
		t.Error("t_part is not valid after its build")
	}
}

// A retryable failure holds no later owed index behind it: a_k, the earlier by version, waits for
// H's lock on a past its build's lock bound, shortened to 1 s, so the first call answers an
// *OwedIndexRetry naming it and builds nothing more; the next call, whose last names a_k, builds
// b_k first and then tries a_k, which fails the same way; once H commits, a_k builds. The control
// is a job that ignores last, which never reaches b_k.
func TestARetryableFailureLetsLaterOwedIndexesBuild(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := owedStore(t, map[string]string{
		"0001_tables.up.sql": "create table a (k integer); insert into a select generate_series(1, 10); create table b (k integer); insert into b select generate_series(1, 10)",
		"0002_a_k.up.sql":    markedSQL("a_k", "a (k)"),
		"0003_b_k.up.sql":    markedSQL("b_k", "b (k)"),
	})
	store.owedIndexBuildTimeout = time.Second
	commit := lockTable(t, store, "a", "share")
	built, err := store.BuildOwedIndexes(ctx, nil, nil)
	var retry *OwedIndexRetry
	if !errors.As(err, &retry) || retry.Index != "public.a_k" || len(built) != 0 {
		t.Fatalf("the first call answered %q, %v; want nothing built and an *OwedIndexRetry of public.a_k", built, err)
	}
	if _, _, found := indexValidity(t, store, "b_k"); found {
		t.Fatal("b_k stands after the first call, which was to stop at a_k")
	}
	built, err = store.BuildOwedIndexes(ctx, nil, []string{"public.a_k"})
	if !errors.As(err, &retry) || retry.Index != "public.a_k" || !slices.Equal(built, []string{"public.b_k"}) {
		t.Fatalf("the call with a_k last answered %q, %v; want [public.b_k] built and an *OwedIndexRetry of public.a_k", built, err)
	}
	if err := commit(); err != nil {
		t.Fatal(err)
	}
	if built, err := store.BuildOwedIndexes(ctx, nil, []string{"public.a_k"}); err != nil || !slices.Equal(built, []string{"public.a_k"}) {
		t.Fatalf("the call once H committed answered %q, %v; want [public.a_k]", built, err)
	}
}

// A valid index of an owed name on another table hides no owed build: ib_x of t is recorded owed,
// and an operator builds ib_x on u by hand. OwedIndexes holds public.ib_x and DeclaredIndexes reads
// its declaration as not valid, since each reads the index of that name on t alone, and the job's
// build meets pgmigrate's refusal of that relation (*pgmigrate.IndexNameTakenError), which comes
// back as an *IndexBuildFailure with the zero SQLState, for the failed line; ib_x on u stands as
// it was. The control is a validity read by the index's name alone, which hides the build.
func TestAValidIndexOfTheNameOnAnotherTableHidesNoOwedBuild(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := owedStore(t, map[string]string{
		"0001_tables.up.sql": "create table t (k integer); insert into t select generate_series(1, 10); create table u (c integer); insert into u values (1)",
		"0002_ib_x.up.sql":   markedSQL("ib_x", "t (k)"),
	})
	if _, err := store.Pool.Exec(ctx, "create index ib_x on u (c)"); err != nil {
		t.Fatal(err)
	}
	other, valid, _ := indexValidity(t, store, "ib_x")
	if !valid {
		t.Fatal("ib_x on u is not valid")
	}
	if got := owedNames(t, store); !slices.Equal(got, []string{"public.ib_x"}) {
		t.Errorf("OwedIndexes answered %v, want [public.ib_x]", got)
	}
	if got := declaredNames(t, store); !slices.Equal(got, []string{"public.ib_x"}) {
		t.Errorf("DeclaredIndexes answered %v, want [public.ib_x]", got)
	}
	_, err := store.BuildOwedIndexes(ctx, nil, nil)
	failure := requireFailure(t, err, "public.ib_x", "public.t")
	var taken *pgmigrate.IndexNameTakenError
	if !errors.As(err, &taken) || failure.SQLState != (SQLState{}) {
		t.Errorf("the failure is %v with SQLState %+v; want pgmigrate's *IndexNameTakenError and the zero SQLState", err, failure.SQLState)
	}
	t.Logf("the failure: %v", err)
	if oid, valid, found := indexValidity(t, store, "ib_x"); !found || !valid || oid != other {
		t.Errorf("ib_x is oid %d, valid %t, found %t after the call; want the valid index %d on u as it was", oid, valid, found, other)
	}
}

// A valid index of a unique build's name that is not unique hides no owed build: the unique u_k of
// u is recorded owed, and an operator builds u_k on u by hand with no uniqueness. OwedIndexes holds
// public.u_k, and DeclaredIndexes reads its declaration, in this store and in a second one whose set
// lacks u_k's migration, since a build skips only the index pgmigrate.BuiltIndexSQL reads as built.
// The job's build meets pgmigrate's refusal of that index (*pgmigrate.IndexNameTakenError), which
// comes back as an *IndexBuildFailure with the zero SQLState, for the failed line; a later call
// whose leftAlone names u_k builds nothing, and the hand-built u_k stands as it was. Once a unique
// u_k replaces it, neither read holds it. The control is a read of validity alone, which hides the
// build.
func TestANonUniqueIndexOfAUniqueBuildsNameHidesNoOwedBuild(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	files := map[string]string{
		"0001_u.up.sql":   "create table u (k integer); insert into u select generate_series(1, 10)",
		"0002_u_k.up.sql": "-- pgmigrate:non-transactional\ncreate unique index concurrently if not exists u_k on u (k);",
	}
	store, databaseURL := owedStore(t, files)
	if _, err := store.Pool.Exec(ctx, "create index u_k on u (k)"); err != nil {
		t.Fatal(err)
	}
	hand, valid, _ := indexValidity(t, store, "u_k")
	if !valid {
		t.Fatal("the hand-built u_k is not valid")
	}
	if got := owedNames(t, store); !slices.Equal(got, []string{"public.u_k"}) {
		t.Errorf("OwedIndexes answered %v, want [public.u_k]", got)
	}
	if got := declaredNames(t, store); !slices.Equal(got, []string{"public.u_k"}) {
		t.Errorf("DeclaredIndexes answered %v, want [public.u_k]", got)
	}
	second := openSecondStore(t, databaseURL, map[string]string{"0001_u.up.sql": files["0001_u.up.sql"]})
	if got := declaredNames(t, second); !slices.Equal(got, []string{"public.u_k"}) {
		t.Errorf("a store whose set lacks u_k's migration reads the declarations %v, want [public.u_k]", got)
	}
	_, err := store.BuildOwedIndexes(ctx, nil, nil)
	failure := requireFailure(t, err, "public.u_k", "public.u")
	var taken *pgmigrate.IndexNameTakenError
	if !errors.As(err, &taken) || failure.SQLState != (SQLState{}) || !strings.Contains(err.Error(), "not UNIQUE") {
		t.Errorf("the failure is %v with SQLState %+v; want pgmigrate's *IndexNameTakenError of an index that is not unique, and the zero SQLState", err, failure.SQLState)
	}
	t.Logf("the failure: %v", err)
	if built, err := store.BuildOwedIndexes(ctx, func(index string) bool { return index == "public.u_k" }, nil); err != nil || len(built) != 0 {
		t.Errorf("the call that leaves u_k alone answered %q, %v; want nothing built", built, err)
	}
	if oid, valid, found := indexValidity(t, store, "u_k"); !found || !valid || oid != hand {
		t.Errorf("u_k is oid %d, valid %t, found %t after the calls; want the hand-built index %d as it was", oid, valid, found, hand)
	}
	if _, err := store.Pool.Exec(ctx, "drop index u_k; create unique index u_k on u (k)"); err != nil {
		t.Fatal(err)
	}
	if got := owedNames(t, store); len(got) != 0 {
		t.Errorf("with a unique u_k OwedIndexes answered %v, want none", got)
	}
	if got := declaredNames(t, second); len(got) != 0 {
		t.Errorf("with a unique u_k the second store reads the declarations %v, want none", got)
	}
}

// An owed index's age is read on the database's clock: with its version's applied_at and its
// declaration's owed_since set 7 hours before the database's now(), OwedIndexes and DeclaredIndexes
// each answer an age of at least 7 hours and less than 8. The control is an age read off the
// test process's clock against a time a host writes, which a host whose clock is off moves.
func TestTheOwedAgeIsReadOnTheDatabasesClock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := owedStore(t, map[string]string{
		"0001_things.up.sql":      thingsRows,
		"0002_things_kind.up.sql": markedSQL("things_kind", "things (kind)"),
	})
	if _, err := store.Pool.Exec(ctx, `update schema_migrations set applied_at = now() - interval '7 hours' where version = 2;
		update index_build_declarations set owed_since = now() - interval '7 hours' where version = 2`); err != nil {
		t.Fatal(err)
	}
	owed, err := store.OwedIndexes(ctx)
	if err != nil || len(owed) != 1 {
		t.Fatalf("OwedIndexes answered %+v, %v; want things_kind", owed, err)
	}
	declared, err := store.DeclaredIndexes(ctx)
	if err != nil || len(declared) != 1 {
		t.Fatalf("DeclaredIndexes answered %+v, %v; want things_kind", declared, err)
	}
	for which, age := range map[string]time.Duration{"OwedIndexes": owed[0].Age, "DeclaredIndexes": declared[0].Age} {
		if age < 7*time.Hour || age >= 8*time.Hour {
			t.Errorf("%s answers things_kind's age %v, want at least 7h and less than 8h", which, age)
		}
	}
}

// BuildOwedIndexes builds each owed index, in version order, and answers each by its schema and
// name: both are valid after it, and it logs the building line, with the index, its table and
// owed_since, and the built line, with the index, its table and took, for each. A second call,
// with nothing owed, builds nothing.
func TestBuildOwedIndexesBuildsEachOwedIndex(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault) to read the job's lines.
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := context.Background()
	store, _ := owedStore(t, map[string]string{
		"0001_things.up.sql":      thingsRows,
		"0002_things_kind.up.sql": markedSQL("things_kind", "things (kind)"),
		"0003_things_id.up.sql":   markedSQL("things_id", "things (id)"),
	})
	built, err := store.BuildOwedIndexes(ctx, nil, nil)
	if err != nil || !slices.Equal(built, []string{"public.things_kind", "public.things_id"}) {
		t.Fatalf("BuildOwedIndexes answered %q, %v; want [public.things_kind public.things_id]", built, err)
	}
	for _, index := range []string{"things_kind", "things_id"} {
		if _, valid, _ := indexValidity(t, store, index); !valid {
			t.Errorf("%s is not valid after the call", index)
		}
	}
	building, finished := loggedLines(records, owedIndexBuildingLine), loggedLines(records, owedIndexBuiltLine)
	if len(building) != 2 || len(finished) != 2 {
		t.Fatalf("the call logged %d building and %d built lines, want two each", len(building), len(finished))
	}
	for i, index := range []string{"public.things_kind", "public.things_id"} {
		for _, line := range []slog.Record{building[i], finished[i]} {
			if got := loggedAttr(t, line, "index").String(); got != index {
				t.Errorf("the line %q names the index %q, want %q", line.Message, got, index)
			}
			if got := loggedAttr(t, line, "table").String(); got != "public.things" {
				t.Errorf("the line %q names the table %q, want public.things", line.Message, got)
			}
		}
		if since := loggedAttr(t, building[i], "owed_since").Time(); since.IsZero() {
			t.Errorf("the building line of %s names no owed_since", index)
		}
		if took := loggedAttr(t, finished[i], "took").Duration(); took <= 0 {
			t.Errorf("the built line of %s names took %v, want the build's time", index, took)
		}
	}
	if built, err := store.BuildOwedIndexes(ctx, nil, nil); err != nil || len(built) != 0 {
		t.Errorf("the second call answered %q, %v; want nothing built", built, err)
	}
}

// BuildOwedIndexes builds nothing while another session holds OwedIndexLockKey: it answers
// ErrOwedIndexBuildHeld; once the key is free, the next call builds.
func TestBuildOwedIndexesBuildsNothingWhileAnotherSessionHoldsItsKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := owedStore(t, map[string]string{
		"0001_things.up.sql":      thingsRows,
		"0002_things_kind.up.sql": markedSQL("things_kind", "things (kind)"),
	})
	free := holdKey(t, store, OwedIndexLockKey, false)
	if built, err := store.BuildOwedIndexes(ctx, nil, nil); !errors.Is(err, ErrOwedIndexBuildHeld) || len(built) != 0 {
		t.Fatalf("BuildOwedIndexes beside a holder of its key answered %q, %v; want nothing built and ErrOwedIndexBuildHeld", built, err)
	}
	if _, _, found := indexValidity(t, store, "things_kind"); found {
		t.Fatal("things_kind stands, want no build started")
	}
	free()
	if built, err := store.BuildOwedIndexes(ctx, nil, nil); err != nil || !slices.Equal(built, []string{"public.things_kind"}) {
		t.Fatalf("BuildOwedIndexes once the key was free answered %q, %v; want [public.things_kind]", built, err)
	}
}

// The job waits for a migration run: while a session holds MigrationRunLockKey shared, as a run
// does, BuildOwedIndexes answers ErrIndexBuildDeferred naming that key, builds nothing, and drops
// no leftover: the INVALID t_k stands under its oid. Once the key is free, the next call drops the
// leftover and builds t_k.
func TestBuildOwedIndexesWaitsForTheRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := owedStore(t, map[string]string{
		"0001_t.up.sql":   "create table t (k integer); insert into t select generate_series(1, 10)",
		"0002_t_k.up.sql": markedSQL("t_k", "t (k)"),
	})
	leftover := leaveInvalidIndex(t, store, "t_k", "t", "k")
	free := holdKey(t, store, MigrationRunLockKey, true)
	built, err := store.BuildOwedIndexes(ctx, nil, nil)
	requireDeferred(t, built, err, "MigrationRunLockKey")
	if oid, valid, found := indexValidity(t, store, "t_k"); !found || valid || oid != leftover {
		t.Fatalf("t_k is oid %d, valid %t, found %t; want the INVALID leftover %d still standing", oid, valid, found, leftover)
	}
	free()
	if built, err := store.BuildOwedIndexes(ctx, nil, nil); err != nil || !slices.Equal(built, []string{"public.t_k"}) {
		t.Fatalf("BuildOwedIndexes once the run key was free answered %q, %v; want [public.t_k]", built, err)
	}
	if oid, valid, _ := indexValidity(t, store, "t_k"); !valid || oid == leftover {
		t.Errorf("t_k is oid %d, valid %t; want a valid index built in place of the leftover %d", oid, valid, leftover)
	}
}

// The job reads the run key again before each build: a hook after the first build
// (afterNonTransactionalStatement) takes MigrationRunLockKey shared on another session, so
// things_kind is valid, things_id is not built, and the call answers [public.things_kind] and
// ErrIndexBuildDeferred. The control is a job that reads the key once before its round.
func TestTheJobStopsBetweenBuildsWhenARunStarts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := owedStore(t, map[string]string{
		"0001_things.up.sql":      thingsRows,
		"0002_things_kind.up.sql": markedSQL("things_kind", "things (kind)"),
		"0003_things_id.up.sql":   markedSQL("things_id", "things (id)"),
	})
	run := connectForTest(t, ctx, store)
	store.afterNonTransactionalStatement = func(ctx context.Context, _ *pgx.Conn) error {
		_, err := run.Exec(ctx, "select pg_advisory_lock_shared($1)", MigrationRunLockKey)
		return err
	}
	built, err := store.BuildOwedIndexes(ctx, nil, nil)
	if !errors.Is(err, ErrIndexBuildDeferred) || !slices.Equal(built, []string{"public.things_kind"}) {
		t.Fatalf("BuildOwedIndexes answered %q, %v; want [public.things_kind] and ErrIndexBuildDeferred", built, err)
	}
	if _, valid, _ := indexValidity(t, store, "things_kind"); !valid {
		t.Error("things_kind is not valid")
	}
	if _, _, found := indexValidity(t, store, "things_id"); found {
		t.Error("things_id stands, want no build of it once the run key was held")
	}
}

// The job's reads keep to its own database: a second database on the same server whose session
// holds MigrationRunLockKey shared and whose other session builds a partial index held in its scan
// defers nothing here, and BuildOwedIndexes builds the owed t_k. The control is a read of pg_locks
// and pg_stat_progress_create_index over every database, which defers it.
func TestTheJobIgnoresARunKeyAndAPartialBuildOfAnotherDatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := owedStore(t, map[string]string{
		"0001_t.up.sql":   "create table t (k integer); insert into t select generate_series(1, 10)",
		"0002_t_k.up.sql": markedSQL("t_k", "t (k)"),
	})
	other, _ := openStepTestStore(t)
	holdKey(t, other, MigrationRunLockKey, true)
	fillScanned(t, other)
	startPartialScan(t, other, "scanned", "id")
	if built, err := store.BuildOwedIndexes(ctx, nil, nil); err != nil || !slices.Equal(built, []string{"public.t_k"}) {
		t.Fatalf("BuildOwedIndexes beside another database's run key and partial build answered %q, %v; want [public.t_k]", built, err)
	}
}

// The job defers to another session's build of a partial index of the same database, which its own
// build's last wait would wait for: S builds a partial index of scanned, held in its table scan,
// and BuildOwedIndexes answers ErrIndexBuildDeferred naming S's pid and starts no build; once S has
// ended, the next call builds t_k.
func TestBuildOwedIndexesDefersToAPartialBuildOfAnotherSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := owedStore(t, map[string]string{
		"0001_t.up.sql":   "create table t (k integer); insert into t select generate_series(1, 10)",
		"0002_t_k.up.sql": markedSQL("t_k", "t (k)"),
	})
	fillScanned(t, store)
	pid, end := startPartialScan(t, store, "scanned", "id")
	built, err := store.BuildOwedIndexes(ctx, nil, nil)
	requireDeferred(t, built, err, fmt.Sprintf("pid %d", pid))
	if _, _, found := indexValidity(t, store, "t_k"); found {
		t.Fatal("t_k stands, want no build started beside S")
	}
	end()
	if built, err := store.BuildOwedIndexes(ctx, nil, nil); err != nil || !slices.Equal(built, []string{"public.t_k"}) {
		t.Fatalf("BuildOwedIndexes once S ended answered %q, %v; want [public.t_k]", built, err)
	}
}

// The job leaves a build of its index's table alone: S builds t_k itself and waits for H's
// snapshot. BuildOwedIndexes answers ErrIndexBuildDeferred naming S's pid, S's INVALID t_k stands
// under its oid and S still runs, and once H commits S's index turns valid. The control is a job
// that drops the leftover, which ends S's build with a deadlock.
func TestTheJobLeavesABuildOfTheTableInProgressAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := owedStore(t, map[string]string{
		"0001_t.up.sql":   "create table t (k integer); insert into t select generate_series(1, 10)",
		"0002_t_k.up.sql": markedSQL("t_k", "t (k)"),
	})
	end, _ := holdSnapshot(t, store)
	s := connectForTest(t, ctx, store)
	built := startStatement(t, s, store, "create index concurrently t_k on t (k)")
	pid := waitForBuild(t, store, "t", "waiting for old snapshots")
	oid, valid, found := indexValidity(t, store, "t_k")
	if !found || valid {
		t.Fatalf("t_k found %t, valid %t while S builds it; want INVALID", found, valid)
	}
	answer, err := store.BuildOwedIndexes(ctx, nil, nil)
	requireDeferred(t, answer, err, fmt.Sprintf("pid %d", pid))
	if now, valid, found := indexValidity(t, store, "t_k"); !found || valid || now != oid {
		t.Fatalf("t_k is oid %d, valid %t, found %t after the call; want S's INVALID index %d", now, valid, found, oid)
	}
	if state := backendState(t, store, pid); state != "active" {
		t.Fatalf("S (pid %d) is %q after the call, want still active", pid, state)
	}
	if err := end(); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "S's build to end once H committed", built); err != nil {
		t.Fatalf("S's build: %v", err)
	}
	if now, valid, _ := indexValidity(t, store, "t_k"); !valid || now != oid {
		t.Errorf("t_k is oid %d, valid %t; want S's index %d valid", now, valid, oid)
	}
}

// The job drops an INVALID leftover of an owed name itself, on its own session, before it builds:
// with H holding t in share mode, the drop waits on the session whose application_name is
// IndexBuildApplication, before any build of t; once H commits, the call answers t_k built, valid
// under a new oid, and pgmigrate's own drop of a leftover logs nothing. With H holding t again over
// a new leftover and the drop's lock bound shortened to 1 s, the drop times out: the call answers
// ErrIndexBuildDeferred with the drop's *pgmigrate.LockTimeoutError, and the leftover stands
// unbuilt. The control is a job that leaves the leftover to the build's own drop
// (pgmigrate's dropOwnLeftover), which logs its line.
func TestTheJobDropsALeftoverUnderTheDropsBoundBeforeItBuilds(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault) to read pgmigrate's line.
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := context.Background()
	store, _ := owedStore(t, map[string]string{
		"0001_t.up.sql":   "create table t (k integer); insert into t select generate_series(1, 10)",
		"0002_t_k.up.sql": markedSQL("t_k", "t (k)"),
	})
	leftover := leaveInvalidIndex(t, store, "t_k", "t", "k")
	commit := lockTable(t, store, "t", "share")
	answered := startBuildOwedIndexes(ctx, store, nil, nil)
	dropping := testwait.Until(t, "the job's drop of t_k to wait for H's lock on t", func() (int32, bool) {
		var pid int32
		err := store.Pool.QueryRow(ctx, `select pid from pg_stat_activity
			where datname = current_database() and application_name = $1 and starts_with(query, 'drop index concurrently')
			  and `+lockwaittest.WaitingOn("relation"), IndexBuildApplication).Scan(&pid)
		return pid, err == nil
	})
	if builds := buildsOf(t, store, "t"); len(builds) != 0 {
		t.Errorf("while the job's drop waits, pids %v build an index of t, want none", builds)
	}
	if err := commit(); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "BuildOwedIndexes to answer once H committed", answered)
	if got.err != nil || !slices.Equal(got.built, []string{"public.t_k"}) {
		t.Fatalf("BuildOwedIndexes answered %q, %v; want [public.t_k]", got.built, got.err)
	}
	t.Logf("the job dropped the leftover on pid %d", dropping)
	if oid, valid, _ := indexValidity(t, store, "t_k"); !valid || oid == leftover {
		t.Errorf("t_k is oid %d, valid %t; want a valid index built in place of the leftover %d", oid, valid, leftover)
	}
	for _, record := range records.Records() {
		if strings.HasPrefix(record.Message, "pgmigrate: dropping an INVALID index") {
			t.Errorf("pgmigrate logged %q, want its leftover drop to find none", record.Message)
		}
	}

	if _, err := store.Pool.Exec(ctx, "drop index t_k"); err != nil {
		t.Fatal(err)
	}
	leftover = leaveInvalidIndex(t, store, "t_k", "t", "k")
	lockTable(t, store, "t", "share")
	store.owedIndexDropTimeout = time.Second
	built, err := store.BuildOwedIndexes(ctx, nil, nil)
	requireDeferred(t, built, err, "public.t_k")
	var timedOut *pgmigrate.LockTimeoutError
	if !errors.As(err, &timedOut) {
		t.Errorf("the deferral %v holds no *pgmigrate.LockTimeoutError", err)
	}
	if oid, valid, found := indexValidity(t, store, "t_k"); !found || valid || oid != leftover {
		t.Errorf("t_k is oid %d, valid %t, found %t; want the INVALID leftover %d standing", oid, valid, found, leftover)
	}
}

// A job's build runs on past its context: H holds a snapshot, so t_k's build waits in its last
// phase, and ctx ends once pg_stat_progress_create_index lists it. The call answers ctx's error, the
// same backend still builds t_k, which OwedIndexes reads as building, a second call answers
// ErrOwedIndexBuildHeld, and once H commits t_k turns valid under the oid it was built as. The
// control is a build under ExecNonTransactional, which ctx's end cancels.
func TestAJobsBuildRunsOnPastItsContext(t *testing.T) {
	t.Parallel()
	store, _ := owedStore(t, map[string]string{
		"0001_t.up.sql":   "create table t (k integer); insert into t select generate_series(1, 10)",
		"0002_t_k.up.sql": markedSQL("t_k", "t (k)"),
	})
	end, _ := holdSnapshot(t, store)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	answered := startBuildOwedIndexes(ctx, store, nil, nil)
	pid := waitForBuild(t, store, "t", "")
	cancel()
	got := testwait.Receive(t, "BuildOwedIndexes to answer once its context ended", answered)
	if !errors.Is(got.err, context.Canceled) || len(got.built) != 0 {
		t.Fatalf("BuildOwedIndexes answered %q, %v; want nothing built and the context's end", got.built, got.err)
	}
	if builds := buildsOf(t, store, "t"); !slices.Equal(builds, []int32{pid}) {
		t.Fatalf("once the call answered, pids %v build t_k; want the same backend %d", builds, pid)
	}
	owed, err := store.OwedIndexes(context.Background())
	if err != nil || len(owed) != 1 || !owed[0].Building {
		t.Errorf("OwedIndexes answered %+v, %v; want t_k building", owed, err)
	}
	if built, err := store.BuildOwedIndexes(context.Background(), nil, nil); !errors.Is(err, ErrOwedIndexBuildHeld) || len(built) != 0 {
		t.Fatalf("a second call answered %q, %v; want ErrOwedIndexBuildHeld", built, err)
	}
	oid, _, _ := indexValidity(t, store, "t_k")
	if err := end(); err != nil {
		t.Fatal(err)
	}
	awaitIndexValid(t, store, "t_k", oid, pid)
}

// The job's application_name lives on its own session alone and leaves with its connection: on a
// database whose default statement_timeout is 1 s, while the job's drop of t_k's leftover waits for
// H's lock on t and then while its build of t_k waits for H2's snapshot, the one session of the
// database that carries IndexBuildApplication is that drop's and that build's; each waits 2 s and
// succeeds, which a statement_timeout of 1 s would end. Once the call has answered, no session of
// the database carries the name and no idle connection of the store's pool does. The control is a
// job that sets the name on a pooled connection it gives back.
func TestTheJobsApplicationNameLeavesWithItsConnection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	files := map[string]string{
		"0001_t.up.sql":   "create table t (k integer); insert into t select generate_series(1, 10)",
		"0002_t_k.up.sql": markedSQL("t_k", "t (k)"),
	}
	first, databaseURL := owedStore(t, files)
	leaveInvalidIndex(t, first, "t_k", "t", "k")
	var database string
	if err := first.Pool.QueryRow(ctx, "select current_database()").Scan(&database); err != nil {
		t.Fatal(err)
	}
	if _, err := first.Pool.Exec(ctx, "alter database "+pgx.Identifier{database}.Sanitize()+" set statement_timeout = '1s'"); err != nil {
		t.Fatal(err)
	}
	store := openSecondStore(t, databaseURL, files)
	var timeout string
	if err := store.Pool.QueryRow(ctx, "show statement_timeout").Scan(&timeout); err != nil || timeout != "1s" {
		t.Fatalf("the store's sessions read statement_timeout %q, %v; want the database's 1s", timeout, err)
	}
	commitLock := lockTable(t, store, "t", "share")
	endSnapshot, _ := holdSnapshot(t, store)
	answered := startBuildOwedIndexes(ctx, store, nil, nil)
	dropping := testwait.Until(t, "the job's drop of t_k to wait for H's lock on t", func() (int32, bool) {
		var pid int32
		err := store.Pool.QueryRow(ctx, `select pid from pg_stat_activity
			where datname = current_database() and application_name = $1 and starts_with(query, 'drop index concurrently')
			  and `+lockwaittest.WaitingOn("relation"), IndexBuildApplication).Scan(&pid)
		return pid, err == nil
	})
	if sessions := jobSessions(t, store); !slices.Equal(sessions, []int32{dropping}) {
		t.Errorf("during the drop the sessions carrying %s are %v, want the drop's alone, %d", IndexBuildApplication, sessions, dropping)
	}
	committed := make(chan error, 1)
	commitTimer := time.AfterFunc(2*time.Second, func() { committed <- commitLock() })
	defer commitTimer.Stop()
	building := waitForBuild(t, store, "t", "waiting for old snapshots")
	if building != dropping {
		t.Errorf("pid %d builds t_k, want the job's session %d that dropped its leftover", building, dropping)
	}
	if sessions := jobSessions(t, store); !slices.Equal(sessions, []int32{building}) {
		t.Errorf("during the build the sessions carrying %s are %v, want the build's alone, %d", IndexBuildApplication, sessions, building)
	}
	ended := make(chan error, 1)
	endTimer := time.AfterFunc(2*time.Second, func() { ended <- endSnapshot() })
	defer endTimer.Stop()
	got := testwait.Receive(t, "BuildOwedIndexes to answer once H2 committed", answered)
	if got.err != nil || !slices.Equal(got.built, []string{"public.t_k"}) {
		t.Fatalf("BuildOwedIndexes answered %q, %v; want [public.t_k]", got.built, got.err)
	}
	for what, ch := range map[string]chan error{"H's commit": committed, "H2's commit": ended} {
		if err := testwait.Receive(t, what, ch); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	testwait.Until(t, "no session of the database to carry "+IndexBuildApplication, func() (struct{}, bool) {
		return struct{}{}, len(jobSessions(t, store)) == 0
	})
	for _, idle := range store.Pool.pool.AcquireAllIdle(ctx) {
		var application string
		err := idle.Conn().QueryRow(ctx, "select current_setting('application_name')").Scan(&application)
		idle.Release()
		if err != nil || application == IndexBuildApplication {
			t.Errorf("an idle connection of the store's pool reads application_name %q, %v", application, err)
		}
	}
}

// A unique build over two rows that share its key fails for good and drops its INVALID index: the
// call answers an *IndexBuildFailure of public.u_k with SQLSTATE 23505, and no INVALID u_k stands.
// With a writer holding u until the job's build waits for it, and another session taking
// MigrationRunLockKey shared then and holding it past the call, the failure's drop still runs at
// once. With another session's partial build of u started from afterOwedBuildFailure and held in
// its scan, the INVALID u_k stands past the call, and past a later call whose leftAlone names it,
// which answers ErrIndexBuildDeferred; once that build has ended, a call whose leftAlone names u_k
// drops it while MigrationRunLockKey is held, builds nothing and answers nil. The controls: a job
// that leaves the drop to a later round leaves u_k after the first call; one whose drop waits for
// the run key leaves it after the last.
func TestAUniqueBuildOverSharedKeysFailsForGoodAndDropsItsIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := owedStore(t, map[string]string{
		"0001_u.up.sql":   "create table u (k integer); insert into u select generate_series(1, 4000); insert into u values (1)",
		"0002_u_k.up.sql": "-- pgmigrate:non-transactional\ncreate unique index concurrently if not exists u_k on u (k);",
	})
	_, err := store.BuildOwedIndexes(ctx, nil, nil)
	failure := requireFailure(t, err, "public.u_k", "public.u")
	if !failure.SQLState.Is(pgerrcode.UniqueViolation) {
		t.Errorf("the failure's SQLState is %+v, want 23505", failure.SQLState)
	}
	t.Logf("the failure: %v", err)
	if _, _, found := indexValidity(t, store, "u_k"); found {
		t.Fatal("an INVALID u_k stands once the failed call answered, want it dropped at once")
	}

	commitWriter := lockTable(t, store, "u", "row exclusive")
	answered := startBuildOwedIndexes(ctx, store, nil, nil)
	waitForBuild(t, store, "u", "waiting for writers before build")
	free := holdKey(t, store, MigrationRunLockKey, true)
	if err := commitWriter(); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "the build to fail once the writer committed", answered)
	requireFailure(t, got.err, "public.u_k", "public.u")
	if _, _, found := indexValidity(t, store, "u_k"); found {
		t.Fatal("an INVALID u_k stands once the call answered with the run key held, want it dropped at once")
	}
	free()

	var endScan func()
	store.afterOwedBuildFailure = func(context.Context, string) {
		_, endScan = startPartialScan(t, store, "u", "k")
	}
	_, err = store.BuildOwedIndexes(ctx, nil, nil)
	store.afterOwedBuildFailure = nil
	requireFailure(t, err, "public.u_k", "public.u")
	oid, valid, found := indexValidity(t, store, "u_k")
	if !found || valid {
		t.Fatalf("u_k found %t, valid %t once the failed call answered beside a build of u; want its INVALID index standing", found, valid)
	}
	leftAlone := func(index string) bool { return index == "public.u_k" }
	built, err := store.BuildOwedIndexes(ctx, leftAlone, nil)
	requireDeferred(t, built, err, "public.u")
	if now, _, found := indexValidity(t, store, "u_k"); !found || now != oid {
		t.Fatalf("u_k is oid %d, found %t after the call left alone; want the INVALID index %d standing", now, found, oid)
	}
	endScan()
	free = holdKey(t, store, MigrationRunLockKey, true)
	defer free()
	if built, err := store.BuildOwedIndexes(ctx, leftAlone, nil); err != nil || len(built) != 0 {
		t.Fatalf("the call left alone once the build of u ended answered %q, %v; want nothing built and nil", built, err)
	}
	if _, _, found := indexValidity(t, store, "u_k"); found {
		t.Error("u_k stands after the call left alone, want its INVALID index dropped")
	}
}

// Each permanent failure comes back as an *IndexBuildFailure of its index and table: class 22 (a
// cast of the text x to integer), class 42 (a column the table lacks), class 54 (a btree key over
// 9,600 bytes of md5 text), 0A000 (a hash index with included columns), a table of the index's name
// and an INVALID index of the name on another table (each *pgmigrate.IndexNameTakenError, with the
// zero SQLState). Each call's leftAlone names the indexes that failed before, so each call meets
// the next; the last builds nothing, and no INVALID index of any of their names stands on its
// table, while the INVALID p_other on other_dup still stands. The control is a job that tries a
// failed index again, which meets p22 at every call.
func TestEachPermanentFailureIsTold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := owedStore(t, map[string]string{
		"0001_tables.up.sql": `create table t22 (c text); insert into t22 values ('x');
			create table t42 (c text); insert into t42 values ('x');
			create table t54 (c text); insert into t54 select string_agg(md5(i::text), '') from generate_series(1, 300) i;
			create table t0a (c integer, d integer); insert into t0a values (1, 1);
			create table taken (c integer); insert into taken values (1);
			create table p_taken (x integer);
			create table other (c integer); insert into other values (1);
			create table other_dup (c integer); insert into other_dup values (1), (1)`,
		"0002_p22.up.sql":     markedSQL("p22", "t22 ((c::int))"),
		"0003_p42.up.sql":     markedSQL("p42", "t42 (nosuch)"),
		"0004_p54.up.sql":     markedSQL("p54", "t54 (c)"),
		"0005_p0a.up.sql":     markedSQL("p0a", "t0a using hash (c) include (d)"),
		"0006_p_taken.up.sql": markedSQL("p_taken", "taken (c)"),
		"0007_p_other.up.sql": markedSQL("p_other", "other (c)"),
	})
	if _, err := store.Pool.Exec(ctx, "create unique index concurrently p_other on other_dup (c)"); !ReadSQLState(err).Is(pgerrcode.UniqueViolation) {
		t.Fatalf("the unique build of p_other on other_dup answered %v, want SQLSTATE 23505", err)
	}
	notTaken := func(s SQLState) bool { return s == (SQLState{}) }
	rows := []struct {
		index, table string
		class        func(SQLState) bool
		taken        bool
	}{
		{"p22", "t22", SQLState.DataException, false},
		{"p42", "t42", SQLState.SyntaxErrorOrAccessRuleViolation, false},
		{"p54", "t54", SQLState.ProgramLimitExceeded, false},
		{"p0a", "t0a", func(s SQLState) bool { return s.Is(pgerrcode.FeatureNotSupported) }, false},
		{"p_taken", "taken", notTaken, true},
		{"p_other", "other", notTaken, true},
	}
	var failed []string
	leftAlone := func(index string) bool { return slices.Contains(failed, index) }
	for _, row := range rows {
		_, err := store.BuildOwedIndexes(ctx, leftAlone, nil)
		failure := requireFailure(t, err, "public."+row.index, "public."+row.table)
		if !row.class(failure.SQLState) {
			t.Errorf("the failure of %s has the SQLState %+v, of another class", row.index, failure.SQLState)
		}
		var taken *pgmigrate.IndexNameTakenError
		if errors.As(err, &taken) != row.taken {
			t.Errorf("the failure of %s is %v; want an *IndexNameTakenError %t", row.index, err, row.taken)
		}
		t.Logf("%s: %v", row.index, err)
		failed = append(failed, "public."+row.index)
	}
	if built, err := store.BuildOwedIndexes(ctx, leftAlone, nil); err != nil || len(built) != 0 {
		t.Fatalf("the call that leaves every failed index alone answered %q, %v; want nothing built", built, err)
	}
	for _, row := range rows {
		if invalidOn(t, store, row.index, row.table) {
			t.Errorf("an INVALID %s stands on %s", row.index, row.table)
		}
	}
	if !invalidOn(t, store, "p_other", "other_dup") {
		t.Error("the INVALID p_other on other_dup is gone, want it left as it was")
	}
}

// A lock timeout is no permanent failure: with the build's lock bound shortened to 1 s and H
// holding a in share mode, errors.As finds an *OwedIndexRetry of public.a_k, with the build's
// *pgmigrate.LockTimeoutError in it, and no *IndexBuildFailure.
func TestARetryableOwedBuildFailureIsNotPermanent(t *testing.T) {
	t.Parallel()
	store, _ := owedStore(t, map[string]string{
		"0001_a.up.sql":   "create table a (k integer); insert into a select generate_series(1, 10)",
		"0002_a_k.up.sql": markedSQL("a_k", "a (k)"),
	})
	store.owedIndexBuildTimeout = time.Second
	lockTable(t, store, "a", "share")
	_, err := store.BuildOwedIndexes(context.Background(), nil, nil)
	var retry *OwedIndexRetry
	var failure *IndexBuildFailure
	var timedOut *pgmigrate.LockTimeoutError
	if !errors.As(err, &retry) || retry.Index != "public.a_k" || errors.As(err, &failure) || !errors.As(err, &timedOut) {
		t.Fatalf("BuildOwedIndexes behind H answered %v; want an *OwedIndexRetry of public.a_k holding a lock timeout, and no *IndexBuildFailure", err)
	}
	t.Logf("the retry: %v", err)
}

// The builds a step's budget records as owed are the job's: the run of
// TestTheStepsSmallBuildsShareOneBudget records t1_k, t2_k and t3_k owed while H stays open, the
// first cancelled at the budget's end; once H has committed, BuildOwedIndexes drops t1_k's leftover
// and builds all three, in version order.
func TestTheStepsOwedBuildsAreBuiltOnceTheTransactionEnds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := openStepTestStore(t)
	store.budget = 3 * time.Second
	tables := fstest.MapFS{"migrations/0001_tables.up.sql": {Data: []byte("create table t1 (k integer); create table t2 (k integer); create table t3 (k integer)")}}
	if err := store.migrate(ctx, tables); err != nil {
		t.Fatalf("migrate through 0001: %v", err)
	}
	set := fstest.MapFS{
		"migrations/0001_tables.up.sql": tables["migrations/0001_tables.up.sql"],
		"migrations/0002_t1_k.up.sql":   {Data: markedBuildText("t1_k", "t1 (k)")},
		"migrations/0003_t2_k.up.sql":   {Data: markedBuildText("t2_k", "t2 (k)")},
		"migrations/0004_t3_k.up.sql":   {Data: markedBuildText("t3_k", "t3 (k)")},
	}
	end, _ := holdSnapshot(t, store)
	bounded, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if err := store.migrate(bounded, set); err != nil {
		t.Fatalf("migrate three small builds under one budget of 3s = %v, want nil", err)
	}
	for _, index := range []string{"t1_k", "t2_k", "t3_k"} {
		if _, valid, _ := indexValidity(t, store, index); valid {
			t.Fatalf("%s is valid after the run, want it owed", index)
		}
	}
	if err := end(); err != nil {
		t.Fatal(err)
	}
	loaded, err := pgmigrate.LoadBuilt(set, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	store.migrations = loaded
	built, err := store.BuildOwedIndexes(ctx, nil, nil)
	if err != nil || !slices.Equal(built, []string{"public.t1_k", "public.t2_k", "public.t3_k"}) {
		t.Fatalf("BuildOwedIndexes once H committed answered %q, %v; want all three", built, err)
	}
	for _, index := range []string{"t1_k", "t2_k", "t3_k"} {
		if _, valid, _ := indexValidity(t, store, index); !valid {
			t.Errorf("%s is not valid after the job's call", index)
		}
	}
}

// A superseded migration is recorded without running, and the later marked build that carries its
// index is the job's: with 0003 (a plain build of things_note, which the guard refuses under
// WithLargeTableBytes(1)) superseded by 0004 (the marked build of the same index), MigrateThrough(3)
// records 0003 with no index after it, Migrate records 0004 and owes things_note, and
// BuildOwedIndexes then builds things_note, valid. The control is the same run with an empty
// superseded list, which the guard refuses with nothing applied.
func TestASupersededMigrationIsRecordedWithoutRunning(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := openStepTestStore(t, WithLargeTableBytes(1))
	store.migrations = loadSet(t, map[string]string{
		"0001_things.up.sql":      "create table things (id integer not null, note text, n integer)",
		"0002_rows.up.sql":        "insert into things (id, note, n) select g, 'note ' || g, g from generate_series(1, 20) g",
		"0003_things_note.up.sql": "create index things_note on things (note) where note is not null",
		"0004_marked.up.sql":      "-- pgmigrate:non-transactional\ncreate index concurrently if not exists things_note on things (note) where note is not null",
	})
	if err := store.MigrateThrough(ctx, 2); err != nil {
		t.Fatalf("migrate through 0002: %v", err)
	}
	store.superseded = []SupersededMigration{}
	var refused *LargeTableRefusal
	if err := store.Migrate(ctx); !errors.As(err, &refused) {
		t.Fatalf("Migrate with no superseded entry answered %v, want the guard's *LargeTableRefusal", err)
	}
	if got := recordedVersions(t, store); !slices.Equal(got, []int{1, 2}) {
		t.Fatalf("the refused run left schema_migrations at %v, want [1 2]", got)
	}
	store.superseded = []SupersededMigration{{Version: 3, By: 4}}
	if err := store.MigrateThrough(ctx, 3); err != nil {
		t.Fatalf("MigrateThrough(3) with 0003 superseded: %v", err)
	}
	if got := recordedVersions(t, store); !slices.Equal(got, []int{1, 2, 3}) {
		t.Errorf("schema_migrations records %v, want [1 2 3]", got)
	}
	if _, _, found := indexValidity(t, store, "things_note"); found {
		t.Fatal("things_note stands after 0003 alone, which was to run nothing")
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("Migrate through 0004: %v", err)
	}
	if got := recordedVersions(t, store); !slices.Equal(got, []int{1, 2, 3, 4}) {
		t.Errorf("schema_migrations records %v, want [1 2 3 4]", got)
	}
	if built, err := store.BuildOwedIndexes(ctx, nil, nil); err != nil || !slices.Equal(built, []string{"public.things_note"}) {
		t.Fatalf("BuildOwedIndexes answered %q, %v; want [public.things_note]", built, err)
	}
	if _, valid, _ := indexValidity(t, store, "things_note"); !valid {
		t.Error("things_note is not valid after the job's build")
	}
}
