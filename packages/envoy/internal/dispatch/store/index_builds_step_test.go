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

	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	builtInTheStep  = "dispatch: built an index in the step"
	owedByItsSize   = "dispatch: recorded an index build on a large table as owed; the background job builds it"
	owedByTheBudget = "dispatch: the step's index build budget is spent; recorded the index build as owed"
	owedByALeftover = "dispatch: recorded an index build as owed: an invalid index of its name stands; the background job drops it and builds it"
)

func markedBuildText(index, on string) []byte {
	return []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists " + index + " on " + on + ";")
}

func openStepTestStore(t *testing.T, opts ...OpenOption) (*Store, string) {
	t.Helper()
	admin := adminDatabaseURL(t)
	databaseURL := testdb.DatabaseOn(t, admin.String(), "", "dispatch_test")
	store, err := Open(context.Background(), databaseURL, opts...)
	if err != nil {
		t.Fatalf("open the test's database: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the test store's pool to come back, so the pool closes", store.Pool.Close)
	})
	return withTestDeadline(t, store), databaseURL
}

func holdSnapshot(t *testing.T, store *Store) (end func() error, pid uint32) {
	t.Helper()
	ctx := context.Background()
	holder := connectForTest(t, ctx, store)
	tx, err := holder.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatalf("begin the snapshot holder's transaction: %v", err)
	}
	if _, err := tx.Exec(ctx, "select 1"); err != nil {
		t.Fatalf("take the snapshot holder's snapshot: %v", err)
	}
	var once sync.Once
	var committed error
	end = func() error {
		once.Do(func() { committed = tx.Commit(context.Background()) })
		return committed
	}
	t.Cleanup(func() { _ = end() })
	return end, holder.PgConn().PID()
}

func connectWithTheJobsKey(t *testing.T, store *Store, application string) *pgx.Conn {
	t.Helper()
	config := store.Pool.Config().ConnConfig.Copy()
	config.RuntimeParams["application_name"] = application
	conn, err := pgx.ConnectConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("connect as %s: %v", application, err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	if _, err := conn.Exec(context.Background(), "select pg_advisory_lock($1)", OwedIndexLockKey); err != nil {
		t.Fatalf("take the owed index build's key on the session of %s: %v", application, err)
	}
	return conn
}

func startStatement(t *testing.T, conn *pgx.Conn, store *Store, sql string) <-chan error {
	t.Helper()
	pid := conn.PgConn().PID()
	done := make(chan error, 1)
	returned := make(chan struct{})
	go func() {
		_, err := conn.Exec(context.Background(), sql)
		done <- err
		close(returned)
	}()
	t.Cleanup(func() {
		select {
		case <-returned:
			return
		default:
		}
		if _, err := store.Pool.Exec(context.Background(), "select pg_cancel_backend($1)", pid); err != nil {
			t.Errorf("cancel the statement of pid %d: %v", pid, err)
		}
		testwait.Receive(t, fmt.Sprintf("the cancelled statement of pid %d to return", pid), returned)
	})
	return done
}

type declaration struct {
	Version          int64
	Schema           string
	Table            string
	Index            string
	OwedSinceApplied bool
}

func declarations(t *testing.T, store *Store) []declaration {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), `select d.version, d.schema, d.table_name, d.index_name,
			coalesce(d.owed_since = (select m.applied_at from schema_migrations m where m.version = d.version), false)
		from index_build_declarations d order by d.index_name`)
	if err != nil {
		t.Fatalf("read index_build_declarations: %v", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[declaration])
	if err != nil {
		t.Fatalf("read index_build_declarations: %v", err)
	}
	return found
}

func stepLine(t *testing.T, record slog.Record, migration, index, table string) {
	t.Helper()
	if got := loggedAttr(t, record, "migration").String(); !strings.HasPrefix(got, migration) {
		t.Errorf("the line %q names the migration %q; want %s", record.Message, got, migration)
	}
	if got := loggedAttr(t, record, "index").String(); got != index {
		t.Errorf("the line %q names the index %q; want %q", record.Message, got, index)
	}
	if got := loggedAttr(t, record, "table").String(); got != table {
		t.Errorf("the line %q names the table %q; want %q", record.Message, got, table)
	}
}

// A marked build of a table above the store's bound is recorded as owed and not built: Migrate
// returns within 2 s though H, a transaction that holds a snapshot older than the run, would hold
// a concurrent build of things for as long as it stays open; the version is recorded with no valid
// index of its name; the step logs one line naming the index and its table, with the table's size
// and the bound; and index_build_declarations holds the build's row, owed since its version's
// applied_at. The database's schema_migrations stood before the run without
// index_build_declarations, as an earlier runner left it, and the run's preparation creates that
// table too. The control is the runner before the size split, which builds things_kind and waits
// for H until the test's bound ends the run.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the step's line, and it holds Migrate to 2 s of wall time.
func TestTheStepRecordsAMarkedBuildOnALargeTableWithoutBuildingIt(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := context.Background()
	store, _ := openStepTestStore(t, WithLargeTableBytes(1))
	set := fstest.MapFS{
		"migrations/0001_things.up.sql":      {Data: []byte("create table things (id integer, kind text); insert into things select i, 'kind ' || i % 7 from generate_series(1, 100) i")},
		"migrations/0002_things_kind.up.sql": {Data: markedBuildText("things_kind", "things (kind)")},
	}
	if err := store.migrate(ctx, fstest.MapFS{"migrations/0001_things.up.sql": set["migrations/0001_things.up.sql"]}); err != nil {
		t.Fatalf("migrate through 0001: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, "drop table if exists index_build_declarations"); err != nil {
		t.Fatalf("leave schema_migrations as an earlier runner left it: %v", err)
	}
	holdSnapshot(t, store)
	bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	started := time.Now()
	err := store.migrate(bounded, set)
	took := time.Since(started)
	if err != nil {
		t.Fatalf("migrate the large table's marked build = %v after %v, want nil", err, took)
	}
	if took >= 2*time.Second {
		t.Errorf("migrate of the large table's marked build returned after %v, want within 2s: it waited for the build", took)
	}
	if got := recordedVersions(t, store); !slices.Equal(got, []int{1, 2}) {
		t.Errorf("schema_migrations records %v, want [1 2]", got)
	}
	if oid, valid, found := indexValidity(t, store, "things_kind"); found && valid {
		t.Errorf("things_kind is a valid index (oid %d) after the run, want none: the step built it", oid)
	}
	lines := loggedLines(records, owedByItsSize)
	if len(lines) != 1 {
		t.Fatalf("the run logged %d lines reading %q, want one", len(lines), owedByItsSize)
	}
	stepLine(t, lines[0], "0002_things_kind", "public.things_kind", "public.things")
	if got := loggedAttr(t, lines[0], "table_bytes").Int64(); got <= 1 {
		t.Errorf("the line names table_bytes %d, want things' size, above the bound of 1", got)
	}
	if got := loggedAttr(t, lines[0], "limit_bytes").Int64(); got != 1 {
		t.Errorf("the line names limit_bytes %d, want the store's bound, 1", got)
	}
	want := []declaration{{Version: 2, Schema: "public", Table: "things", Index: "things_kind", OwedSinceApplied: true}}
	if got := declarations(t, store); !slices.Equal(got, want) {
		t.Errorf("index_build_declarations holds %+v, want %+v", got, want)
	}
}

// A marked build of a table at or below the default bound is built in the step, and the step logs
// its built line, naming the index, its table and the time it took. Its row is declared too. The
// control is the runner before the change, which builds the index and logs no line.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the step's line.
func TestTheStepBuildsAMarkedBuildOnASmallTable(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := context.Background()
	store, _ := openStepTestStore(t)
	set := fstest.MapFS{
		"migrations/0001_things.up.sql":      thingsBase["migrations/0001_things.up.sql"],
		"migrations/0002_things_kind.up.sql": {Data: markedBuildText("things_kind", "things (kind)")},
	}
	if err := store.migrate(ctx, set); err != nil {
		t.Fatalf("migrate the small table's marked build: %v", err)
	}
	if _, valid, found := indexValidity(t, store, "things_kind"); !found || !valid {
		t.Errorf("things_kind found %t, valid %t after the run; want a valid index", found, valid)
	}
	lines := loggedLines(records, builtInTheStep)
	if len(lines) != 1 {
		t.Fatalf("the run logged %d lines reading %q, want one", len(lines), builtInTheStep)
	}
	stepLine(t, lines[0], "0002_things_kind", "public.things_kind", "public.things")
	if took := loggedAttr(t, lines[0], "took").Duration(); took <= 0 {
		t.Errorf("the built line names took %v, want the build's time", took)
	}
	want := []declaration{{Version: 2, Schema: "public", Table: "things", Index: "things_kind", OwedSinceApplied: true}}
	if got := declarations(t, store); !slices.Equal(got, want) {
		t.Errorf("index_build_declarations holds %+v, want %+v", got, want)
	}
}

// A run's statement that waits for a relation lock the background job's build holds cancels that
// build: S, a session of the job's application_name that holds OwedIndexLockKey, as the job's
// session does, builds an index of t and waits for H's snapshot, holding SHARE UPDATE EXCLUSIVE on
// t, and the run's alter table t add column d int waits for it at its first lock. The run's lock
// watch gives way to S (pgmigrate.Locking.GiveWayTo and GiveWayKey, IndexBuildApplication and
// OwedIndexLockKey on the run's Locking), so Migrate returns nil within 5 s and S's statement
// fails with 57014. The control is a run whose Locking gives way to nobody, whose first lock times
// out at each attempt behind S until the test's bound ends the run.
//
//nolint:paralleltest // it holds Migrate to 5 s of wall time.
func TestAJobsBuildGivesWayToTheStepThatAltersItsTable(t *testing.T) {
	ctx := context.Background()
	store, _ := openStepTestStore(t)
	tables := fstest.MapFS{"migrations/0001_t.up.sql": {Data: []byte("create table t (id integer)")}}
	if err := store.migrate(ctx, tables); err != nil {
		t.Fatalf("migrate through 0001: %v", err)
	}
	holdSnapshot(t, store)
	job := connectWithTheJobsKey(t, store, IndexBuildApplication)
	built := startStatement(t, job, store, "create index concurrently t_job on t (id)")
	waitForInvalidIndex(t, store, "t_job")
	set := fstest.MapFS{
		"migrations/0001_t.up.sql": tables["migrations/0001_t.up.sql"],
		"migrations/0002_d.up.sql": {Data: []byte("alter table t add column d int")},
	}
	bounded, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	started := time.Now()
	err := store.migrate(bounded, set)
	took := time.Since(started)
	if err != nil {
		t.Fatalf("migrate of the alter behind S = %v after %v, want nil", err, took)
	}
	if took >= 5*time.Second {
		t.Errorf("migrate of the alter behind S returned after %v, want within 5s", took)
	}
	if err := testwait.Receive(t, "S's build to end", built); !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Errorf("S's build returned %v, want SQLSTATE 57014: the run's watch cancels it", err)
	}
}

// A migration's lock taken with NOWAIT outside the statements the lock watch reads gives way to
// the background job too: S, a session that holds OwedIndexLockKey, builds an index of
// document_blocks behind H's snapshot, holding SHARE UPDATE EXCLUSIVE on it, while the pending
// document block position migration, which locks document_blocks with NOWAIT before its statements
// (pgmigrate.Locking.LockTableGivingWay), adds a column to it. Where S carries the job's
// application_name, the run cancels S at the refused lock (pgmigrate.Locking.GiveWayOn) and
// applies the migration on its next attempt, within 5 s, and S's build fails with 57014. The
// control is the same build, holding the key too, in a session of another application_name, which
// the run does not cancel: each attempt's lock is refused until the test's bound ends the run, and
// S still builds.
//
//nolint:paralleltest // it holds Migrate to 5 s of wall time.
func TestAJobsBuildGivesWayToAMigrationsNowaitLock(t *testing.T) {
	for _, row := range giveWayRows {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			store, _ := openStepTestStore(t)
			tables := fstest.MapFS{"migrations/0001_document_blocks.up.sql": {Data: []byte("create table document_blocks (id integer)")}}
			if err := store.migrate(ctx, tables); err != nil {
				t.Fatalf("migrate through 0001: %v", err)
			}
			built := startBuildBehindSnapshot(t, store, row.application, "document_blocks_job", "document_blocks (id)")
			set := fstest.MapFS{
				"migrations/0001_document_blocks.up.sql":       tables["migrations/0001_document_blocks.up.sql"],
				"migrations/" + documentBlockPositionMigration: {Data: []byte("alter table document_blocks add column p int")},
			}
			bounded, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
			started := time.Now()
			err := store.migrate(bounded, set)
			took := time.Since(started)
			checkGaveWay(t, row, "migrate of the position migration", err, took, built)
			if row.givesWay && took >= 5*time.Second {
				t.Errorf("migrate of the position migration beside S returned after %v, want within 5s", took)
			}
		})
	}
}

type giveWayRow struct {
	name, application string
	givesWay          bool
}

var giveWayRows = []giveWayRow{
	{name: "a build of the job's application gives way", application: IndexBuildApplication, givesWay: true},
	{name: "control: a build of another application keeps the table", application: "dispatch-test-other"},
}

// startBuildBehindSnapshot holds H's snapshot and has S, a session of application that holds
// OwedIndexLockKey, build index on on behind it: once the index stands INVALID, S holds SHARE
// UPDATE EXCLUSIVE on its table until H lets the snapshot go. It answers the end of S's statement.
func startBuildBehindSnapshot(t *testing.T, store *Store, application, index, on string) <-chan error {
	t.Helper()
	holdSnapshot(t, store)
	builder := connectWithTheJobsKey(t, store, application)
	built := startStatement(t, builder, store, "create index concurrently "+index+" on "+on)
	waitForInvalidIndex(t, store, index)
	return built
}

// checkGaveWay checks what of the run, which took took, answered beside S's build: where S is the
// job's, nil, and S's build ends with 57014; else an error, and S still builds.
func checkGaveWay(t *testing.T, row giveWayRow, what string, err error, took time.Duration, built <-chan error) {
	t.Helper()
	if !row.givesWay {
		if err == nil {
			t.Fatalf("%s beside a build of %s = nil after %v, want its bound to end it", what, row.application, took)
		}
		select {
		case buildErr := <-built:
			t.Errorf("the build of %s ended with %v during %s, want it still building", row.application, buildErr, what)
		default:
		}
		return
	}
	if err != nil {
		t.Fatalf("%s beside S = %v after %v, want nil", what, err, took)
	}
	if err := testwait.Receive(t, "S's build to end", built); !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Errorf("S's build returned %v, want SQLSTATE 57014: %s gives way to it at its refused lock", err, what)
	}
}

func versionBefore(t *testing.T, version int) int {
	t.Helper()
	embedded, err := embeddedMigrations()
	if err != nil {
		t.Fatalf("the embedded set: %v", err)
	}
	before := 0
	for _, migration := range embedded {
		if migration.Version < version {
			before = migration.Version
		}
	}
	return before
}

// The embeddings window's two marked builds are built in the step whatever embeddings' size while
// the transactional drops of their indexes, 20261124011837 and 20261124011838, are pending, since
// those drops name each index with no if exists: an empty database migrated to the version before
// 20261118011208, embeddings filled past a bound the test sets above every other table's size,
// and MigrateThrough(20261124011838) returns nil, with one built line for each of the two. The
// control is a runner with no such exception, which records both as owed by their size, so the
// drop of 20261124011837 fails on an index that does not exist.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the step's lines.
func TestTheEmbeddingsWindowIndexesBuildInTheStepWhileTheirDropsArePending(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := context.Background()
	store := openMigratedTestStore(t, versionBefore(t, 20261118011208))
	var largest int64
	if err := store.Pool.QueryRow(ctx, `select coalesce(max(pg_total_relation_size(c.oid)), 0) from pg_class c
		join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind in ('r', 'p') and c.relname <> 'embeddings'`).Scan(&largest); err != nil {
		t.Fatalf("read the largest table's size: %v", err)
	}
	store.largeTableBytes = 2*largest + 1<<20
	for batch := 0; ; batch++ {
		var bytes int64
		if err := store.Pool.QueryRow(ctx, "select pg_total_relation_size('embeddings')").Scan(&bytes); err != nil {
			t.Fatalf("read embeddings' size: %v", err)
		}
		if bytes > store.largeTableBytes {
			break
		}
		if _, err := store.Pool.Exec(ctx, `insert into embeddings (kind, id, text_snapshot, content_hash)
			select 'issue', 'IB-' || $1::int || '-' || i, repeat('window text ', 20), 'h' || i from generate_series(1, 5000) i`, batch); err != nil {
			t.Fatalf("fill embeddings: %v", err)
		}
	}
	if err := store.MigrateThrough(ctx, 20261124011838); err != nil {
		t.Fatalf("MigrateThrough(20261124011838) over a large embeddings = %v, want nil", err)
	}
	built := loggedLines(records, builtInTheStep)
	for _, prefix := range []string{"20261118011208_", "20261118011258_"} {
		count := 0
		for _, record := range built {
			if strings.HasPrefix(loggedAttr(t, record, "migration").String(), prefix) {
				count++
			}
		}
		if count != 1 {
			t.Errorf("the run logged %d built lines for %s, want one", count, prefix)
		}
	}
}

// The owable indexes leave out what retirement names and nothing else: the embedded set's hold
// graph_tuples_current_in, with its table, version and migration, and none of RetiredIndexes; a
// store that retires graph_tuples_current_in (WithRetiredIndexes) and adds a marked build of the
// retired embeddings_cosine owes neither. A set whose later migration drops a marked build's index
// through if exists, without retiring it, still owes it, since the store reads no later
// migration's SQL. The control is a rule that also leaves out a build a later migration drops,
// which fails that last case.
func TestTheOwableIndexesLeaveOutTheRetiredAlone(t *testing.T) {
	t.Parallel()
	names := func(t *testing.T, store *Store) []string {
		t.Helper()
		owable, err := store.OwableIndexes()
		if err != nil {
			t.Fatalf("OwableIndexes: %v", err)
		}
		var names []string
		for _, index := range owable {
			names = append(names, index.Schema+"."+index.Index)
		}
		return names
	}
	embedded := names(t, &Store{})
	if !slices.Contains(embedded, "public.graph_tuples_current_in") {
		t.Errorf("the embedded set's owable indexes %v do not hold public.graph_tuples_current_in", embedded)
	}
	for _, retired := range RetiredIndexes() {
		if slices.Contains(embedded, retired) {
			t.Errorf("the embedded set's owable indexes hold %s, which RetiredIndexes retires", retired)
		}
	}
	var graph OwableIndex
	owable, err := (&Store{}).OwableIndexes()
	if err != nil {
		t.Fatal(err)
	}
	for _, index := range owable {
		if index.Index == "graph_tuples_current_in" {
			graph = index
		}
	}
	if graph.Table != "graph_tuples" || graph.Version != 20261220000107 || !strings.HasPrefix(graph.Migration, "20261220000107_") || graph.Unique {
		t.Errorf("graph_tuples_current_in reads as %+v, want its table graph_tuples, its version 20261220000107 and its migration's name, not unique", graph)
	}

	listed, _ := openStepTestStore(t,
		WithExtraMigrations(fstest.MapFS{"29991231000003_retired_cosine.up.sql": {Data: markedBuildText("embeddings_cosine", "embeddings using hnsw (embedding vector_cosine_ops) where embedding is not null")}}),
		WithRetiredIndexes("public.graph_tuples.graph_tuples_current_in"))
	held := names(t, listed)
	for _, left := range []string{"public.graph_tuples_current_in", "public.embeddings_cosine"} {
		if slices.Contains(held, left) {
			t.Errorf("the owable indexes of a store that retires embeddings_cosine and graph_tuples_current_in hold %s", left)
		}
	}
	if len(held) != len(embedded)-1 {
		t.Errorf("that store owes %d indexes, want the embedded set's %d less graph_tuples_current_in", len(held), len(embedded))
	}
	set, err := extendedMigrations(fstest.MapFS{
		"29991231000004_spelled.up.sql": {Data: markedBuildText("ib_spelled", "issues (title)")},
		"29991231000005_drop.up.sql":    {Data: []byte("drop index if exists ib_spelled")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if held := names(t, &Store{storeSettings: storeSettings{migrations: set}}); !slices.Contains(held, "public.ib_spelled") {
		t.Errorf("the owable indexes of a set that drops ib_spelled later without retiring it do not hold public.ib_spelled")
	}
}

// c-index-declarations part (4), in the store. A database migrated from empty with no transaction
// held open and the size bound at its default declares each marked build its set owes and none it
// retires, on two databases. One migrates through the whole embedded set, as a new deployment
// does: its newest baseline covers the builds of issues_in_flight and graph_tuples_current_in, which
// it gets inside the baseline, so index_build_declarations holds a row for neither. The other
// migrates through the set's files without its baselines, so every marked build is built in the
// step: index_build_declarations holds graph_tuples_current_in's row and none for issues_in_flight,
// the one retired index that runs as a marked build from empty there. Neither holds a row for the
// other three that RetiredIndexes lists with the migration that drops each. The control is a step
// that inserts a row for each marked build, which leaves issues_in_flight's row on the second; it
// cannot fail on the first, whose baseline builds issues_in_flight outside the step.
func TestAMigrationFromEmptyDeclaresNoIndexItsSetRetires(t *testing.T) {
	t.Parallel()
	dropped := []string{"embeddings_window_embedded", "embeddings_window_unembedded", "issues_in_flight", "delivery_run_jobs_failed"}
	held := func(t *testing.T, store *Store) map[string]declaration {
		t.Helper()
		rows := map[string]declaration{}
		for _, row := range declarations(t, store) {
			rows[row.Index] = row
		}
		for _, index := range dropped {
			if row, ok := rows[index]; ok {
				t.Errorf("index_build_declarations holds %+v, whose index RetiredIndexes retires", row)
			}
		}
		return rows
	}
	t.Run("through the baseline", func(t *testing.T) {
		t.Parallel()
		store := openEmptyTestStore(t)
		if err := store.Migrate(context.Background()); err != nil {
			t.Fatalf("migrate the embedded set from empty: %v", err)
		}
		if row, ok := held(t, store)["graph_tuples_current_in"]; ok {
			t.Errorf("index_build_declarations holds %+v, whose build the baseline covers", row)
		}
	})
	t.Run("file by file", func(t *testing.T) {
		t.Parallel()
		const declared = 20261220000107
		set, err := embeddedMigrations()
		if err != nil {
			t.Fatal(err)
		}
		through, droppedBy := declared, map[string]string{}
		for _, index := range retiredIndexes {
			if index.droppedBy == "" {
				continue
			}
			at := slices.IndexFunc(set, func(m pgmigrate.Migration) bool { return m.Name == index.droppedBy+".up.sql" })
			if at < 0 {
				t.Fatalf("%s is retired as dropped by %s, which the embedded set does not hold", index.name, index.droppedBy)
			}
			through, droppedBy[index.qualified(index.name)] = max(through, set[at].Version), index.droppedBy
		}
		store := openEmptyTestStore(t)
		if err := store.migrateThrough(context.Background(), pgmigrate.WithoutBaselines(migrationFiles, "migrations"), through); err != nil {
			t.Fatalf("migrate the embedded set's files from empty through %d, file by file: %v", through, err)
		}
		for index, migration := range droppedBy {
			var stands bool
			if err := store.Pool.QueryRow(context.Background(), "select to_regclass($1) is not null", index).Scan(&stands); err != nil {
				t.Fatalf("look for %s: %v", index, err)
			}
			if stands {
				t.Errorf("%s stands after the files through %d, want it dropped by %s", index, through, migration)
			}
		}
		if row, ok := held(t, store)["graph_tuples_current_in"]; !ok || row.Version != declared || row.Schema != "public" || row.Table != "graph_tuples" || !row.OwedSinceApplied {
			t.Errorf("index_build_declarations holds %+v for graph_tuples_current_in (%t), want its version, schema, table, owed since its version's applied_at", row, ok)
		}
	})
}

// A version another process records between the run's recheck and the step's record is judged by
// the identity it records, as the runner judges a version recorded before its recheck
// (pgmigrate.RecheckRecorded): right after the step's build of things_kind
// (afterNonTransactionalStatement) another session records version 2 with an applied_at of its
// own. Recorded under things_kind's own identity, as on the first roll onto this build, where a
// process of the build before it records a marked build it built once it serves, it is taken as
// recorded: Migrate answers nil. Recorded under another name or another checksum, it is refused as
// the runner refuses it: Migrate answers a *pgmigrate.Refusal of version 2 after "apply migration 2:
// check migration:". In each, schema_migrations holds versions 1 and 2, version 2 as the other
// session wrote it, no declaration is written, and things_kind is valid. The controls: a step that
// fails on any unique violation of its record, whose Migrate answers SQLSTATE 23505 for its own
// identity; a step that takes every such violation as recorded, whose Migrate answers nil for the
// other two.
func TestAVersionAnotherProcessRecordsBeforeTheStepsRecordIsJudgedByItsIdentity(t *testing.T) {
	t.Parallel()
	set := fstest.MapFS{
		"migrations/0001_things.up.sql":      thingsBase["migrations/0001_things.up.sql"],
		"migrations/0002_things_kind.up.sql": {Data: markedBuildText("things_kind", "things (kind)")},
	}
	migrations, err := pgmigrate.LoadBuilt(set, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	own := migrations[1].RecordedIdentity()
	for _, row := range []struct {
		name     string
		recorded pgmigrate.Identity
		taken    bool
	}{
		{"its own identity", own, true},
		{"another name", pgmigrate.Identity{Name: "0002_other_kind.up.sql", Checksum: own.Checksum}, false},
		{"another checksum", pgmigrate.Identity{Name: own.Name, Checksum: strings.Repeat("0", 64)}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			store, _ := openStepTestStore(t)
			otherAppliedAt := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
			builds := 0
			store.afterNonTransactionalStatement = func(context.Context, *pgx.Conn) error {
				builds++
				_, err := store.Pool.Exec(ctx, "insert into schema_migrations (version, applied_at, name, checksum, applied_checksum) values (2, $1, $2, $3, $4)",
					otherAppliedAt, row.recorded.Name, row.recorded.Checksum, migrations[1].AppliedChecksum())
				return err
			}
			err := store.migrate(ctx, set)
			var refusal *pgmigrate.Refusal
			switch {
			case row.taken && err != nil:
				t.Fatalf("migrate with version 2 recorded under its own identity by another session before the step's record = %v, want nil", err)
			case !row.taken && (!errors.As(err, &refusal) || refusal.Recorded.Version != 2 || !strings.Contains(err.Error(), "apply migration 2: check migration:")):
				t.Fatalf("migrate with version 2 recorded as %s by another session before the step's record = %v; want the runner's refusal of version 2", row.recorded, err)
			}
			t.Logf("migrate answered %v", err)
			if builds != 1 {
				t.Fatalf("the step's build ran %d statements, want things_kind's alone", builds)
			}
			if got := recordedVersions(t, store); !slices.Equal(got, []int{1, 2}) {
				t.Errorf("schema_migrations records %v, want [1 2]", got)
			}
			var appliedAt time.Time
			var recorded pgmigrate.Identity
			if err := store.Pool.QueryRow(ctx, "select applied_at, name, checksum from schema_migrations where version = 2").Scan(&appliedAt, &recorded.Name, &recorded.Checksum); err != nil ||
				!appliedAt.Equal(otherAppliedAt) || recorded != row.recorded {
				t.Errorf("version 2 was applied at %v as %s (%v), want the other session's %v as %s", appliedAt, recorded, err, otherAppliedAt, row.recorded)
			}
			if got := declarations(t, store); len(got) != 0 {
				t.Errorf("index_build_declarations holds %+v, want none", got)
			}
			if _, valid, found := indexValidity(t, store, "things_kind"); !found || !valid {
				t.Errorf("things_kind found %t, valid %t; want the step's valid index", found, valid)
			}
		})
	}
}

// The step names a marked build's table as its statement does, through the session's search_path:
// with search_path public,ib_other and t only in ib_other, the statement's unqualified t is
// ib_other.t, while the owed set names public.t. Migrate refuses the migration, naming both, with
// its version not recorded and no t_k built. The control is a step that reads public.t's size,
// none, and builds t_k on ib_other.t.
func TestTheStepRefusesABuildWhoseTableResolvesOutsideItsSchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, _ := openStepTestStore(t)
	if _, err := database.Pool.Exec(ctx, "create schema ib_other; create table ib_other.t (k integer)"); err != nil {
		t.Fatal(err)
	}
	store := openWithSearchPath(t, database, "public,ib_other")
	err := store.migrate(ctx, fstest.MapFS{"migrations/0001_t_k.up.sql": {Data: markedBuildText("t_k", "t (k)")}})
	if err == nil || !strings.Contains(err.Error(), "ib_other.t") || !strings.Contains(err.Error(), "public.t") {
		t.Fatalf("migrate of a marked build of t, which the session resolves to ib_other.t = %v; want the refusal naming ib_other.t and public.t", err)
	}
	t.Logf("the refusal: %v", err)
	if got := recordedVersions(t, store); len(got) != 0 {
		t.Errorf("schema_migrations records %v, want none", got)
	}
	if oid, _, found := indexValidity(t, store, "t_k"); found {
		t.Errorf("t_k stands (oid %d), want no build", oid)
	}
}
