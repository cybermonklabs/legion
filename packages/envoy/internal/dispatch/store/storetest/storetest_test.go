package storetest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	os.Exit(Main(m))
}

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

func TestAFillMayReturnWhileItsStoreMakesAConnectionThatNoCallerWaitsFor(t *testing.T) {
	t.Parallel()
	OpenFilled(t, Filled{Key: filledKey(t), Fill: func(ctx context.Context, database *store.Store) error {
		return leaveALoginAsleep(t, ctx, database, 1)
	}})
}

func TestAFillThatHoldsAConnectionFailsThoughItIsGivenBackWhileItsStoreMakesAnother(t *testing.T) {
	t.Parallel()
	Open(t) // claims the run that the name of a template takes
	err := eagerError(Filled{Key: filledKey(t), Fill: func(ctx context.Context, database *store.Store) error {
		kept, err := database.Pool.Acquire(ctx)
		if err != nil {
			return err
		}
		if err := leaveALoginAsleep(t, ctx, database, 2); err != nil {
			kept.Release()
			return err
		}
		time.AfterFunc(time.Second, kept.Release)
		return nil
	}})
	if want := "returned with 1 connection(s) of its store still held"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("the template answers the error %v, want one that says it %s", err, want)
	}
}

// leaveALoginAsleep returns while database's pool makes a connection that no caller waits for any
// more, whose login sleeps for seconds.
func leaveALoginAsleep(t *testing.T, ctx context.Context, database *store.Store, seconds int) error {
	t.Helper()
	held, err := database.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer held.Release()
	if _, err := held.Exec(ctx, fmt.Sprintf(`create function slow_login() returns event_trigger language plpgsql as 'begin perform pg_sleep(%d); end'`, seconds)); err != nil {
		return err
	}
	if _, err := held.Exec(ctx, `create event trigger slow_login on login execute function slow_login()`); err != nil {
		return err
	}
	asking, leave := context.WithCancel(ctx)
	defer leave()
	left := make(chan error, 1)
	go func() {
		connection, err := database.Pool.Acquire(asking)
		if err == nil {
			connection.Release()
		}
		left <- err
	}()
	testwait.Eventually(t, "the second connection's login to sleep", func() bool {
		var sleeping bool
		err = held.QueryRow(ctx, `select exists (select from pg_stat_activity where datname = current_database() and wait_event = 'PgSleep')`).Scan(&sleeping)
		return err != nil || sleeping
	})
	if err != nil {
		return err
	}
	leave()
	if err := <-left; !errors.Is(err, context.Canceled) {
		return fmt.Errorf("the caller that left got %v, want %w", err, context.Canceled)
	}
	_, err = held.Exec(ctx, `drop function slow_login() cascade`)
	return err
}

func randomName(t testing.TB, prefix string) string {
	t.Helper()
	suffix, err := randomSuffix()
	if err != nil {
		t.Fatalf("%v", err)
	}
	return prefix + suffix
}

func TestACloneWritesTheLogOfAFileCopyNotOfTheTemplate(t *testing.T) {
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

// TestAServerTemplateDroppedAfterItsHoldWasLostIsMadeAgain ends the session that holds the template
// and drops the template, as a sweep of another migration set may once the hold is gone.
func TestAServerTemplateDroppedAfterItsHoldWasLostIsMadeAgain(t *testing.T) {
	// Not parallel: the session that it ends is the one of every template of this process.
	ready(t)
	ctx := testwait.Context(t)
	server := databaseURL(shared.server, "postgres")
	admin, err := pgx.Connect(ctx, server)
	if err != nil {
		t.Fatalf("connect to the server: %v", err)
	}
	testcleanup.Add(t, func() { _ = admin.Close(context.Background()) })

	prefix := randomName(t, "lost_")[:len("lost_")+8] + "_"
	builds := 0
	ask := func() string {
		return ServerTemplate(t, prefix, "one table", func(databaseURL string) error {
			builds++
			return execOnBuild(ctx, databaseURL, "create table held_rows (n integer)", "insert into held_rows values (1)")
		})
	}
	testcleanup.Add(t, func() {
		ctx, cancel := testdb.DropContext(t)
		defer cancel()
		conn, err := pgx.Connect(ctx, server)
		if err != nil {
			t.Errorf("connect to drop the databases named %s…: %v", prefix, err)
			return
		}
		defer conn.Close(ctx)
		// A build that failed is there under a name of its own.
		rows, _ := conn.Query(ctx, "select datname from pg_database where starts_with(datname, $1)", prefix)
		left, err := pgx.CollectRows(rows, pgx.RowTo[string])
		for _, name := range left {
			err = errors.Join(err, testdb.Drop(ctx, conn, name))
		}
		if err != nil {
			t.Errorf("drop the databases named %s…: %v", prefix, err)
		}
	})
	name := ask()
	if again := ask(); again != name || builds != 1 {
		t.Fatalf("a second call answered %s after %d builds; want %s, which the first made", again, builds, name)
	}

	// The session holds Open's template too, for the tests that run after this one.
	testcleanup.Add(t, func() {
		end, bounded := testdb.ConnectEnd(t)
		if _, err := resolveOpen(end, bounded); err != nil {
			t.Errorf("hold Open's template again: %v", err)
		}
	})
	c := openConn.conn
	var ended bool
	c.mu.Lock()
	err = admin.QueryRow(ctx, "select pg_terminate_backend($1, 10000)", int32(c.conn.PgConn().PID())).Scan(&ended)
	c.mu.Unlock()
	if err != nil || !ended {
		t.Fatalf("end the session that holds the template: ended %t, %v", ended, err)
	}
	if _, err := admin.Exec(ctx, "drop database "+pgx.Identifier{name}.Sanitize()); err != nil {
		t.Fatalf("drop the template as a sweep does: %v", err)
	}

	if again := ask(); again != name || builds != 2 {
		t.Fatalf("after the drop the call answered %s after %d builds; want %s, made a second time", again, builds, name)
	}
	var free bool
	if err := admin.QueryRow(ctx, "select pg_try_advisory_lock(hashtext($1), hashtext($2))", prefix+" hold", name).Scan(&free); err != nil || free {
		t.Errorf("a sweep could take the lock of the template that was made again: %t, %v; want it held", free, err)
	}
}
