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

	drops     sync.WaitGroup
	dropMu    sync.Mutex
	dropFails []string
	dropping  map[string]string
}

const openKey = "this tree's runner (storetest.Open)"

func Open(t testing.TB) *store.Store {
	t.Helper()
	return openTemplate(t, openKey, makeOpen, resolveOpen)
}

func migrateWithThisTree(databaseURL string) error {
	if err := migrateWith(databaseURL, store.Migrations()); err != nil {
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
	return throughStore(databaseURL, func(ctx context.Context, database *store.Store) error {
		if err := database.MigrateSet(ctx, set); err != nil {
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
	name := randomName(t, testDatabasePrefix)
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
			t.Fatalf("storetest: every connection of %s had not come back at the hang guard, %s past the connect end, so a connection was never given back and the pool did not close", what, testwait.Margin-hangGuardMargin)
		}
	})
}

const hangGuardMargin = 5 * time.Second

func hangGuardAt(end time.Time) time.Time {
	return end.Add(testwait.Margin - hangGuardMargin)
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
		t.Fatalf("storetest: waiting for %s, it had not happened at the hang guard, %s past the connect end", what, testwait.Margin-hangGuardMargin)
	}
}

func Empty(t testing.TB) string {
	t.Helper()
	ready(t)
	return newTestDatabase(t, emptyTemplate)
}

func newTestDatabase(t testing.TB, template string) string {
	t.Helper()
	name := randomName(t, testDatabasePrefix)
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
	if err := adminExec(t, testdb.WithoutJIT(name), timing); err != nil {
		if template == emptyTemplate {
			t.Fatalf("turn JIT off on %s: %v", name, err)
		}
		t.Fatalf("turn JIT off on the clone %s: %v", name, err)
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
	Key  string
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
		suffix, err := randomSuffix()
		if err != nil {
			entry.err = err
			return
		}
		name := "dispatch_template_" + suffix
		if _, err := createFrom(from, again, func(from string) error {
			return adminExecUntil(end, bounded, cloneStatement(name, from), nil)
		}); err != nil {
			entry.err = fmt.Errorf("create template database: %w", err)
			return
		}
		entry.name = name
		if err := adminExecUntil(end, bounded, testdb.WithoutJIT(name), nil); err != nil {
			entry.err = fmt.Errorf("turn JIT off on the template database: %w", err)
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
		}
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

func openAdmin(raw string, end time.Time, bounded bool) error {
	server, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%s does not parse", DatabaseURLEnv)
	}
	shared.server = *server
	ctx := context.Background()
	config, err := pgxpool.ParseConfig(databaseURL(shared.server, "postgres"))
	if err != nil {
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
		return fmt.Errorf("open admin pool: %w", err)
	}
	shared.admin = admin
	return nil
}

func adminApplicationName() string {
	return "storetest admin " + strconv.Itoa(os.Getpid())
}

func databaseURL(server url.URL, database string) string {
	server.Path = "/" + database
	return server.String()
}

func randomName(t testing.TB, prefix string) string {
	t.Helper()
	suffix, err := randomSuffix()
	if err != nil {
		t.Fatalf("%v", err)
	}
	return prefix + suffix
}

func randomSuffix() (string, error) {
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", fmt.Errorf("random database name: %w", err)
	}
	return hex.EncodeToString(suffix[:]), nil
}
