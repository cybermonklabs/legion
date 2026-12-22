package storetest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// openSetEnv is the variable a row sets on a copy of this test binary it starts, so that the copy's
// Open makes, finds and sweeps templates of the row's own and never a real one: a JSON object
// {"prefix": …, "buildClass": …, "holdClass": …, "digest": …, "gate": …} (rowOpenSet), which
// TestMain puts in place of Open's scheme, digest and migrate (openSet) before Main. It is read
// here and by no other TestMain.
const openSetEnv = "STORETEST_OPEN_SET"

func TestMain(m *testing.M) {
	if raw := os.Getenv(openSetEnv); raw != "" {
		if err := useRowOpenSet(raw); err != nil {
			fmt.Fprintf(os.Stderr, "storetest: %s: %v\n", openSetEnv, err)
			os.Exit(2)
		}
	}
	if os.Getenv(eagerBuiltChildEnv) != "" {
		os.Exit(RunEagerBuilt(func() int {
			eagerBuildsBeforeRun = eagerBuilds.Load()
			eagerDoneBeforeRun = eagerBuildsDone.Load()
			return testwait.Run(m)
		}, eagerBuilt))
	}
	os.Exit(Main(m))
}

// eagerBuiltChildEnv makes TestMain run RunEagerBuilt of eagerBuilt in place of Main, in a copy of
// this test binary that TestRunEagerBuiltMakesItsTemplateBeforeTheTests starts.
const eagerBuiltChildEnv = "STORETEST_EAGER_BUILT_CHILD"

// eagerBuilds counts the calls of eagerBuilt's Build, and eagerBuildsDone counts those whose SQL
// completed successfully. TestMain samples both as RunEagerBuilt calls run, before m.Run.
var (
	eagerBuilds          atomic.Int64
	eagerBuildsBeforeRun int64
	eagerBuildsDone      atomic.Int64
	eagerDoneBeforeRun   int64
)

// eagerBuilt is the Built a copy's TestMain names to RunEagerBuilt: a copy of the row set's
// template (Open's in the copy) whose Build writes one row into storetest_row_set.
var eagerBuilt = Built{Key: "storetest eager Built", Build: func(ctx context.Context, databaseURL string) error {
	eagerBuilds.Add(1)
	if err := execOnBuild(ctx, databaseURL, "insert into storetest_row_set values (true)"); err != nil {
		return err
	}
	eagerBuildsDone.Add(1)
	return nil
}}

// execOnBuild runs statements, in order, on a connection of its own to the template databaseURL
// names, which it closes before it returns.
func execOnBuild(ctx context.Context, databaseURL string, statements ...string) error {
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("connect to the build: %w", err)
	}
	defer conn.Close(ctx)
	for _, statement := range statements {
		if _, err := conn.Exec(ctx, statement); err != nil {
			return fmt.Errorf("%s: %w", statement, err)
		}
	}
	return nil
}

func TestEditedDatabaseSessionCheck(t *testing.T) {
	t.Parallel()
	editedURL, ordinaryURL := Empty(t), Empty(t)
	connect := func(databaseURL, application string) *pgx.Conn {
		t.Helper()
		config, err := pgx.ParseConfig(databaseURL)
		if err != nil {
			t.Fatalf("parse fixture connection: %v", err)
		}
		config.RuntimeParams["application_name"] = application
		conn, err := pgx.ConnectConfig(t.Context(), config)
		if err != nil {
			t.Fatalf("open %s: %v", application, err)
		}
		testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
		if err := conn.Ping(t.Context()); err != nil {
			t.Fatalf("ping %s: %v", application, err)
		}
		return conn
	}
	const editedClient = "edited fixture client"
	const ordinaryClient = "ordinary fixture client"
	edited := connect(editedURL, editedClient)
	ordinary := connect(ordinaryURL, ordinaryClient)

	t.Run("idle_client", func(t *testing.T) {
		err := WaitForNoClientSessions(t, editedURL)
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf(`pid %d, application_name %q, state "idle"`, edited.PgConn().PID(), editedClient)) {
			t.Fatalf("want an idle edited client to prevent the next boot, got %v", err)
		}
		if strings.Contains(err.Error(), ordinaryClient) {
			t.Fatalf("reported a client on the ordinary database: %v", err)
		}
		if err := edited.Ping(t.Context()); err != nil {
			t.Fatalf("the check ended the edited client it reported: %v", err)
		}
		t.Logf("idle edited client refused: %v", err)
	})
	t.Run("closed_client", func(t *testing.T) {
		if err := edited.Close(t.Context()); err != nil {
			t.Fatalf("close edited client: %v", err)
		}
		if err := WaitForNoClientSessions(t, editedURL); err != nil {
			t.Fatalf("closed edited client still prevented the next boot: %v", err)
		}
		if err := ordinary.Ping(t.Context()); err != nil {
			t.Fatalf("ordinary client did not stay connected: %v", err)
		}
		t.Log("edited database cleared the check while the ordinary client stayed connected")
	})
}

// A Built whose From is Template1 copies template1, not Open's template, so its Build brings an
// empty database to a schema of its own; two Builts whose From is that one each copy what its Build
// wrote, and its Build runs once for both. Each clone holds the prefix's row and its own Build's,
// which inserts into the table only the prefix's Build creates, and no schema_migrations, which
// Open's template holds.
//
//nolint:paralleltest // making its templates and clones (`create database … strategy file_copy`) and dropping the clones (`drop database`) each force a checkpoint on the server's one checkpointer. The package's parallel template tests wait on each, so it runs in the serial phase, before them.
func TestABuiltFromTemplate1StartsEmptyAndTheBuiltsThatCopyItShareOneBuild(t *testing.T) {
	var prefixBuilds, firstBuilds, secondBuilds atomic.Int64
	prefix := Built{Key: filledKey(t), From: Template1, Build: func(ctx context.Context, databaseURL string) error {
		prefixBuilds.Add(1)
		return execOnBuild(ctx, databaseURL, "create table built_from_empty_rows (n integer primary key)", "insert into built_from_empty_rows values (1)")
	}}
	first := Built{Key: filledKey(t), From: &prefix, Build: func(ctx context.Context, databaseURL string) error {
		firstBuilds.Add(1)
		return execOnBuild(ctx, databaseURL, "insert into built_from_empty_rows values (2)")
	}}
	second := Built{Key: filledKey(t), From: &prefix, Build: func(ctx context.Context, databaseURL string) error {
		secondBuilds.Add(1)
		return execOnBuild(ctx, databaseURL, "insert into built_from_empty_rows values (3)")
	}}

	for _, each := range []struct {
		built Built
		want  []int32
	}{{first, []int32{1, 2}}, {second, []int32{1, 3}}} {
		clone := OpenBuilt(t, each.built)
		var rows []int32
		var versionTable bool
		if err := clone.Pool.QueryRow(t.Context(), "select (select array_agg(n order by n) from built_from_empty_rows), to_regclass('schema_migrations') is not null").Scan(&rows, &versionTable); err != nil {
			t.Fatalf("read the clone of %q: %v", each.built.Key, err)
		}
		if !slices.Equal(rows, each.want) {
			t.Errorf("the clone of %q holds rows %v; want %v, the prefix's row and its own Build's", each.built.Key, rows, each.want)
		}
		if versionTable {
			t.Errorf("the clone of %q holds schema_migrations: its prefix copied Open's template, not template1", each.built.Key)
		}
	}
	if got := prefixBuilds.Load(); got != 1 {
		t.Errorf("the Template1 prefix's Build ran %d times for the two Builts that copy it; want 1", got)
	}
	if gotFirst, gotSecond := firstBuilds.Load(), secondBuilds.Load(); gotFirst != 1 || gotSecond != 1 {
		t.Errorf("the two Builts' Builds ran %d and %d times; want 1 each", gotFirst, gotSecond)
	}
}

// TestRunEagerBuiltMakesItsTemplateBeforeTheTestsChild is the copy's test of
// TestRunEagerBuiltMakesItsTemplateBeforeTheTests: eagerBuilt's Build completed once when
// RunEagerBuilt called run, and OpenBuilt clones what it wrote without running it again. It runs
// only in a copy that row starts.
func TestRunEagerBuiltMakesItsTemplateBeforeTheTestsChild(t *testing.T) {
	if os.Getenv(eagerBuiltChildEnv) == "" {
		t.Skip(eagerBuiltChildEnv + " is not set: this test is the copy's of TestRunEagerBuiltMakesItsTemplateBeforeTheTests")
	}
	if eagerBuildsBeforeRun != 1 {
		t.Fatalf("eagerBuilt's Build had run %d times when RunEagerBuilt called run; want 1", eagerBuildsBeforeRun)
	}
	if eagerDoneBeforeRun != 1 {
		t.Fatalf("eagerBuilt's Build had completed its SQL %d times when RunEagerBuilt called run; want 1", eagerDoneBeforeRun)
	}
	clone := OpenBuilt(t, eagerBuilt)
	var rows int
	if err := clone.Pool.QueryRow(t.Context(), "select count(*) from storetest_row_set").Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("OpenBuilt's clone holds %d rows of its Build (%v); want the 1 it wrote into the copy of Open's template", rows, err)
	}
	if got := eagerBuilds.Load(); got != 1 {
		t.Fatalf("eagerBuilt's Build ran %d times once OpenBuilt returned; want the 1 RunEagerBuilt ran", got)
	}
}

// rowOpenSet is STORETEST_OPEN_SET's object: the scheme a row's templates take (Prefix, BuildClass,
// HoldClass), so the row and its copies take the same build lock and holds; the digest of the
// row's fake set (Digest, 64 hex); and Gate, a file the fake migrate waits for before it migrates,
// or "".
type rowOpenSet struct {
	Prefix     string `json:"prefix"`
	BuildClass string `json:"buildClass"`
	HoldClass  string `json:"holdClass"`
	Digest     string `json:"digest"`
	Gate       string `json:"gate"`
}

// useRowOpenSet puts the set raw holds in place of Open's (openSet): its scheme, its digest, and a
// migrate that waits for its gate where it names one (testwait.InMain) and then creates one table,
// storetest_row_set. It refuses a set whose prefix is not a row's (storetest_row_), which a sweep
// of the row's could then share with a real template's; one that leaves out its build lock class
// or its hold class, or names production's, whose build lock the row's builds would then wait on
// or hold; and a digest that is not 64 hex.
func useRowOpenSet(raw string) error {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	var set rowOpenSet
	if err := decoder.Decode(&set); err != nil {
		return fmt.Errorf("does not parse: %w", err)
	}
	switch {
	case !strings.HasPrefix(set.Prefix, "storetest_row_") || strings.Trim(set.Prefix, "abcdefghijklmnopqrstuvwxyz0123456789_") != "":
		return fmt.Errorf("prefix %q is not a row's: storetest_row_ and lower-case letters, digits and underscores", set.Prefix)
	case set.BuildClass == "" || set.HoldClass == "" || set.BuildClass == openScheme.buildClass || set.HoldClass == openScheme.holdClass:
		return fmt.Errorf("lock classes %q and %q are not a row's own: each is named, and neither is production's", set.BuildClass, set.HoldClass)
	case len(set.Digest) != 64 || strings.Trim(set.Digest, "0123456789abcdef") != "":
		return fmt.Errorf("digest %q is not 64 lower-case hex", set.Digest)
	}
	openSet.scheme = scheme{prefix: set.Prefix, buildClass: set.BuildClass, holdClass: set.HoldClass}
	openSet.digest = func() (string, error) { return set.Digest, nil }
	openSet.migrate = func(databaseURL string) error { return migrateRowSet(databaseURL, set.Gate) }
	return nil
}

// migrateRowSet is a row's fake migrate: where gate names a file it waits until the file exists,
// then creates the one table storetest_row_set in the database databaseURL names, on a connection
// it closes before it returns.
func migrateRowSet(databaseURL, gate string) error {
	if gate != "" {
		if err := testwait.InMain("the gate file "+gate+" to exist", func() bool {
			_, err := os.Stat(gate)
			return err == nil
		}); err != nil {
			return err
		}
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("connect to the build: %w", err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "create table storetest_row_set (made boolean)"); err != nil {
		return fmt.Errorf("create storetest_row_set: %w", err)
	}
	return nil
}

// Open clones the template by copying its files (the package comment says why). The test reads
// the write-ahead log of the one backend that runs a clone (pg_stat_get_backend_wal, Postgres 18),
// so what other sessions on the server write does not count.
func TestACloneWritesTheLogOfAFileCopyNotOfTheTemplate(t *testing.T) {
	// TestMain found or made Open's template on the server, and Open's entry names it; Open skips
	// the test where no server is named.
	Open(t)
	templates.Lock()
	template := templates.byKey[openKey].name
	templates.Unlock()
	ctx := context.Background()
	conn, err := shared.admin.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire an admin connection: %v", err)
	}
	defer conn.Release()
	var templateBytes int64
	if err := conn.QueryRow(ctx, "select pg_database_size($1)", template).Scan(&templateBytes); err != nil {
		t.Fatalf("read the template's size: %v", err)
	}

	name := randomName(t, testDatabasePrefix)
	before := backendWALBytes(t, conn)
	if _, err := conn.Exec(ctx, cloneStatement(name, template)); err != nil {
		t.Fatalf("clone the template: %v", err)
	}
	dropDatabase(name)
	written := backendWALBytes(t, conn) - before

	if written > templateBytes/100 {
		t.Fatalf("one clone wrote %d bytes of write-ahead log, more than a hundredth of the %d-byte template: it went through the log", written, templateBytes)
	}
	t.Logf("one clone wrote %d bytes of write-ahead log; the template holds %d bytes", written, templateBytes)
}

// backendWALBytes is the write-ahead log conn's backend has written. pg_stat_get_backend_wal
// reads the counters the backend last flushed, and the forced flush runs as its own statement ends.
func backendWALBytes(t *testing.T, conn *pgxpool.Conn) int64 {
	t.Helper()
	ctx := context.Background()
	if _, err := conn.Exec(ctx, "select pg_stat_force_next_flush()"); err != nil {
		t.Fatalf("force the backend's statistics flush: %v", err)
	}
	var written int64
	if err := conn.QueryRow(ctx, "select wal_bytes::bigint from pg_stat_get_backend_wal(pg_backend_pid())").Scan(&written); err != nil {
		t.Fatalf("read the backend's write-ahead log: %v", err)
	}
	return written
}

// CopyOf copies only a database this package made for a test, on this package's own server as pgx
// reaches it: a source on another server, one whose URL names this server but whose host and port
// parameters send pgx to another, or a database of the server that is no test's, such as template1,
// stops the test before any database is made. TestEveryDatabaseRunsWithoutJIT copies Empty's
// database.
func TestCopyOfCopiesOnlyATestsDatabaseOfThisServer(t *testing.T) {
	t.Parallel()
	ready(t)
	elsewhere := shared.server
	elsewhere.Host = "127.0.0.1:1"
	redirected := shared.server
	query := redirected.Query()
	query.Set("host", "127.0.0.1")
	query.Set("port", "1")
	redirected.RawQuery = query.Encode()
	for _, source := range []struct{ what, url, named string }{
		{"a test's database on another server", databaseURL(elsewhere, testDatabasePrefix+"0123456789abcdef"), elsewhere.Host},
		{"a test's database its parameters put on another server", databaseURL(redirected, testDatabasePrefix+"0123456789abcdef"), "127.0.0.1:1"},
		{"the server's template1", databaseURL(shared.server, emptyTemplate), `"` + emptyTemplate + `"`},
	} {
		var made string
		stopped := fatalOf(t, func(t testing.TB) { made = CopyOf(t, source.url) })
		if stopped == "" {
			t.Errorf("CopyOf of %s made a copy, %s; want a stop that names %s", source.what, made, source.named)
			continue
		}
		if !strings.Contains(stopped, source.named) {
			t.Errorf("CopyOf of %s stopped with %q, want a stop that names %s", source.what, stopped, source.named)
		}
	}
}
