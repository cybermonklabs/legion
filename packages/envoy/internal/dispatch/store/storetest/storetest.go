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
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testservicetiming"
)

const DatabaseURLEnv = "DISPATCH_TEST_DATABASE_URL"

const DatabaseURLFromEnv = "DISPATCH_TEST_DATABASE_URL_FROM"

var shared struct {
	main   bool
	once   sync.Once
	err    error
	server url.URL
	admin  *pgxpool.Pool
	// run names this binary's private test databases and templates of its own
	// (runDatabaseName), and owner is the connection that holds the run's lock while the binary
	// runs (claimRun).
	run   string
	owner *pgx.Conn
	// sweeping counts this binary's sweeps not yet ended (startSweep), which Run reads once the
	// drops' wait is over.
	sweeping atomic.Int32

	drops     sync.WaitGroup
	dropMu    sync.Mutex
	dropFails []string
	// dropping is each drop not yet ended, by its database, with the statement it runs or last
	// ran (goDrop, teardownExec): what Run names at its bound.
	dropping map[string]string
}

const openKey = "this tree's runner (storetest.Open)"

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
	withBuildDeadline(database)
	defer database.Pool.Close()
	return write(ctx, database)
}

func fillThroughStore(key, databaseURL string, fill func(ctx context.Context, database *store.Store) error) ([]int32, error) {
	var closed closedConnections
	var held heldConnections
	err := throughStore(databaseURL, func(ctx context.Context, opened *store.Store) (err error) {
		for _, connection := range opened.Pool.AcquireAllIdle(ctx) {
			closed.record(connection.Conn())
			connection.Release()
		}
		config := opened.Pool.Config()
		config.BeforeClose = closed.record
		tracer := multitracer.New(config.ConnConfig.Tracer)
		tracer.PoolAcquireTracers = append(tracer.PoolAcquireTracers, &held)
		tracer.PoolReleaseTracers = append(tracer.PoolReleaseTracers, &held)
		config.ConnConfig.Tracer = tracer
		pool, err := pgxpool.NewWithConfig(ctx, config)
		if err != nil {
			return fmt.Errorf("open the Fill's pool: %w", err)
		}
		database := withBuildDeadline(&store.Store{Pool: store.NewPool(pool)})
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

func (*heldConnections) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return ctx
}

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

// hangGuardMargin is the most a hang guard leaves before go test's alarm (the binary's deadline),
// for the failure it reports and the cleanups after it: hangGuardMargin, or half of testwait's
// Margin where that is shorter, so the guard is always past the connect end.
const hangGuardMargin = 5 * time.Second

// hangGuardPastEnd is how long past the connect end (testdb.ConnectEnd) the hang guard is.
func hangGuardPastEnd() time.Duration {
	return testwait.Margin() - min(hangGuardMargin, testwait.Margin()/2)
}

// hangGuardAt is the moment a wait past the connect end (end, testdb.ConnectEnd) gives up: past
// that end the shared wait cannot serve, since it gives up there itself, so such a wait runs until
// the binary's deadline less what the hang guard leaves (hangGuardMargin). Only a call that never
// returns reaches it: a guard against a hang, never a bound a row proves.
func hangGuardAt(end time.Time) time.Time {
	return end.Add(hangGuardPastEnd())
}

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

func OpenFrom(t testing.TB, key string, migrate func(databaseURL string) error) *store.Store {
	t.Helper()
	return openTemplate(t, key, func(end time.Time, bounded bool) (string, error) {
		return makeFrom(key, migrate, end, bounded)
	}, nil)
}

type From struct {
	Key     string
	Migrate func(databaseURL string) error
}

type Filled struct {
	// Key names the template in the test binary.
	Key string
	// Fill writes the template's rows through database.
	Fill func(ctx context.Context, database *store.Store) error
	From *Filled
}

func OpenFilled(t testing.TB, filled Filled) *store.Store {
	t.Helper()
	return openTemplate(t, filled.Key, func(end time.Time, bounded bool) (string, error) {
		return makeFilled(filled, end, bounded)
	}, nil)
}

type Built struct {
	Key   string
	From  *Built
	Build func(ctx context.Context, databaseURL string) error
}

var Template1 = &Built{Key: emptyTemplate}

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

const DefaultParallel = 4

func SetDefaultParallel() {
	if err := flag.Set("test.parallel", strconv.Itoa(DefaultParallel)); err != nil {
		panic("storetest: set the default -parallel: " + err.Error())
	}
}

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

func RunProcesses(most, fewest int, run func(processes int) int, eager bool, filled ...Filled) int {
	return runPackage(most, fewest, run, eager, nil, filled, nil)
}

func MainEager(m *testing.M, filled ...Filled) int {
	return RunEager(func() int { return testwait.Run(m) }, filled...)
}

func MainEagerFrom(m *testing.M, from []From, filled ...Filled) int {
	return RunEagerFrom(func() int { return testwait.Run(m) }, from, filled...)
}

func RunEager(run func() int, filled ...Filled) int {
	return runPackage(0, 0, func(int) int { return run() }, true, nil, filled, nil)
}

func RunEagerFrom(run func() int, from []From, filled ...Filled) int {
	return runPackage(0, 0, func(int) int { return run() }, true, from, filled, nil)
}

func MainEagerBuilt(m *testing.M, built ...Built) int {
	return RunEagerBuilt(func() int { return testwait.Run(m) }, built...)
}

func RunEagerBuilt(run func() int, built ...Built) int {
	return runPackage(0, 0, func(int) int { return run() }, true, nil, nil, built)
}

func runPackage(most, fewest int, run func(processes int) int, eager bool, from []From, filled []Filled, built []Built) int {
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
	return withDropFails(code)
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

// openAdmin claims this binary's run (claimRun), opens the admin pool, on the server raw names,
// that every test's database and every template of the binary's own is created and dropped
// through, starts the sweep of the databases that ended runs left (startSweep), and keeps raw as
// the server's URL (shared.server), with no bound of this package's; Open's template, the
// server's, is made on the template connection instead (templateConn). The run is claimed first,
// under the opener's connect end, so its lock is held before any database of the run exists. The
// pool outlives whoever opens it, the first test that asks (ready), RunEager where it makes Filled
// templates, or RunEagerBuilt where it makes Built templates, and makes connections for later
// tests, so a connection's connect timeout is not one fixed when the pool opened: each new
// connection a test's statement asks for takes the seconds left until end, the opener's connect
// end, as it is made (testdb.TimeoutUntil), so one made late ends on pgx's own error with
// testwait's margin left, not after go test's alarm.
// A connection a drop asks for (teardown) takes testdb.NoDeadlineConnectTimeout instead, as at
// main: Run waits for the drops after the tests, when go test's alarm has stopped, and once end
// has passed the tests' bound is a second (TimeoutUntil's floor), which a loaded server's login
// outlasts, failing the run and leaving the database and its template on the server. Two costs
// follow. A drop holds a pool connection for up to two minutes while its login is held, so drops
// a test's cleanups start can fill the pool's four; a test's own statement then fails by name at
// end (adminExec), as it did when the drops had the tests' bound, and no drop leaks. And a drop
// that starts late, where the tests end near -timeout, can take longer than Run waits: Run's wait
// ends at its bound, testdb.TeardownGrace past -timeout from the tests' start, before cmd/go's
// kill (testdb.TeardownGrace says when that comes), and names each drop still in flight, so a
// database such a drop leaves on the server is named. Without bounded (no deadline) raw's bound
// stands, pgxpool's two minutes where raw names none.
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

// connectPostgres opens a dedicated connection to server's postgres database named application,
// its connect bounded by end (testdb.WithConnectEnd), or by testdb.NoDeadlineConnectTimeout
// without bounded. what names the connection in any error ("sweep", "template").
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

// postgresConfig is the configuration of a connection connectPostgres opens, for a caller that
// adds to it.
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
	return config, nil
}

// closeWithin closes conn, waiting no more than a second for a server that no longer answers.
func closeWithin(conn *pgx.Conn) {
	closing, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = conn.Close(closing)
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
