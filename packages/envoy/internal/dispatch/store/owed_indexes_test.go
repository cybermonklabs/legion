//go:build testhooks

package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/envoy/poolguard"
)

const thingsRows = "create table things (id integer, kind text); insert into things select i, 'kind ' || i % 7 from generate_series(1, 100) i"

func markedSQL(index, on string) string { return string(markedBuildText(index, on)) }

func migrationFS(files map[string]string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for name, text := range files {
		fsys["migrations/"+name] = &fstest.MapFile{Data: []byte(text)}
	}
	return fsys
}

func loadSet(t *testing.T, files map[string]string) []pgmigrate.Migration {
	t.Helper()
	set, err := pgmigrate.LoadBuilt(migrationFS(files), "migrations")
	if err != nil {
		t.Fatalf("load the test's set: %v", err)
	}
	return set
}

func owedStore(t *testing.T, files map[string]string, opts ...OpenOption) (*Store, string) {
	t.Helper()
	store, databaseURL := openStepTestStore(t, append([]OpenOption{WithLargeTableBytes(1)}, opts...)...)
	store.migrations = loadSet(t, files)
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate the test's set: %v", err)
	}
	return store, databaseURL
}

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
	return withTestDeadline(t, store)
}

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

func invalidOn(t *testing.T, store *Store, name, table string) bool {
	t.Helper()
	var invalid bool
	if err := store.Pool.QueryRow(context.Background(), `select exists (select from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = to_regclass($1) and c.relname = $2 and not i.indisvalid)`, table, name).Scan(&invalid); err != nil {
		t.Fatalf("read whether an INVALID %s stands on %s: %v", name, table, err)
	}
	return invalid
}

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

type buildAnswer struct {
	built []IndexName
	err   error
}

func startBuildOwedIndexes(ctx context.Context, store *Store, leftAlone func(IndexName) bool, last []IndexName) <-chan buildAnswer {
	answered := make(chan buildAnswer, 1)
	go func() {
		built, err := store.BuildOwedIndexes(ctx, leftAlone, last)
		answered <- buildAnswer{built, err}
	}()
	return answered
}

func queueTheJobsBuild(t *testing.T, ctx context.Context, database *Store) (commit func() error, answered <-chan buildAnswer) {
	t.Helper()
	set, err := extendedMigrations(fstest.MapFS{
		"29991231000010_ib_t.up.sql":   {Data: []byte("create table ib_t (k integer); insert into ib_t select generate_series(1, 100)")},
		"29991231000011_ib_t_k.up.sql": {Data: markedBuildText("ib_t_k", "ib_t (k)")},
	})
	if err != nil {
		t.Fatal(err)
	}
	database.migrations = set
	database.markedBuildBytes = func(context.Context, pgmigrate.Querier, string) (int64, error) { return math.MaxInt64, nil }
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate the extra set, recording ib_t_k owed: %v", err)
	}
	commit = lockTable(t, database, "ib_t", "share update exclusive")
	answered = startBuildOwedIndexes(ctx, database, nil, nil)
	testwait.UntilBeforeAnswer(t, "the job's build of ib_t_k to queue behind H", "BuildOwedIndexes", answered, func() (struct{}, bool) {
		var queued bool
		err := database.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity a
			where a.datname = current_database() and a.application_name = $1 and a.`+lockwaittest.WaitingOn("relation")+`)`,
			IndexBuildApplication).Scan(&queued)
		return struct{}{}, err == nil && queued
	})
	return commit, answered
}

func requireTheJobBuilt(t *testing.T, commit func() error, answered <-chan buildAnswer) {
	t.Helper()
	if err := commit(); err != nil {
		t.Fatalf("commit H: %v", err)
	}
	if got := testwait.Receive(t, "the job's build of ib_t_k", answered); got.err != nil || !slices.Contains(got.built, IndexName{Schema: "public", Index: "ib_t_k"}) {
		t.Fatalf("the job answered %v, %v; want public.ib_t_k built", got.built, got.err)
	}
}

func publicIndexes(names ...string) []IndexName {
	indexes := make([]IndexName, len(names))
	for i, name := range names {
		indexes[i] = IndexName{Schema: "public", Index: name}
	}
	return indexes
}

func requireDeferred(t *testing.T, built []IndexName, err error, why string) {
	t.Helper()
	if !errors.Is(err, ErrIndexBuildDeferred) || !strings.Contains(err.Error(), why) || len(built) != 0 {
		t.Fatalf("BuildOwedIndexes answered %q, %v; want nothing built and ErrIndexBuildDeferred naming %q", built, err, why)
	}
	t.Logf("the deferral: %v", err)
}

func requireFailure(t *testing.T, err error, index IndexName, table string) *IndexBuildFailure {
	t.Helper()
	var failure *IndexBuildFailure
	if !errors.As(err, &failure) || failure.Index != index || failure.Table != table {
		t.Fatalf("BuildOwedIndexes answered %v; want an *IndexBuildFailure of %s on %s", err, index, table)
	}
	return failure
}

// A marked build's declaration outlives the build that wrote it: the first store's step records
// things_kind as owed and declares it, and builds small_k in the step and declares it too, but
// declares no row for listed_k, which it retires (WithRetiredIndexes). A second store on the same
// database whose set lacks things_kind's migration reads its declaration (DeclaredIndexes) and does
// not owe it (OwedIndexes), and its job builds nothing. Once the first store's job has built
// things_kind, neither store reads a declaration, and both rows stay; a hand drop of things_kind
// makes the second read it again. A drop of the table small keeps small_k's row, which the next read
// answers as not built, since only retirement takes a row away; a third store that retires
// things_kind and small_k reads neither, its read leaves both rows, and its RetireIndexes deletes
// both. A database migrated from empty through the embedded set reads no declaration. The controls:
// a read of the store's own owed set alone reads nothing in the second store; a table of owed
// builds alone, its row deleted once the index is valid, reads nothing after the hand drop; a read
// that deletes a row once its table is gone loses small_k's.
func TestTheDeclarationsOutliveTheBuildThatWroteThem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	files := map[string]string{
		"0001_tables.up.sql":      thingsRows + "; create table small (k integer); create table listed (k integer)",
		"0002_things_kind.up.sql": markedSQL("things_kind", "things (kind)"),
		"0003_small_k.up.sql":     markedSQL("small_k", "small (k)"),
		"0004_listed_k.up.sql":    markedSQL("listed_k", "listed (k)"),
	}
	first, databaseURL := owedStore(t, files, WithRetiredIndexes("public.listed.listed_k"))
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
	if built, err := first.BuildOwedIndexes(ctx, nil, nil); err != nil || !slices.Equal(built, publicIndexes("things_kind")) {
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
	if got := declaredNames(t, second); !slices.Equal(got, []string{"public.things_kind", "public.small_k"}) {
		t.Errorf("after the drop of small the second store reads %v, want [public.things_kind public.small_k]", got)
	}
	if got := declarations(t, first); !slices.Equal(got, want) {
		t.Errorf("once a read followed the drop of small, index_build_declarations holds %+v, want both rows still %+v", got, want)
	}
	third := openSecondStore(t, databaseURL, without, WithRetiredIndexes("public.things.things_kind", "public.small.small_k"))
	if got := declaredNames(t, third); len(got) != 0 {
		t.Errorf("a store that retires things_kind and small_k reads %v, want none", got)
	}
	if got := declarations(t, first); !slices.Equal(got, want) {
		t.Errorf("once that store read the declarations, index_build_declarations holds %+v, want both rows still %+v", got, want)
	}
	if dropped, err := third.RetireIndexes(ctx); err != nil || len(dropped) != 0 {
		t.Fatalf("that store's RetireIndexes answered %q, %v; want nothing dropped, since neither index stands", dropped, err)
	}
	if got := declarations(t, first); len(got) != 0 {
		t.Errorf("once that store retired them, index_build_declarations holds %+v, want none", got)
	}
	if got := declaredNames(t, openTestStore(t)); len(got) != 0 {
		t.Errorf("a database migrated from empty through the embedded set reads the declarations %v, want none", got)
	}
}

// DeclaredIndexes reads no declaration where public.index_build_declarations does not stand, as on
// a database that a build before the table's migrated, and creates nothing: things_kind is recorded
// owed and declared, its row is copied to ib_shadow.index_build_declarations, and public's table is
// dropped. The store, and a store whose search_path names ib_shadow first, each answer no row and
// no error, and public.index_build_declarations still does not stand. The controls: a read with no
// look for the table answers SQLSTATE 42P01; a look that resolves the table's name through the
// search_path finds ib_shadow's and then fails the same way.
func TestDeclaredIndexesReadsNoneWhereItsTableDoesNotStand(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, _ := owedStore(t, map[string]string{
		"0001_things.up.sql":      thingsRows,
		"0002_things_kind.up.sql": markedSQL("things_kind", "things (kind)"),
	})
	if got := declaredNames(t, database); !slices.Equal(got, []string{"public.things_kind"}) {
		t.Fatalf("DeclaredIndexes answered %v before the drop, want [public.things_kind]", got)
	}
	if _, err := database.Pool.Exec(ctx, `create schema ib_shadow;
		create table ib_shadow.index_build_declarations (like public.index_build_declarations including all);
		insert into ib_shadow.index_build_declarations select * from public.index_build_declarations;
		drop table public.index_build_declarations`); err != nil {
		t.Fatal(err)
	}
	shadowed := openWithSearchPath(t, database, "ib_shadow,public")
	shadowed.migrations = database.migrations
	for which, store := range map[string]*Store{"the store": database, "a store whose search_path names ib_shadow first": shadowed} {
		if declared, err := store.DeclaredIndexes(ctx); err != nil || len(declared) != 0 {
			t.Errorf("with public.index_build_declarations dropped, %s's DeclaredIndexes answered %+v, %v; want no row and no error", which, declared, err)
		}
	}
	var stands bool
	if err := database.Pool.QueryRow(ctx, "select to_regclass('public.index_build_declarations') is not null").Scan(&stands); err != nil {
		t.Fatal(err)
	}
	if stands {
		t.Error("public.index_build_declarations stands after the reads, want none created")
	}
}

// OwedIndexes answers no row and no error on a database that no build has migrated, as a server that
// waits for the migrate step reads it: public.schema_migrations is dropped under a store that owes
// things_kind. The control: a read with no look for the table answers SQLSTATE 42P01.
func TestOwedIndexesReadsNoneOnADatabaseThatWasNeverMigrated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, _ := owedStore(t, map[string]string{
		"0001_things.up.sql":      thingsRows,
		"0002_things_kind.up.sql": markedSQL("things_kind", "things (kind)"),
	})
	if owed, err := database.OwedIndexes(ctx); err != nil || len(owed) != 1 {
		t.Fatalf("OwedIndexes answered %+v, %v before the drop, want things_kind alone", owed, err)
	}
	if _, err := database.Pool.Exec(ctx, "drop table public.schema_migrations"); err != nil {
		t.Fatal(err)
	}
	if owed, err := database.OwedIndexes(ctx); err != nil || len(owed) != 0 {
		t.Errorf("with no public.schema_migrations, OwedIndexes answered %+v, %v; want no row and no error", owed, err)
	}
}

// The owed set's read on a connection that its caller holds takes no other one of the pool, as the
// meaning graph pass reads it between two builds: a pass that waited for a second connection while
// it holds one could wait for good. The control is OwedIndexes under the same context, which reads
// through the pool and is refused.
func TestTheOwedReadOnAHeldConnectionTakesNoOther(t *testing.T) {
	t.Parallel()
	database, _ := owedStore(t, map[string]string{
		"0001_things.up.sql":      thingsRows,
		"0002_things_kind.up.sql": markedSQL("things_kind", "things (kind)"),
	})
	conn, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	ctx, release := poolguard.HoldsConnection(t.Context())
	defer release()
	owed, err := database.owedIndexesOn(ctx, conn.Conn())
	if err != nil || len(owed) != 1 || owed[0].Index != "things_kind" {
		t.Errorf("on the held connection the read answered %+v, %v; want things_kind alone", owed, err)
	}
	if owed, err := database.OwedIndexes(ctx); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Errorf("through the pool the read answered %+v, %v; want %v", owed, err, poolguard.ErrNestedAcquire)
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

// Only retirement takes an index out of the owed set. A marked build whose index a later migration
// drops, marked (b1) or transactional (b2), whose table a later migration drops (b3), whose column
// it drops (b6) or whose table it renames (b7) stays owed and declared; one the store retires (b5)
// is neither owable nor declared; one whose index is valid (b4) is declared and not owed. The job
// builds b1 and b2 again, and fails b3 and b7 with SQLSTATE 42P01 and b6 with 42703, one
// *IndexBuildFailure a call, each left alone by the next call as a process's job leaves it; then a
// call builds nothing. The controls: an owed set that leaves out what a later migration drops, or
// filters on whether a table stands, loses b1, b2, b3 or b7.
func TestOnlyRetirementTakesAnIndexOutOfTheOwedSet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var tables []string
	for i := 1; i <= 7; i++ {
		tables = append(tables, fmt.Sprintf("create table t%d (k integer, n integer); insert into t%d select g, g from generate_series(1, 10) g", i, i))
	}
	store, _ := owedStore(t, map[string]string{
		"0001_tables.up.sql":  strings.Join(tables, "; "),
		"0002_b1.up.sql":      markedSQL("b1", "t1 (k)"),
		"0003_b2.up.sql":      markedSQL("b2", "t2 (k)"),
		"0004_b3.up.sql":      markedSQL("b3", "t3 (k)"),
		"0005_b4.up.sql":      markedSQL("b4", "t4 (k)"),
		"0006_b5.up.sql":      markedSQL("b5", "t5 (k)"),
		"0007_b6.up.sql":      markedSQL("b6", "t6 (k)"),
		"0008_b7.up.sql":      markedSQL("b7", "t7 (k)"),
		"0009_drop_b1.up.sql": "-- pgmigrate:non-transactional\ndrop index concurrently if exists b1;",
		"0010_drop_b2.up.sql": "drop index if exists b2",
		"0011_drop_t3.up.sql": "drop table t3",
		"0012_drop_k6.up.sql": "alter table t6 drop column k",
		"0013_move_t7.up.sql": "alter table t7 rename to t7_moved",
	}, WithRetiredIndexes("public.t5.b5"))
	if _, err := store.Pool.Exec(ctx, "create index b4 on t4 (k)"); err != nil {
		t.Fatal(err)
	}
	owable, err := store.OwableIndexes()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, index := range owable {
		names = append(names, index.Name().String())
	}
	if want := []string{"public.b1", "public.b2", "public.b3", "public.b4", "public.b6", "public.b7"}; !slices.Equal(names, want) {
		t.Errorf("OwableIndexes holds %v, want %v", names, want)
	}
	owed := []string{"public.b1", "public.b2", "public.b3", "public.b6", "public.b7"}
	if got := owedNames(t, store); !slices.Equal(got, owed) {
		t.Errorf("OwedIndexes answered %v, want %v", got, owed)
	}
	if got := declaredNames(t, store); !slices.Equal(got, owed) {
		t.Errorf("DeclaredIndexes answered %v, want %v", got, owed)
	}
	var declared []string
	for _, row := range declarations(t, store) {
		declared = append(declared, row.Index)
	}
	slices.Sort(declared)
	if want := []string{"b1", "b2", "b3", "b4", "b6", "b7"}; !slices.Equal(declared, want) {
		t.Errorf("index_build_declarations holds %v, want %v", declared, want)
	}
	failed := map[IndexName]SQLState{}
	var built []IndexName
	for range len(owed) + 1 {
		got, err := store.BuildOwedIndexes(ctx, func(index IndexName) bool { _, ok := failed[index]; return ok }, nil)
		built = append(built, got...)
		var failure *IndexBuildFailure
		if errors.As(err, &failure) {
			failed[failure.Index] = failure.SQLState
			continue
		}
		if err != nil {
			t.Fatalf("BuildOwedIndexes answered %q, %v", got, err)
		}
		if len(got) == 0 {
			break
		}
	}
	if want := publicIndexes("b1", "b2"); !slices.Equal(built, want) {
		t.Errorf("the job built %v, want %v", built, want)
	}
	if b3, b6, b7 := failed[IndexName{"public", "b3"}], failed[IndexName{"public", "b6"}], failed[IndexName{"public", "b7"}]; len(failed) != 3 ||
		!b3.Is(pgerrcode.UndefinedTable) || !b6.Is(pgerrcode.UndefinedColumn) || !b7.Is(pgerrcode.UndefinedTable) {
		t.Errorf("the job's failures were %v, want b3 and b7 with SQLSTATE 42P01 and b6 with 42703", failed)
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
	failure := requireFailure(t, err, IndexName{"public", "ib_x"}, "public.t")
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
	if declared, err := second.DeclaredIndexes(ctx); err != nil || len(declared) != 1 || !declared[0].Unique || declared[0].Table != "u" || declared[0].Migration != "" {
		t.Errorf("the second store's DeclaredIndexes answered %+v, %v; want u_k of u alone, a unique build, with no migration", declared, err)
	}
	_, err := store.BuildOwedIndexes(ctx, nil, nil)
	failure := requireFailure(t, err, IndexName{"public", "u_k"}, "public.u")
	var taken *pgmigrate.IndexNameTakenError
	if !errors.As(err, &taken) || failure.SQLState != (SQLState{}) || !strings.Contains(err.Error(), "not UNIQUE") {
		t.Errorf("the failure is %v with SQLState %+v; want pgmigrate's *IndexNameTakenError of an index that is not unique, and the zero SQLState", err, failure.SQLState)
	}
	t.Logf("the failure: %v", err)
	if built, err := store.BuildOwedIndexes(ctx, func(index IndexName) bool { return index == IndexName{"public", "u_k"} }, nil); err != nil || len(built) != 0 {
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

// The declaration of a retired index is read by no one and goes at its retirement: beside
// things_kind's row, index_build_declarations holds a row of public.issues_in_flight, which
// RetiredIndexes retires, and one of ib_other.issues_in_flight, which nothing retires, both of
// absent indexes on absent tables, owed for 30 days. DeclaredIndexes answers things_kind and
// ib_other.issues_in_flight, and the read leaves every row; RetireIndexes drops nothing and deletes
// public.issues_in_flight's row alone. The controls: a read that does not leave out a retired
// index answers public.issues_in_flight; a retirement that deletes no row leaves it.
func TestTheDeclarationOfARetiredIndexIsReadByNoOneAndGoesAtItsRetirement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := owedStore(t, map[string]string{
		"0001_things.up.sql":      thingsRows,
		"0002_things_kind.up.sql": markedSQL("things_kind", "things (kind)"),
	})
	if !IndexRetired("public.issues_in_flight") {
		t.Fatal("RetiredIndexes does not retire public.issues_in_flight, which this test's row needs")
	}
	if _, err := store.Pool.Exec(ctx, `insert into index_build_declarations (version, schema, table_name, index_name, unique_build, owed_since)
		values (20261206010103, 'public', 'issues', 'issues_in_flight', false, now() - interval '30 days'),
			(20261206010103, 'ib_other', 'issues', 'issues_in_flight', false, now() - interval '30 days')`); err != nil {
		t.Fatal(err)
	}
	rows := func() []string {
		t.Helper()
		var names []string
		for _, row := range declarations(t, store) {
			names = append(names, row.Schema+"."+row.Index)
		}
		slices.Sort(names)
		return names
	}
	if got, want := declaredNames(t, store), []string{"public.things_kind", "ib_other.issues_in_flight"}; !slices.Equal(got, want) {
		t.Errorf("DeclaredIndexes answered %v, want %v", got, want)
	}
	if got, want := rows(), []string{"ib_other.issues_in_flight", "public.issues_in_flight", "public.things_kind"}; !slices.Equal(got, want) {
		t.Errorf("after the read index_build_declarations holds %v, want %v: a read deletes nothing", got, want)
	}
	if dropped, err := store.RetireIndexes(ctx); err != nil || len(dropped) != 0 {
		t.Fatalf("RetireIndexes answered %q, %v; want nothing dropped, since no retired index stands", dropped, err)
	}
	if got, want := rows(), []string{"ib_other.issues_in_flight", "public.things_kind"}; !slices.Equal(got, want) {
		t.Errorf("after RetireIndexes index_build_declarations holds %v, want %v", got, want)
	}
}

// A meaning vector index build defers to the job while the job holds OwedIndexLockKey, as a search
// build does: the job's statement of a plain index, ib_t_k, queues behind H's SHARE UPDATE
// EXCLUSIVE on ib_t, holding its snapshot with no progress row, and with LABL's partition awaiting
// its graph, BuildMeaningVectorIndexes answers ErrIndexBuildDeferred naming OwedIndexLockKey and
// builds nothing; once H commits and the job has built ib_t_k, the next pass builds LABL's graph.
// The control is a pass that reads no owed key: its last wait waits for the queued statement's
// snapshot until its 2 s lock bound ends it with a LockTimeoutError.
func TestAMeaningVectorIndexBuildDefersToTheJobsQueuedBuild(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := openLabelTestStore(t)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`); err != nil {
		t.Fatal(err)
	}
	commit, answered := queueTheJobsBuild(t, ctx, db)
	built, err := db.onBounds(clock.Real(), 2*time.Second, time.Minute).BuildMeaningVectorIndexes(ctx, GraphBuildBudget{})
	if !errors.Is(err, ErrIndexBuildDeferred) || !strings.Contains(err.Error(), "OwedIndexLockKey") || len(built) != 0 {
		t.Fatalf("the pass beside the queued job answered %v, %v; want nothing built and ErrIndexBuildDeferred naming OwedIndexLockKey", built, err)
	}
	var exists bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('meaning_vectors_p_labl_issue_hnsw') is not null`).Scan(&exists); err != nil || exists {
		t.Fatalf("LABL's graph stands %t (%v) after the deferred pass, want no build started", exists, err)
	}
	requireTheJobBuilt(t, commit, answered)
	if built, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); err != nil || !slices.Contains(built, "meaning_vectors_p_labl_issue_hnsw") {
		t.Fatalf("the pass once the job ended built %v (%v), want LABL's graph", built, err)
	}
}
