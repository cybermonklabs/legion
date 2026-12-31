package store

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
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
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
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

// c-index-declarations part (4), in the store. A database migrated from empty with no transaction
// held open and the size bound at its default declares each marked build its set owes and none it
// retires, on two databases. One migrates through the whole embedded set, as a new deployment
// does: its newest baseline covers the builds of issues_in_flight and graph_tuples_current_in, which
// it gets inside the baseline, so index_build_declarations holds a row for neither. The other
// migrates through the set's files without its baselines, so every marked build is built in the
// step: index_build_declarations holds graph_tuples_current_in's row and none for issues_in_flight
// or issues_rank_order, the two retired indexes that run as a marked build from empty there. Neither
// holds a row for the other three that RetiredIndexes lists with the migration that drops each. The
// control is a step that inserts a row for each marked build, which leaves the rows of those two on
// the second; it cannot fail on the first, whose baseline builds both outside the step.
func TestAMigrationFromEmptyDeclaresNoIndexItsSetRetires(t *testing.T) {
	t.Parallel()
	retired := []string{"embeddings_window_embedded", "embeddings_window_unembedded", "issues_in_flight", "issues_rank_order", "delivery_run_jobs_failed"}
	held := func(t *testing.T, store *Store) map[string]declaration {
		t.Helper()
		rows := map[string]declaration{}
		for _, row := range declarations(t, store) {
			rows[row.Index] = row
		}
		for _, index := range retired {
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

func openWithSearchPath(t *testing.T, database *Store, path string) *Store {
	t.Helper()
	parsed, err := url.Parse(database.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("parse the test database's URL: %v", err)
	}
	store, err := Open(context.Background(), testdb.DatabaseURL(*parsed, strings.TrimPrefix(parsed.Path, "/"), "search_path="+url.PathEscape(path)))
	if err != nil {
		t.Fatalf("open a store whose connections name search_path %s: %v", path, err)
	}
	t.Cleanup(store.Pool.Close)
	return withTestDeadline(t, store)
}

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

func fillScanned(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.Pool.Exec(context.Background(), "create table scanned (id integer); insert into scanned select generate_series(1, 60000)"); err != nil {
		t.Fatalf("make scanned: %v", err)
	}
}

func startPartialScan(t *testing.T, store *Store, table, column string) (pid uint32, end func()) {
	t.Helper()
	ctx := context.Background()
	if _, err := store.Pool.Exec(ctx, `create or replace function ib_sleep_row(i integer) returns boolean
		language plpgsql immutable as $$ begin perform pg_sleep(0.005); return true; end $$`); err != nil {
		t.Fatalf("make ib_sleep_row: %v", err)
	}
	conn := connectForTest(t, ctx, store)
	if _, err := conn.Exec(ctx, "set statement_timeout = 0"); err != nil {
		t.Fatalf("lift the role's statement_timeout from the partial build of %s: %v", table, err)
	}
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
