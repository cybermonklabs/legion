// Package storetest gives each Postgres-backed Dispatch test its own fully migrated database, and
// waits for backends to queue behind a lock a test holds (WaitForLockWaiters). It is an ordinary
// package rather than a _test.go file so every package whose tests need a Dispatch database can
// import it; Go cannot share test-only code across packages.
//
// Open clones each database from a template migrated once for each Postgres server, set of
// migrations and login, which every test process that runs against that server as that login
// finds and clones. Running every migration in its declared execution mode is most of the
// Postgres work a test would otherwise do, so a package's wall time would scale with its test
// count times the speed of the Postgres it runs against; a clone costs one create database.
// Open's template is the server's (serverTemplate): its name, dispatch_shared_v1_<16 hex>_<12 hex>
// (templateName), holds the digest of the embedded migration files and of the steps storetest
// adds to them (templateDigest), and the login's key (loginKey). The first test process to look
// for a template no process has made makes it, with this tree's runner, under the build lock, an
// exclusive advisory lock in the server's postgres database; every other finds it. Each process
// keeps the hold, a shared advisory lock, on the template it resolved for as long as it runs
// (templateConn), and resolves it again where it lost the hold and a sweep dropped the template
// (createFrom). A test process drops a server template in two places only. A process that made one
// then sweeps: it drops each other template of its scheme and login that no running process holds,
// so a server that outlives runs keeps the templates in use plus the newest. And a maker drops,
// under the build lock, a database of its template's name that a cut-off drop left invalid, which
// no process can clone, before it builds the template again (buildUnderLock). docs/testing/a-database-a-go-test-creates.md, "A
// database a Go test creates", says how to drop one by hand. Every other template is the test
// binary's own, made once per key (makeTemplate) and dropped by Run: each OpenFrom caller's, and
// each filled template (Filled), a copy of Open's, or of another filled template's (Filled.From),
// into which a Fill writes rows once, for tests that each need the same rows; OpenFilled clones it.
// For tests that need state written by a process, Built starts from a copy of Open's template, of
// template1 (Template1) or of another Built's, and is the binary's own too. OpenBuilt clones the
// result.
//
// Main and Run find or make Open's template in TestMain, before any test runs, so no test pays for
// it: making it took 3.8 to 8.5 s of the first test that asked in CI's envoy-go job, and finding it
// costs a look. A package whose TestMain is MainEager (or RunEager) has each filled template it
// names made there too. MainEagerFrom (or RunEagerFrom) also makes the OpenFrom templates it names
// before the tests, so no test pays for them, and MainEagerBuilt (or RunEagerBuilt) makes each Built
// it names, with the Built that each one's From field names where that is not Template1. Any other
// template is made by the first test that asks.
//
// Before that, Main and Run take the binary's slots of the server's test connection budget
// (testdb.MainSlots): Dispatch test binaries sharing one Postgres server and one slot directory
// (testdb.SlotsDirEnv, or os.TempDir()/dispatch-test-slots) share one budget, a slot for each test
// at work, one for the binary's harness and one for each Dispatch process (RunProcesses), so
// binaries that run at once wait for each other's slots rather than spend the server's
// max_connections. docs/testing/the-test-connection-budget.md, "The test connection budget", says how it is counted.
//
// A clone copies the template's files (strategy file_copy). Postgres's default from 15, strategy
// wal_log, writes every page of the template into the write-ahead log instead: 6.4 MB of the
// 12.7 MB template per clone, 16 GiB over one run of the api and docs packages. A file copy writes
// a few hundred bytes of log; Postgres forces a checkpoint before and after the copy.
//
// The harness changes no setting of the server: fsync, full_page_writes and max_wal_size belong
// to the whole server DatabaseURLEnv names, which can hold other databases (the one
// packages/envoy/scripts/dev-postgres.sh runs holds the local Dispatch's), and a change to them
// outlives the run. It sets two settings of each database it makes, a template included, which go
// with the database: JIT is off (testdb.WithoutJIT), as on production's database, and the login's
// role starts each session there at store.RoleStatementTimeout
// (testdb.WithRoleStatementTimeout), the default that migration
// 20261224031500_role_statement_timeout gives the server's role in production's database, which a
// copy of a database does not keep. So each test runs under production's statement bound, and a
// statement path that outlasts it fails the test as it would fail its caller. Open's template also
// turns autovacuum off for two tables, embeddings and search_items, which each clone copies
// (embeddingsStatistics, searchItemsStatistics).
//
// A test's database is dropped in the background once the test ends, and Main waits for the
// drops, up to a bound (Run). Dropping a database forces a checkpoint and waits for it, and every
// package testing against the same server queues on its one checkpointer: a test that waited for
// its own drop spent that queue's time on its clock.
//
// Each private test database (dispatch_test_run_<run>_<suffix>) and each template of the binary's
// own (dispatch_template_run_<run>_<suffix>: OpenFrom's, each Filled's and each Built's) carries
// the binary's 16-hex run, and the binary's owner connection holds the run's session advisory lock
// in the server's postgres database from before the first of them exists until the binary ends
// (claimRun). A database a binary leaves on the server, because it was killed or its teardown
// stopped waiting for a drop (Run), is dropped by the next storetest binary on that server that
// takes the lock (startSweep, sweepOrphans), whatever machine or temporary directory it runs in. A
// run whose lock a session holds keeps its databases, and so does a database a session still uses:
// each drop is plain. Shared Open templates (dispatch_shared_v1_…) belong to the server and are
// never selected by this sweep.
//
// Run reports the number of per-test databases made, the time spent acquiring admin connections,
// creating databases and opening pools, and the wall time with at least one database being made.
// The summary excludes template creation (including filled templates) and teardown.
//
// Drops run beside each other on the admin pool, whose four connections are fixed: pgx's default is
// the CPU count, and on a large machine the test binaries of one server would together pass its limit.
// The connection of a drop waits up to testdb.NoDeadlineConnectTimeout, not until the run's deadline:
// pgxpool gives BeforeConnect the values of the context that asked for the connection.
//
// A URL parse error can quote the connection password, so a failed url.Parse of the server's URL
// names only the variable, and CopyOf only which connection string does not parse.
package storetest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testservicetiming"
)

// DatabaseURLEnv names the Postgres server the tests run against. Its database path is ignored:
// the admin connection uses the postgres database, and every test gets a database of its own.
const DatabaseURLEnv = "DISPATCH_TEST_DATABASE_URL"

// DatabaseURLFromEnv, where it is set, names another variable that names the server in place of
// DatabaseURLEnv, for a test binary whose tests need a server of their own: the Bazel target
// //packages/envoy/internal/dispatch/api:api_pg_stat_test sets it to DISPATCH_PG_STAT_DATABASE_URL,
// the URL its service gives of a Postgres of its own that preloads pg_stat_statements. Where the
// variable it names is unset or empty, the server is DatabaseURLEnv's, so a run that sets only
// DatabaseURLEnv still chooses the server.
const DatabaseURLFromEnv = "DISPATCH_TEST_DATABASE_URL_FROM"

var shared struct {
	main     bool
	once     sync.Once
	err      error
	server   url.URL
	admin    *pgxpool.Pool
	run      string
	owner    *pgx.Conn
	sweeping atomic.Int32

	drops     sync.WaitGroup
	dropMu    sync.Mutex
	dropFails []string
	dropping  map[string]string
}

const openKey = "this tree's runner (storetest.Open)"

// Open returns a store on a new database carrying every migration, dropped after t ends: a clone
// of the server's template, resolved in TestMain or on demand when preparation is lazy. It skips t when
// DISPATCH_TEST_DATABASE_URL is unset. Where the clone finds the template gone, which a sweep can
// drop once this process's template connection, and with it its hold, was lost, it resolves the
// template again, once, and clones it (clone).
func Open(t testing.TB) *store.Store {
	t.Helper()
	return openTemplate(t, openKey, makeOpen, resolveOpen)
}

func migrateWithThisTree(databaseURL string) error {
	if err := migrateThen(databaseURL, func(ctx context.Context, database *store.Store) error {
		return database.Migrate(ctx)
	}); err != nil {
		return err
	}
	return throughStore(databaseURL, func(ctx context.Context, database *store.Store) error {
		if _, err := database.BuildSearchIndexes(ctx); err != nil {
			return fmt.Errorf("build the search indexes on the template: %w", err)
		}
		if _, err := database.RetireIndexes(ctx); err != nil {
			return fmt.Errorf("retire the retired indexes on the template: %w", err)
		}
		return nil
	})
}

func migrateWith(databaseURL string, set fs.FS) error {
	return migrateThen(databaseURL, func(ctx context.Context, database *store.Store) error {
		return database.MigrateSet(ctx, set)
	})
}

func migrateThen(databaseURL string, migrate func(ctx context.Context, database *store.Store) error) error {
	return throughStore(databaseURL, func(ctx context.Context, database *store.Store) error {
		if err := migrate(ctx, database); err != nil {
			return err
		}
		for _, step := range templateSteps {
			if _, err := database.Pool.Exec(ctx, step); err != nil {
				return fmt.Errorf("run the template step %q: %w", step, err)
			}
		}
		return nil
	})
}

func throughStore(databaseURL string, write func(ctx context.Context, database *store.Store) error) error {
	ctx := context.Background()
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open the database: %w", err)
	}
	WithBuildDeadline(database)
	defer database.Pool.Close()
	return write(ctx, database)
}

// fillThroughStore runs fill, the Fill of the Filled whose key is key, on a store opened on the
// template databaseURL names, closes every pool of that store, and answers the backend pid of each
// connection those pools closed and of each connection fill took out of them and closed. Postgres
// ends a backend a moment after its client closes the connection, so those backends can still be
// listed on the template as fill returns: noSessionLeftOpen waits for them to end rather than take
// them for sessions fill left open.
//
// Each pool records a connection as it closes it (pgxpool's BeforeClose). store.Open builds the
// production configuration, whose BeforeClose (advisorystore.ReportClosed) records nothing, so the
// store fill is given is a second pool opened from the configuration of throughStore's, with the
// record added. The pools the given store opens on demand (store.Pool.Rooms and the rest) copy its
// configuration, record included, as does a pool fill opens from database.Pool.Config(); a pool
// fill leaves open closes nothing, so its connections are in no record. throughStore's own pool
// holds only the connection store.Open pinged on, recorded before fill runs, and closes as
// throughStore returns. A connection no pool closes and the count below does not see is in no
// record either: one fill opens otherwise and closes itself.
//
// A store's Close returns only once every connection acquired from its pools is given back
// (pgxpool's Close). Closed at once, the store of a fill that returned with a pgx.Rows it did not
// close, or a pgxpool.Conn it did not release, held fillThroughStore for good: noSessionLeftOpen
// never ran, and under MainEager the test binary hung in TestMain until cmd/go killed it, with no
// word of key. So the configuration also carries a count (heldConnections, a tracer beside the
// store's own) of the connections acquired from those pools and not yet released, which every
// pool copied from it keeps too. pgxpool's own count would not do: it counts a connection given
// back closed, busy or inside a transaction as acquired while it destroys it on a goroutine of its
// own, after Release has returned, so a fill whose statement was cancelled, which closes that
// statement's connection, failed though it had given every connection back. A connection
// store.Pool.Listener or Dedicated takes out of its pool (pgxpool's Hijack) is acquired
// and never released: it stays in the count, which split reads as closed once fill has closed it,
// and the record takes its backend, since no pool closes it.
//
// Where a connection the count holds is still open as fill returns, fillThroughStore does not wait:
// it answers an error that names key, how many are held and what holds one, joined with fill's own
// error where fill had one, and closes the store on a goroutine of its own, which returns once
// whatever holds those connections releases them, so the leak hangs no test. The record is then
// still being written, which matters to no one: makeFilled checks no session of a Fill that
// failed. Where none is, it closes the store and waits for the close through testwait
// (ReceiveInHelper, whose one bound is the binary's deadline less testwait's margin). The close
// waits for each connection given back that its pool is still destroying, which ends at once, and
// for any connection no one gave back that the count does not hold open, such as one that broke
// under a pgx.Rows fill did not close, which never ends: there the wait gives up and the error
// names key. Once the close has returned the record is whole.
func fillThroughStore(key, databaseURL string, fill func(ctx context.Context, database *store.Store) error) ([]int32, error) {
	var closed closedConnections
	var held heldConnections
	err := throughStore(databaseURL, func(ctx context.Context, opened *store.Store) (err error) {
		for _, connection := range opened.Pool.AcquireAllIdle(ctx) {
			closed.record(connection.Conn())
			connection.Release()
		}
		config := opened.Pool.Config()
		reportClosed := config.BeforeClose
		config.BeforeClose = func(conn *pgx.Conn) {
			closed.record(conn)
			if reportClosed != nil {
				reportClosed(conn)
			}
		}
		// store.Open's configuration carries the store's own tracer (withArgumentRelease, never
		// nil), which New keeps under each tracer interface it implements, so the Fill's pools keep
		// it. held traces only acquires and releases, which pgxpool reads from ConnConfig.Tracer,
		// so it joins those two lists alone.
		tracer := multitracer.New(config.ConnConfig.Tracer)
		tracer.PoolAcquireTracers = append(tracer.PoolAcquireTracers, &held)
		tracer.PoolReleaseTracers = append(tracer.PoolReleaseTracers, &held)
		config.ConnConfig.Tracer = tracer
		pool, err := pgxpool.NewWithConfig(ctx, config)
		if err != nil {
			return fmt.Errorf("open the Fill's pool: %w", err)
		}
		database := WithBuildDeadline(&store.Store{Pool: store.NewPool(pool)})
		defer func() {
			open, takenOut := held.split()
			if open > 0 {
				go database.Pool.Close()
				err = errors.Join(fmt.Errorf("the Fill of Filled %q returned with %d connection(s) of its store still held: a pgx.Rows not closed, a pgxpool.Conn not released, or a connection store.Pool.Listener or Dedicated took out of its pool and the Fill did not close holds one; a Fill gives back or closes each connection it takes before it returns, and the store's pools close once those it holds are given back", key, open), err)
				return
			}
			for _, connection := range takenOut {
				closed.record(connection)
			}
			pools := make(chan struct{})
			go func() {
				defer close(pools)
				database.Pool.Close()
			}()
			what := fmt.Sprintf("the pools of Filled %q's store to close once its Fill returned holding none of their connections open", key)
			if _, waited := testwait.ReceiveInHelper("storetest", what, pools); waited != nil {
				err = errors.Join(fmt.Errorf("the Fill of Filled %q returned holding no open connection of its store, and the store's pools still waited for one no one gave back, such as one that broke under a pgx.Rows the Fill did not close: %w", key, waited), err)
			}
		}()
		return fill(ctx, database)
	})
	return closed.backends(), err
}

type closedConnections struct {
	mu   sync.Mutex
	pids []int32
}

func (c *closedConnections) record(connection *pgx.Conn) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pids = append(c.pids, int32(connection.PgConn().PID()))
}

func (c *closedConnections) backends() []int32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.pids)
}

type heldConnections struct {
	mu          sync.Mutex
	connections map[*pgx.Conn]struct{}
}

// TraceAcquireStart implements pgxpool.AcquireTracer.
func (*heldConnections) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return ctx
}

// TraceAcquireEnd implements pgxpool.AcquireTracer: it holds the connection acquired, where the
// Acquire returned one.
func (h *heldConnections) TraceAcquireEnd(_ context.Context, _ *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	if data.Conn == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.connections == nil {
		h.connections = map[*pgx.Conn]struct{}{}
	}
	h.connections[data.Conn] = struct{}{}
}

// TraceRelease implements pgxpool.ReleaseTracer: it forgets the connection given back.
func (h *heldConnections) TraceRelease(_ *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.connections, data.Conn)
}

func (h *heldConnections) split() (open int, closed []*pgx.Conn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for connection := range h.connections {
		if connection.IsClosed() {
			closed = append(closed, connection)
		} else {
			open++
		}
	}
	return open, closed
}

const embeddingsStatistics = `alter table embeddings set (autovacuum_enabled = false, toast.autovacuum_enabled = false)`

const searchItemsStatistics = `alter table search_items set (autovacuum_enabled = false, toast.autovacuum_enabled = false)`

var templateSteps = []string{embeddingsStatistics, searchItemsStatistics}

func ready(t testing.TB) {
	t.Helper()
	if !shared.main {
		t.Fatal("storetest.Open needs the package's TestMain to be: func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }, or storetest.Run around another harness's Main")
	}
	SkipWithoutDatabase(t)
	raw, _, err := serverFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	end, bounded := testdb.ConnectEnd(t)
	shared.once.Do(func() { shared.err = openAdmin(raw, end, bounded) })
	if shared.err != nil {
		t.Fatalf("open the admin pool: %v", shared.err)
	}
}

// SkipWithoutDatabase skips t when no test database is set (serverVariable names no URL), with the
// reason every Postgres-backed test here skips with, for a test that opens no database itself, such
// as one whose cases each open their own. On GitHub Actions, where the target starts the server, no
// database is a misconfiguration and a skip would test nothing, so it fails there instead
// (testdb.SkipOutsideCI).
func SkipWithoutDatabase(t testing.TB) {
	t.Helper()
	if _, set, _ := serverFromEnv(); !set {
		testdb.SkipOutsideCI(t, "%s must be set to run Postgres-backed Dispatch tests", serverVariable())
	}
}

func serverVariable() string {
	if from := os.Getenv(DatabaseURLFromEnv); from != "" && os.Getenv(from) != "" {
		return from
	}
	return DatabaseURLEnv
}

func serverFromEnv() (raw string, set bool, err error) {
	variable := serverVariable()
	raw = os.Getenv(variable)
	if raw == "" {
		return "", false, nil
	}
	if _, err = url.Parse(raw); err != nil {
		return "", true, errors.New(variable + " does not parse")
	}
	return raw, true, nil
}

func clone(t testing.TB, template string, again func() (string, error)) *store.Store {
	t.Helper()
	name := newPrivateDatabaseName(t, testDatabasePrefix)
	var timing cloneTiming
	defer clones.record(&timing)
	began := time.Now()
	template = createTestDatabase(t, name, template, again, &timing)
	t.Logf("storetest: %s cloned from %s in %s", name, template, time.Since(began).Round(time.Millisecond))
	url := testdb.WithConnectDeadline(t, databaseURL(shared.server, name))
	opening := time.Now()
	database, err := store.Open(context.Background(), url)
	timing.end = time.Now()
	timing.open = timing.end.Sub(opening)
	if err != nil {
		t.Fatalf("open isolated database: %v", err)
	}
	closeThroughTheSharedWait(t, "the test's database pool", database.Pool)
	return withTestDeadline(t, database)
}

func createFrom(from string, again func() (string, error), create func(from string) error) (string, error) {
	err := create(from)
	if again == nil || !store.ReadSQLState(err).Is(pgerrcode.InvalidCatalogName) {
		return from, err
	}
	resolved, againErr := again()
	if againErr != nil {
		return from, fmt.Errorf("%w, and resolving it again failed: %w", err, againErr)
	}
	return resolved, create(resolved)
}

func closeThroughTheSharedWait(t testing.TB, what string, pool *store.Pool) {
	testcleanup.Add(t, func() {
		end, bounded := testdb.ConnectEnd(t)
		if !bounded || time.Now().Before(end) {
			testwait.Returns(t, "every connection of "+what+" to come back, so the pool closes", pool.Close)
			return
		}
		closed := make(chan struct{})
		go func() {
			defer close(closed)
			pool.Close()
		}()
		guard := time.NewTimer(time.Until(hangGuardAt(end)))
		defer guard.Stop()
		select {
		case <-closed:
		case <-guard.C:
			t.Fatalf("storetest: every connection of %s had not come back at the hang guard, %s past the connect end, so a connection was never given back and the pool did not close", what, hangGuardPastEnd())
		}
	})
}

const hangGuardMargin = 5 * time.Second

func hangGuardPastEnd() time.Duration {
	return testwait.Margin() - min(hangGuardMargin, testwait.Margin()/2)
}

func hangGuardAt(end time.Time) time.Time {
	return end.Add(hangGuardPastEnd())
}

// AwaitStopped waits, in a cleanup, for done, closed when a goroutine the test started has
// returned once its context ended, as closeThroughTheSharedWait waits for a pool to close: through
// the shared wait, or, in a cleanup that starts at or past the connect end, until the hang guard's
// moment (hangGuardAt), since past that end the shared wait asks once and fails. A goroutine that
// returns once its context ends never reaches the guard; only one that never returns does, which
// the failure names by what.
func AwaitStopped(t testing.TB, what string, done <-chan struct{}) {
	t.Helper()
	end, bounded := testdb.ConnectEnd(t)
	if !bounded || time.Now().Before(end) {
		testwait.Receive(t, what, done)
		return
	}
	guard := time.NewTimer(time.Until(hangGuardAt(end)))
	defer guard.Stop()
	select {
	case <-done:
	case <-guard.C:
		t.Fatalf("storetest: waiting for %s, it had not happened at the hang guard, %s past the connect end", what, hangGuardPastEnd())
	}
}

// Empty returns the connection string of a new database that holds nothing, not even the
// version table, dropped after t ends: for a test that migrates it itself, as the two-build
// suite has the builds it runs migrate theirs, in production's order. It makes no template.
func Empty(t testing.TB) string {
	t.Helper()
	ready(t)
	return newTestDatabase(t, emptyTemplate)
}

func newTestDatabase(t testing.TB, template string) string {
	t.Helper()
	name := newPrivateDatabaseName(t, testDatabasePrefix)
	var timing cloneTiming
	defer clones.record(&timing)
	createTestDatabase(t, name, template, nil, &timing)
	return testdb.WithConnectDeadline(t, databaseURL(shared.server, name))
}

const testDatabasePrefix = "dispatch_test_"

func createTestDatabase(t testing.TB, name, template string, again func() (string, error), timing *cloneTiming) string {
	t.Helper()
	if again != nil {
		resolve := again
		again = func() (string, error) {
			resolved, err := resolve()
			if err == nil {
				timing.start = time.Time{}
			}
			return resolved, err
		}
	}
	template, err := createFrom(template, again, func(from string) error {
		return adminExec(t, cloneStatement(name, from), timing)
	})
	if err != nil {
		if template == emptyTemplate {
			t.Fatalf("create empty database: %v", err)
		}
		t.Fatalf("clone isolated database from template %s: %v", template, err)
	}
	testcleanup.Add(t, func() { dropDatabase(name) })
	what := "the clone " + name
	if template == emptyTemplate {
		what = name
	}
	end, bounded := testdb.ConnectEnd(t)
	if err := productionSettings(end, bounded, name, what, timing); err != nil {
		t.Fatal(err)
	}
	return template
}

var templates = struct {
	sync.Mutex
	byKey map[string]*templateDatabase
}{byKey: map[string]*templateDatabase{}}

type templateDatabase struct {
	once sync.Once
	name string
	err  error
}

func templateEntry(key string) *templateDatabase {
	templates.Lock()
	defer templates.Unlock()
	entry := templates.byKey[key]
	if entry == nil {
		entry = &templateDatabase{}
		templates.byKey[key] = entry
	}
	return entry
}

const emptyTemplate = "template1"

// CopyOf returns the connection string of a new database that is a file copy of source, a
// database this package handed t (Empty's, say), dropped after t ends, with JIT off: two databases
// that must hold the same rows take one restore and one copy rather than two restores. Postgres
// copies a database only while no session is connected to it, so source must have none open. A
// source that would connect anywhere but this package's server, read as pgx reads it (its host and
// port parameters and fallbacks included), or one this package did not make for a test, fails t.
func CopyOf(t testing.TB, source string) string {
	t.Helper()
	ready(t)
	config, err := pgconn.ParseConfig(source)
	if err != nil {
		t.Fatalf("storetest.CopyOf: the source's connection string does not parse")
	}
	server, err := pgconn.ParseConfig(shared.server.String())
	if err != nil {
		t.Fatalf("storetest.CopyOf: this package's server's connection string does not parse")
	}
	at := hostPort(server.Host, server.Port)
	targets := append([]*pgconn.FallbackConfig{{Host: config.Host, Port: config.Port}}, config.Fallbacks...)
	for _, target := range targets {
		if to := hostPort(target.Host, target.Port); to != at || !strings.HasPrefix(config.Database, testDatabasePrefix) {
			t.Fatalf("storetest.CopyOf copies a %s database of this package's server %s, and the source is %q on %s",
				testDatabasePrefix, at, config.Database, to)
		}
	}
	return newTestDatabase(t, config.Database)
}

func hostPort(host string, port uint16) string {
	return net.JoinHostPort(host, strconv.Itoa(int(port)))
}

// OpenFrom is Open for a database migrate brings to its schema instead of this tree's runner
// alone: it returns a store on a new database cloned from the template of key, dropped after t
// ends. The template is made once per key in the test binary (makeTemplate), by the first test
// that asks, or by RunEagerFrom before the tests when its From names the same key, and Run drops
// it: a new empty database whose connection string migrate is given, which migrate migrates and
// leaves with no connection open. That string's connect bound is the seconds left, when the
// template is made, until the binary's deadline less testwait's margin (testdb.WithConnectEnd with
// the connect end of the test that asks, or RunEagerFrom's), so a template first asked for long
// after the admin pool opened still fails on pgx's error inside the margin. A template whose
// migrate failed, or ended its test, fails every test that asks for it again.
func OpenFrom(t testing.TB, key string, migrate func(databaseURL string) error) *store.Store {
	t.Helper()
	return openTemplate(t, key, func(end time.Time, bounded bool) (string, error) {
		return makeFrom(key, migrate, end, bounded)
	}, nil)
}

// From names an OpenFrom template to make before the tests under MainEagerFrom or RunEagerFrom.
// Key is the same key its OpenFrom callers pass, in the namespace shared with Filled and Open.
// Migrate brings an empty database to the schema those callers need and closes every connection
// before it returns, as OpenFrom's migrate does. The first maker of Key supplies its migration.
type From struct {
	Key     string
	Migrate func(databaseURL string) error
}

// Filled is a template that holds rows, for the tests of a package that each need the same rows:
// Fill writes them once, into a copy of Open's template, or of From's where From is set, and each
// test that asks (OpenFilled) clones the result instead of writing them itself.
//
// Key names the template in the test binary, in the one namespace OpenFrom's keys are in, so no
// OpenFrom call and no other Filled names it. The template is made once per Key, with the Fill of
// whoever makes it: RunEager, where the package's TestMain names the Filled, otherwise the first
// test that asks, as OpenFrom's templates are.
//
// The template is a file copy of Open's (cloneStatement), resolved again where a sweep dropped it,
// or of From's template where From is set, which only Run drops (makeFilled), so it holds every
// migration and runs none again, and it runs with JIT off
// (testdb.WithoutJIT). Fill writes through database, a store opened on the template whose connects
// end by the maker's connect end (testdb.WithConnectEnd); ctx has no deadline, as a migrate's
// context has none. Fill gives back each connection it takes from database's pools before it
// returns, closing each pgx.Rows, releasing each pgxpool.Conn and closing each connection
// store.Pool.Listener or Dedicated took out of its pool: where one of them is still held as Fill
// returns, the template is not made, its error names Key, how many are held and what holds one,
// and the store's pools close once those connections are released, so the Fill hangs no test
// (fillThroughStore). A connection given back is no longer held, though its pool may still be
// closing it. Otherwise, once Fill returns, the store's pools are closed, and the template is
// closed to connections. Fill closes anything else it opens before it returns: Postgres refuses to
// clone a database another session is connected to. So before the template is closed, storetest
// reads the sessions still connected to it (noSessionLeftOpen), and where Fill left one open the
// template is not made: its error names Key and each such session's application_name, state and
// query. storetest ends none of them while it makes the template, since ending one would hide the
// leak; Run's drop of the template ends them at the binary's end, once the error has named Key. It
// first waits for Postgres to end the backends of the connections that database's pools closed as
// Fill returned, of each connection Fill took out of them and closed, and of any pool Fill opened
// from database.Pool.Config() and closed: each of those pools records the connections it closes,
// and storetest the ones Fill took out (fillThroughStore). A connection Fill opens otherwise and
// closes is in no record, and Postgres can still list it when storetest reads, which fails the
// template as a session left open does; a Fill that needs a connection of its own takes it from
// such a pool, or from store.Pool.Listener or Dedicated. A filled template whose Fill failed,
// still held a connection of database's pools or left a session open, or whose Open template, or
// From's, could not be made, fails every test that asks for it, with the error.
type Filled struct {
	Key  string
	Fill func(ctx context.Context, database *store.Store) error
	From *Filled
}

// OpenFilled is Open for a test that needs filled's rows: it returns a store on a new database
// cloned from filled's template, dropped after t ends. It skips t when DISPATCH_TEST_DATABASE_URL
// is unset. Where RunEager has not made it, the first test that asks makes filled's template
// (Filled), from Open's, which TestMain resolved (Run), or from From's, made first where no caller
// has.
func OpenFilled(t testing.TB, filled Filled) *store.Store {
	t.Helper()
	return openTemplate(t, filled.Key, func(end time.Time, bounded bool) (string, error) {
		return makeFilled(filled, end, bounded)
	}, nil)
}

// Built is a template that a process brings to its state, for example a Dispatch server that
// uploads and settles a document. OpenFrom starts with an empty database instead. Filled checks
// for open sessions as soon as Fill ends (noSessionLeftOpen), so it can fail on a process's
// session that Postgres is still ending.
//
// Key names the template in the same namespace as OpenFrom and Filled. RunEagerBuilt, where the
// package's TestMain names the Built, or otherwise the first test that asks for its Key, makes its
// template as a file copy of From's template, making From's first if needed. If From is nil, the
// source is Open's migrated template, the server's. If From is Template1, the source is template1,
// an empty database, as OpenFrom's is (Template1).
//
// Build gets the template's connection string, whose connects end by the maker's connect end
// (testdb.WithConnectEnd). Its context has no deadline. After Build returns, storetest closes the
// template to new connections without reading its sessions. Postgres waits up to five seconds
// for any session still ending when it copies the template. If Build returns an error or ends
// its test, every later caller fails with the template's error.
type Built struct {
	Key   string
	From  *Built
	Build func(ctx context.Context, databaseURL string) error
}

// Template1 is the From of a Built whose template copies template1, an empty database, as
// OpenFrom's does, rather than Open's migrated template: for a Build that brings a database from
// empty to a schema of its own, such as an earlier release's, which Open's has already passed.
// storetest knows it by this pointer alone and treats it as template1 wherever it reads a From: it
// runs no Build for it, makes no template of it and drops nothing for it. Name it only as a From,
// never as the Built a test opens (OpenBuilt) or a TestMain makes (MainEagerBuilt, RunEagerBuilt):
// it has no Build.
var Template1 = &Built{Key: emptyTemplate}

// OpenBuilt returns a store on a new database cloned from built's template and drops the clone
// after t ends. Tests clone the state Build wrote instead of running the process again. It skips t
// when DISPATCH_TEST_DATABASE_URL is unset. Where RunEagerBuilt has not made it, the first test
// that asks makes built's template (Built).
func OpenBuilt(t testing.TB, built Built) *store.Store {
	t.Helper()
	return openTemplate(t, built.Key, func(end time.Time, bounded bool) (string, error) {
		return makeBuilt(built, end, bounded)
	}, nil)
}

func openTemplate(t testing.TB, key string, maker, again func(end time.Time, bounded bool) (string, error)) *store.Store {
	t.Helper()
	ready(t)
	end, bounded := testdb.ConnectEnd(t)
	name, err := maker(end, bounded)
	if err != nil {
		t.Fatalf("prepare template database %q: %v", key, err)
	}
	var resolveAgain func() (string, error)
	if again != nil {
		resolveAgain = func() (string, error) { return again(end, bounded) }
	}
	return clone(t, name, resolveAgain)
}

func makeFrom(key string, migrate func(databaseURL string) error, end time.Time, bounded bool) (string, error) {
	return makeTemplate(key, end, bounded, emptyTemplate, nil, "migrate", func(_, databaseURL string) error {
		return migrate(databaseURL)
	})
}

func makeOpen(end time.Time, bounded bool) (string, error) {
	entry := templateEntry(openKey)
	entry.once.Do(func() { entry.name, entry.err = resolveOpen(end, bounded) })
	return entry.name, entry.err
}

func makeFilled(filled Filled, end time.Time, bounded bool) (string, error) {
	fromKey, again := openKey, func() (string, error) { return resolveOpenTiming(end, bounded, false) }
	var from string
	var err error
	if filled.From != nil {
		fromKey, again = filled.From.Key, nil
		from, err = makeFilled(*filled.From, end, bounded)
	} else {
		from, err = makeOpen(end, bounded)
	}
	if err != nil {
		return "", fmt.Errorf("prepare the template it copies, %q: %w", fromKey, err)
	}
	return makeTemplate(filled.Key, end, bounded, from, again, "fill", func(name, databaseURL string) error {
		closed, err := fillThroughStore(filled.Key, databaseURL, filled.Fill)
		if err != nil {
			return err
		}
		return noSessionLeftOpen(filled.Key, name, closed, end, bounded)
	})
}

func makeBuilt(built Built, end time.Time, bounded bool) (string, error) {
	fromKey := openKey
	var from string
	var again func() (string, error)
	var err error
	switch built.From {
	case nil:
		from, err = makeOpen(end, bounded)
		again = func() (string, error) { return resolveOpenTiming(end, bounded, false) }
	case Template1:
		from = emptyTemplate
	default:
		fromKey = built.From.Key
		from, err = makeBuilt(*built.From, end, bounded)
	}
	if err != nil {
		return "", fmt.Errorf("prepare the template it copies, %q: %w", fromKey, err)
	}
	return makeTemplate(built.Key, end, bounded, from, again, "build", func(_, databaseURL string) error {
		return built.Build(context.Background(), databaseURL)
	})
}

const leftOpenQueryShown = 200

func noSessionLeftOpen(key, template string, closed []int32, end time.Time, bounded bool) error {
	connection, err := acquireAdminUntil(end, bounded, nil)
	if err != nil {
		return err
	}
	defer connection.Release()
	var sessions []templateSession
	var readErr error
	what := fmt.Sprintf("Postgres to end the backends of the %d connections that the pools of Filled %q closed, or its Fill took out of them and closed, as its Fill returned, on its template %s", len(closed), key, template)
	if err := testwait.InHelper("storetest", what, func() bool {
		sessions, readErr = templateSessions(context.Background(), connection, template)
		return readErr != nil || !slices.ContainsFunc(sessions, func(session templateSession) bool {
			return slices.Contains(closed, session.pid)
		})
	}); err != nil {
		return err
	}
	if readErr != nil {
		return fmt.Errorf("read the sessions connected to the template database: %w", readErr)
	}
	if len(sessions) == 0 {
		return nil
	}
	found := make([]string, len(sessions))
	for i, session := range sessions {
		found[i] = fmt.Sprintf("application_name %q, state %q, query %q", session.application, session.state, session.query)
	}
	return fmt.Errorf("the Fill of Filled %q returned with %d session(s) still connected to its template %s, which Postgres refuses to clone; a Fill closes each connection it opens before it returns, and storetest ends none before its teardown drops the template: %s",
		key, len(sessions), template, strings.Join(found, "; "))
}

// WaitForNoClientSessions checks a migrated database from the admin database without
// ending any client sessions. It gives backends five seconds to exit. At expiry, a fresh
// read with a separate one-second budget decides the result. An empty final read passes,
// even if an earlier read found clients. Both bounds respect the test deadline.
func WaitForNoClientSessions(t testing.TB, databaseURL string) error {
	t.Helper()
	config, err := store.ConnConfig(databaseURL)
	if err != nil {
		return err
	}
	ready(t)
	end, bounded := testdb.ConnectEnd(t)
	admin, err := acquireAdminUntil(end, bounded, nil)
	if err != nil {
		return fmt.Errorf("acquire admin connection to check client sessions: %w", err)
	}
	defer admin.Release()
	testCtx := testwait.Context(t)
	ctx, cancel := context.WithTimeout(testCtx, 5*time.Second)
	defer cancel()
	ticker := time.NewTicker(testwait.Poll)
	defer ticker.Stop()
	for ctx.Err() == nil {
		sessions, err := templateSessions(ctx, admin, config.Database)
		if err != nil {
			if ctx.Err() == context.DeadlineExceeded && errors.Is(err, context.DeadlineExceeded) {
				break
			}
			return fmt.Errorf("read client sessions on %q: %w", config.Database, err)
		}
		if len(sessions) == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}

	admin.Release()
	finalCtx, cancelFinal := context.WithTimeout(testCtx, time.Second)
	defer cancelFinal()
	finalAdmin, err := shared.admin.Acquire(finalCtx)
	if err != nil {
		return fmt.Errorf("acquire admin connection for final read of client sessions on %q: %w", config.Database, err)
	}
	defer finalAdmin.Release()
	sessions, err := templateSessions(finalCtx, finalAdmin, config.Database)
	if err != nil {
		return fmt.Errorf("final read of client sessions on %q: %w", config.Database, err)
	}
	if len(sessions) == 0 {
		return nil
	}
	found := make([]string, len(sessions))
	for i, session := range sessions {
		found[i] = fmt.Sprintf("pid %d, application_name %q, state %q", session.pid, session.application, session.state)
	}
	return fmt.Errorf("client sessions still connected to %q after waiting for exit: %s", config.Database, strings.Join(found, "; "))
}

type templateSession struct {
	pid                       int32
	application, state, query string
}

func templateSessions(ctx context.Context, connection *pgxpool.Conn, template string) ([]templateSession, error) {
	rows, err := connection.Query(ctx, `
		select pid, coalesce(application_name, ''), coalesce(state, ''),
			left(coalesce(query, ''), $2) || case when length(query) > $2 then '…' else '' end
		from pg_stat_activity
		where datname = $1 and backend_type = 'client backend'
		order by backend_start, pid`, template, leftOpenQueryShown)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (templateSession, error) {
		var session templateSession
		err := row.Scan(&session.pid, &session.application, &session.state, &session.query)
		return session, err
	})
}

func makeTemplate(key string, end time.Time, bounded bool, from string, again func() (string, error), step string, fill func(name, databaseURL string) error) (string, error) {
	entry := templateEntry(key)
	entry.once.Do(func() {
		entry.err = fmt.Errorf("the test that made it ended before its %s returned", step)
		began := time.Now()
		name, err := runDatabaseName("dispatch_template_")
		if err != nil {
			entry.err = err
			return
		}
		if _, err := createFrom(from, again, func(from string) error {
			return adminExecUntil(end, bounded, cloneStatement(name, from), nil)
		}); err != nil {
			entry.err = fmt.Errorf("create template database: %w", err)
			return
		}
		entry.name = name
		if err := productionSettings(end, bounded, name, "the template database", nil); err != nil {
			entry.err = err
			return
		}
		connect, err := testdb.WithConnectEnd(databaseURL(shared.server, name), end, bounded)
		if err != nil {
			entry.err = err
			return
		}
		if err := fill(name, connect); err != nil {
			entry.err = fmt.Errorf("%s template database: %w", step, err)
			return
		}
		if err := adminExecUntil(end, bounded, "alter database "+name+" with allow_connections false", nil); err != nil {
			entry.err = fmt.Errorf("close template database to connections: %w", err)
			return
		}
		entry.err = testservicetiming.Template(time.Since(began), testdb.Endpoint(shared.server.String()))
	})
	return entry.name, entry.err
}

func cloneStatement(name, template string) string {
	return "create database " + pgx.Identifier{name}.Sanitize() + " template " + pgx.Identifier{template}.Sanitize() + " strategy file_copy"
}

func productionSettings(end time.Time, bounded bool, name, what string, timing *cloneTiming) error {
	if err := adminExecUntil(end, bounded, testdb.WithoutJIT(name), timing); err != nil {
		return fmt.Errorf("turn JIT off on %s: %w", what, err)
	}
	if err := adminExecUntil(end, bounded, testdb.WithRoleStatementTimeout(name, store.RoleStatementTimeout), timing); err != nil {
		return fmt.Errorf("give the role its statement_timeout on %s: %w", what, err)
	}
	return nil
}

func adminExec(t testing.TB, statement string, timing *cloneTiming) error {
	end, bounded := testdb.ConnectEnd(t)
	return adminExecUntil(end, bounded, statement, timing)
}

func adminExecUntil(end time.Time, bounded bool, statement string, timing *cloneTiming) error {
	connection, err := acquireAdminUntil(end, bounded, timing)
	if err != nil {
		return err
	}
	defer connection.Release()
	var executing time.Time
	if timing != nil {
		executing = time.Now()
	}
	_, err = connection.Exec(context.Background(), statement)
	if timing != nil {
		timing.end = time.Now()
		timing.create += timing.end.Sub(executing)
	}
	return err
}

func acquireAdminUntil(end time.Time, bounded bool, timing *cloneTiming) (*pgxpool.Conn, error) {
	began := time.Now()
	if timing != nil && timing.start.IsZero() {
		timing.start = began
	}
	ctx, cancel := context.Background(), func() {}
	var timeout time.Duration
	if bounded {
		timeout = testdb.TimeoutUntil(end)
		ctx, cancel = context.WithTimeout(ctx, timeout)
	}
	connection, err := shared.admin.Acquire(ctx)
	acquired := time.Now()
	cancel()
	if timing != nil {
		timing.wait += acquired.Sub(began)
	}
	if err != nil {
		if timing != nil && !timing.end.IsZero() {
			timing.end = acquired
		}
		bound := "no"
		if bounded {
			bound = "a " + timeout.String()
		}
		return nil, fmt.Errorf("wait for an admin connection (waited %s of %s bound): %w", acquired.Sub(began).Round(time.Millisecond), bound, err)
	}
	return connection, nil
}

// DefaultParallel is how many tests of a package run at once when its TestMain calls
// SetDefaultParallel and the command line names no -parallel: four, the parallelism the
// build-cluster measurement of those packages ran at (a 4-CPU pod) and go test's default on CI's
// 4-CPU runner. Left to go test's default of GOMAXPROCS, a machine with more CPUs would run more of
// them at once than any run has measured. A package measured at a number of its own sets that
// number in its own TestMain, with its reason (internal/dispatch/api, internal/dispatch/docs).
const DefaultParallel = 4

// SetDefaultParallel sets the test binary's default -parallel to DefaultParallel. A package's
// TestMain calls it before Main, Run, MainEager, RunEager, MainEagerBuilt or RunEagerBuilt, and so
// before the command line is parsed (by Run before the tests, where DISPATCH_TEST_DATABASE_URL
// is set, or by m.Run), where a -parallel still wins.
func SetDefaultParallel() {
	if err := flag.Set("test.parallel", strconv.Itoa(DefaultParallel)); err != nil {
		panic("storetest: set the default -parallel: " + err.Error())
	}
}

// Main takes the binary's slots of the server's test connection budget, finds or makes Open's
// template on the server, runs the package's tests, then drops every template of the binary's own
// they were cloned from beside their databases' drops, and waits for all of them (Run). Open's
// template, the server's, stays for the next test process. A package whose tests call Open uses it
// as its TestMain: func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }. It is the default:
// each other template is made by the first test that asks for it, which pays for it. MainEager
// makes the filled templates before the tests too.
func Main(m *testing.M) int { return Run(func() int { return testwait.Run(m) }) }

// Run is Main for a package whose tests also need another harness's Main, which runs the tests
// itself, through testwait.Run: run runs the package's tests through that Main, and Run does what
// Main does before and after them. internal/dispatch/delivery shares one NATS server across its
// tests (testnats.Main):
// func TestMain(m *testing.M) { os.Exit(storetest.Run(func() int { return testnats.Main(m) })) }.
//
// Before run, where a test could ask for a database (eagerServer), it takes the binary's slots
// of the test connection budget of the server DISPATCH_TEST_DATABASE_URL names (testdb.MainSlots,
// with no Dispatch processes; RunProcesses takes them for a package that runs some). Where
// MainSlots refuses the run it answers 1 and runs neither run nor the template setup.
//
// Before run it finds or makes Open's template on the server DISPATCH_TEST_DATABASE_URL names
// (resolveOpen), so no test pays for it, and writes one line to stderr, naming the server by the
// URL's host and port alone: `storetest: Open's template <name> on <host:port> found in <d>`,
// `storetest: Open's template <name> on <host:port> made in <d>`, or `storetest: Open's template
// on <host:port> could not be made after <d>: <error>`. A template that could not be made does not
// stop the run: its entry keeps the error, and each test that asks for it fails with it. It uses
// the process's template connection alone (templateConn), which it opens, and opens no admin pool:
// the first test that asks opens that (ready), with its own connect end. Its connect end is
// testwait.MainGiveUpAt, the -timeout flag's deadline from the process's start less testwait's
// margin, which is no later than any test's (testdb.ConnectEnd): it bounds the template
// connection's connect, the wait for the build lock and the connects of the migrate's connection
// string (serverTemplate). go test's alarm starts only in m.Run, so a statement that hangs once it
// has its connection is bounded here only by cmd/go's kill; the time this takes is the binary's
// before the tests, which testdb.TeardownGrace's margin under that kill counts. It makes nothing,
// and the tests skip or fail as they would, where DISPATCH_TEST_DATABASE_URL is unset or cannot be
// parsed, and where the command line names -test.list: go test -list runs TestMain and no test
// (eagerServer). It reads the command line (-test.list, -test.parallel, -test.timeout) before run,
// and so parses it, as m.Run would: a package whose TestMain calls SetDefaultParallel calls it
// before Run. So a run of one test by name, even one that opens no database, takes its slots and
// looks for Open's template, and makes it where the server holds none of this migration set for
// this login.
//
// After run its wait for the drops is bounded (testdb.TeardownDeadline: testdb.TeardownGrace past
// the -timeout, counted from the start of the tests, and five minutes from their end under
// -timeout 0). go test's alarm stops when the tests return, so a wait with no bound for a drop the
// server never answers held the binary until cmd/go's kill ("ran too long", which names no drop
// and no database), and for ever under -timeout 0. No drop has a deadline of its own: a
// cancel request does end a drop's barrier wait, and ends the drop with it, leaving the database
// on the server (measured on PostgreSQL 18.6 and 16), so each drop runs to its end or to the
// process's exit, whose closed socket the server does not read while a drop waits: the server
// finishes the drop once the backend it waits on accepts the barrier. The drops of the binary's
// own templates, every one but Open's, start as soon as the tests return, beside the drops their
// cleanups started: a clone is a database of its own, so no template's drop waits on one. One
// wait, under the one bound, covers them all, so at the bound Run names every database whose drop
// is still in flight, templates among them, with the statement it ran; a template's drop that
// could start only after the clones' left every template unnamed and its drop unsent once a
// clone's drop reached the bound. Each of those templates is dropped through dropThenForce, as a
// test's database is. At the bound Run reads once what the server's backends wait on
// (testdb.WaitingOn), and returns the tests' exit code with the failures of the drops that ended,
// since every test has reported by then. It leaves the admin pool open, because closing it waits
// for the connections those drops hold; the process's exit closes them, and a database whose drop
// the server never read stays on the server under the name Run printed until a sweep of a later
// binary drops it, once this binary's owner connection has ended (sweepOrphans). Where every drop
// ended, Run closes the owner connection, and so lets the run's lock go. Where this binary's sweep
// of the databases that ended runs left has not ended once the drops' wait is over, Run writes a
// line that says so, and waits for it no longer: what that sweep did not reach is the next
// sweep's, and the exit code stays the tests'.
//
// Where every drop ended and the process opened a template connection, it then writes one more
// line, read on that connection under the same bound (listSharedTemplates): `storetest: shared
// templates on <host:port> after this binary's tests: <names>`, each database on the server whose
// name begins with Open's scheme's prefix. Where a drop did not end it writes none.
func Run(run func() int) int {
	return runPackage(0, 0, func(int) int { return run() }, true, nil, nil, nil)
}

// RunProcesses is RunEager for a package whose tests start Dispatch server processes beside their
// tests (cmd/dispatch): it takes, with the binary's tests, a slot for each of up to most processes
// at once, and runs with no fewer than fewest however few slots it took (testdb.MainSlots), then
// makes Open's template and each of filled's as RunEager does, unless eager is false. In that case
// every template is built only if a test asks for it. run gets how many processes it
// may run at once after the take: the take's Processes, and most where Run takes nothing (no
// server, -test.list) or the binary is a copy of one that holds slots. cmd/dispatch's TestMain
// sizes its process slots by it (dispatchSlots).
func RunProcesses(most, fewest int, run func(processes int) int, eager bool, filled ...Filled) int {
	return runPackage(most, fewest, run, eager, nil, filled, nil)
}

// MainEager is Main for a package whose tests should not pay for its filled templates either:
// before the tests it resolves Open's template, as Main does, then makes each of filled's
// (Filled), as RunEager says. Such a package's TestMain is func TestMain(m *testing.M) {
// os.Exit(storetest.MainEager(m, filled...)) }, where filled are the Filled its tests pass to
// OpenFilled, or none.
func MainEager(m *testing.M, filled ...Filled) int {
	return RunEager(func() int { return testwait.Run(m) }, filled...)
}

// MainEagerFrom is MainEager with OpenFrom templates too: before the tests it resolves Open's
// template, as Main does, then makes each of filled's and each of from's beside them, as
// RunEagerFrom says.
func MainEagerFrom(m *testing.M, from []From, filled ...Filled) int {
	return RunEagerFrom(func() int { return testwait.Run(m) }, from, filled...)
}

// RunEager is Run, but before run, once Open's template is resolved, it also makes each of
// filled's templates, in order, each once, through the entries OpenFilled reads (makeTemplate), so
// the tests find them made and none pays for them. Under Main the first test that calls OpenFilled
// pays for its template; under RunEager TestMain pays it. The time moves from that test to
// TestMain and is not saved: it stays in the package's time, which go test prints beside the
// package. So a run of one test by name, even one that opens no database, pays for every template
// RunEager makes, where under Main it pays only for those it asks for. With no filled it is Run.
//
// Where filled names a template, it opens the admin pool before the tests with TestMain's connect
// end, as ready would with a test's (openAdmin), so the pool's new connections take it for the
// rest of the run; each of its admin statements' wait ends by it (adminExecUntil); and each Fill
// is given a connection string bounded by it (testdb.WithConnectEnd). With no filled, the first
// test that asks opens the pool, as under Main. After each filled template it writes one line to
// stderr: `storetest: template "<key>" made in <d>`, or `storetest: template "<key>" could not be
// made after <d>: <error>`. A template that could not be made does not stop the run: its entry
// keeps the error, and each test that asks for the template fails with it, as each test that asks
// for one whose first maker failed does under Main. It makes nothing where Run makes nothing.
func RunEager(run func() int, filled ...Filled) int {
	return runPackage(0, 0, func(int) int { return run() }, true, nil, filled, nil)
}

// RunEagerFrom is RunEager with OpenFrom templates too: once Open's template is resolved it makes
// each Filled in filled, in order, and each From in from beside them, since a From copies no other
// template; OpenFrom with the same Key reuses the template without running Migrate again; it uses
// RunEager's bounds, logging and failure handling, and makes nothing where Run makes nothing.
func RunEagerFrom(run func() int, from []From, filled ...Filled) int {
	return runPackage(0, 0, func(int) int { return run() }, true, from, filled, nil)
}

// MainEagerBuilt is MainEager for a package whose tests pass Built templates to OpenBuilt: before
// the tests it resolves Open's template, as Main does, then makes each of built's, as
// RunEagerBuilt says. Such a package's TestMain is func TestMain(m *testing.M) {
// os.Exit(storetest.MainEagerBuilt(m, built...)) }, where built are the Built its tests pass to
// OpenBuilt.
func MainEagerBuilt(m *testing.M, built ...Built) int {
	return RunEagerBuilt(func() int { return testwait.Run(m) }, built...)
}

// RunEagerBuilt is RunEager for Built templates: before run, once Open's template is resolved, it
// makes each of built's templates, in order, each once, through the entries OpenBuilt reads
// (makeBuilt), and the Built its From field names first where no caller has made it, so a From
// that two of them share is made once; for a From that is Template1 it makes nothing. Its admin
// pool, its bounds and a template that could not be made are as RunEager says, and it writes
// RunEager's line for each of built's, whose time takes in each From it made first. Run drops each
// template it made after run, each From among them, and never template1. With no built it is Run.
func RunEagerBuilt(run func() int, built ...Built) int {
	return runPackage(0, 0, func(int) int { return run() }, true, nil, nil, built)
}

func runPackage(most, fewest int, run func(processes int) int, eager bool, from []From, filled []Filled, built []Built) int {
	finishObservations := observeTransactions()
	shared.main = true
	processes := most
	if raw, ok := eagerServer(); ok {
		slots, ok := testdb.MainSlots(raw, most, fewest)
		if !ok {
			return 1
		}
		processes = slots.Processes
		if eager {
			makeEagerly(raw, from, filled, built)
		}
	}
	started := time.Now()
	code := run(processes)
	clones.print(os.Stderr, time.Since(started))
	bound := testdb.TeardownDeadline(started)
	ended := true
	if shared.admin != nil {
		templates.Lock()
		names := make([]string, 0, len(templates.byKey))
		for key, entry := range templates.byKey {
			if entry.name != "" && key != openKey {
				names = append(names, entry.name)
			}
		}
		templates.Unlock()
		for _, name := range names {
			goDrop(name, func() string { return dropThenForce(name, "template database") })
		}
		if ended = awaitDrops(started, bound); ended {
			shared.admin.Close()
			closeWithin(shared.owner)
		}
	}
	if shared.sweeping.Load() != 0 {
		fmt.Fprintln(os.Stderr, "storetest: this binary's sweep of the databases that ended runs left had not ended when its teardown did: what it did not reach is the next sweep's")
	}
	if ended {
		listSharedTemplates(bound)
	}
	return finishObservations(withDropFails(code))
}

func eagerServer() (string, bool) {
	raw, set, err := serverFromEnv()
	if !set || err != nil {
		return "", false
	}
	if !flag.Parsed() {
		flag.Parse()
	}
	list := flag.Lookup("test.list")
	return raw, list == nil || list.Value.String() == ""
}

func makeEagerly(raw string, from []From, filled []Filled, built []Built) {
	end, bounded := testwait.MainGiveUpAt()
	_, _ = makeOpen(end, bounded)
	if len(filled) == 0 && len(built) == 0 && len(from) == 0 {
		return
	}
	shared.once.Do(func() { shared.err = openAdmin(raw, end, bounded) })
	made := func(key string, build func() (string, error)) {
		began := time.Now()
		var err error
		if shared.err != nil {
			err = fmt.Errorf("open the admin pool: %w", shared.err)
		} else {
			_, err = build()
		}
		took := time.Since(began).Round(time.Millisecond)
		if err != nil {
			fmt.Fprintf(os.Stderr, "storetest: template %q could not be made after %s: %v\n", key, took, err)
			return
		}
		fmt.Fprintf(os.Stderr, "storetest: template %q made in %s\n", key, took)
	}
	var making sync.WaitGroup
	making.Go(func() {
		for _, each := range filled {
			made(each.Key, func() (string, error) { return makeFilled(each, end, bounded) })
		}
		for _, each := range built {
			made(each.Key, func() (string, error) { return makeBuilt(each, end, bounded) })
		}
	})
	for _, each := range from {
		making.Go(func() {
			made(each.Key, func() (string, error) { return makeFrom(each.Key, each.Migrate, end, bounded) })
		})
	}
	making.Wait()
}

func withDropFails(code int) int {
	shared.dropMu.Lock()
	defer shared.dropMu.Unlock()
	for _, failure := range shared.dropFails {
		fmt.Fprintf(os.Stderr, "storetest: %s\n", failure)
		if code == 0 {
			code = 1
		}
	}
	return code
}

func awaitDrops(started, bound time.Time) bool {
	ended := make(chan struct{})
	go func() {
		shared.drops.Wait()
		close(ended)
	}()
	timer := time.NewTimer(time.Until(bound))
	defer timer.Stop()
	select {
	case <-ended:
		return true
	case <-timer.C:
	}
	shared.dropMu.Lock()
	databases := slices.Sorted(maps.Keys(shared.dropping))
	statements := make([]string, 0, len(databases))
	for _, database := range databases {
		statements = append(statements, shared.dropping[database])
	}
	shared.dropMu.Unlock()
	if len(databases) == 0 {
		<-ended
		return true
	}
	after := time.Since(started).Round(time.Second)
	for i, database := range databases {
		fmt.Fprintf(os.Stderr, "storetest: drop database %s: still waiting at the teardown's bound, %s after the tests began, so the database may be left on the server (%q)\n", database, after, statements[i])
	}
	fmt.Fprintf(os.Stderr, "storetest: at the teardown's bound: %s\n", testdb.WaitingOn(databaseURL(shared.server, "postgres"), statements...))
	return false
}

const (
	dropWindow = 15 * time.Second
	dropPause  = 200 * time.Millisecond
)

type teardownKey struct{}

var teardown = context.WithValue(context.Background(), teardownKey{}, true)

func goDrop(database string, drop func() (failure string)) {
	shared.dropMu.Lock()
	if shared.dropping == nil {
		shared.dropping = map[string]string{}
	}
	shared.dropping[database] = "drop database " + database
	shared.dropMu.Unlock()
	shared.drops.Go(func() {
		failure := drop()
		shared.dropMu.Lock()
		defer shared.dropMu.Unlock()
		delete(shared.dropping, database)
		if failure != "" {
			shared.dropFails = append(shared.dropFails, failure)
		}
	})
}

func teardownExec(database, statement string) error {
	shared.dropMu.Lock()
	shared.dropping[database] = statement
	shared.dropMu.Unlock()
	_, err := shared.admin.Exec(teardown, statement)
	return err
}

func dropDatabase(name string) {
	goDrop(name, func() string { return dropThenForce(name, "isolated database") })
}

func dropThenForce(name, what string) string {
	deadline := time.Now().Add(dropWindow)
	var err error
	for {
		if err = teardownExec(name, "drop database "+name); err == nil {
			return ""
		}
		if !store.ReadSQLState(err).Is(pgerrcode.ObjectInUse) || time.Now().After(deadline) {
			break
		}
		time.Sleep(dropPause)
	}
	forced := teardownExec(name, "drop database "+name+" with (force)")
	if forced == nil {
		return ""
	}
	return fmt.Sprintf("drop %s %s: %v, after the plain drop answered: %v", what, name, forced, err)
}

func openAdmin(raw string, end time.Time, bounded bool) error {
	server, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%s does not parse", DatabaseURLEnv)
	}
	shared.server = *server
	ctx := context.Background()
	owner, run, err := claimRun(shared.server, end, bounded)
	if err != nil {
		return err
	}
	config, err := pgxpool.ParseConfig(databaseURL(shared.server, "postgres"))
	if err != nil {
		closeWithin(owner)
		return fmt.Errorf("parse admin database URL: %w", err)
	}
	config.ConnConfig.RuntimeParams["application_name"] = adminApplicationName()
	config.MaxConns = 4
	if bounded {
		config.BeforeConnect = func(asked context.Context, connection *pgx.ConnConfig) error {
			if asked.Value(teardownKey{}) != nil {
				connection.ConnectTimeout = testdb.NoDeadlineConnectTimeout
				return nil
			}
			connection.ConnectTimeout = testdb.TimeoutUntil(end)
			return nil
		}
	}
	admin, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		closeWithin(owner)
		return fmt.Errorf("open admin pool: %w", err)
	}
	shared.owner, shared.run, shared.admin = owner, run, admin
	startSweep(shared.server, run, end, bounded)
	return nil
}

func connectPostgres(server url.URL, application, what string, end time.Time, bounded bool) (*pgx.Conn, error) {
	config, err := postgresConfig(server, application, what, end, bounded)
	if err != nil {
		return nil, err
	}
	conn, err := pgx.ConnectConfig(context.Background(), config)
	if err != nil {
		return nil, fmt.Errorf("open the %s connection: %w", what, err)
	}
	return conn, nil
}

// postgresConfig is the configuration of a connection connectPostgres opens, with the advisory-lock
// registry's tracing and write clock (advisorystore.TraceConn), for a caller that adds to it.
func postgresConfig(server url.URL, application, what string, end time.Time, bounded bool) (*pgx.ConnConfig, error) {
	connect, err := testdb.WithConnectEnd(databaseURL(server, "postgres"), end, bounded)
	if err != nil {
		return nil, err
	}
	config, err := pgx.ParseConfig(connect)
	if err != nil {
		return nil, fmt.Errorf("parse the %s connection's URL: %w", what, err)
	}
	config.RuntimeParams["application_name"] = application
	advisorystore.TraceConn(config)
	return config, nil
}

// closeWithin closes conn, waiting no more than a second for a server that no longer answers, and
// reports the end of its advisory holds to the registry (advisorystore.ReportClosed).
func closeWithin(conn *pgx.Conn) {
	closing, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = conn.Close(closing)
	advisorystore.ReportClosed(conn)
}

func adminApplicationName() string {
	return "storetest admin " + strconv.Itoa(os.Getpid())
}

func databaseURL(server url.URL, database string) string {
	server.Path = "/" + database
	return server.String()
}

func randomSuffix() (string, error) {
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", fmt.Errorf("random database name: %w", err)
	}
	return hex.EncodeToString(suffix[:]), nil
}
