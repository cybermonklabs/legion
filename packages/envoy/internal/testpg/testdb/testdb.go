// Package testdb is the half of internal/testpg that needs no container runtime: DatabaseOn makes
// a Postgres database of a test's own on a server the test already holds, empty or a copy of a
// template, and DatabaseURL names a database on such a server. It imports no testcontainers
// package, so a test helper every Postgres-backed test links (the broker's storetest among them)
// does not pay testcontainers' package init, which walks every process on the machine before any
// test runs. internal/testpg keeps the container path and calls this. Every database made here
// runs with JIT off, as production's databases do (WithoutJIT).
package testdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/pgdsn"
	"github.com/sjawhar/envoy/testdbcost"
)

// DatabaseOn creates a database of this test's own on the server adminURL names, drops it when the
// test ends, and returns a URL of that database with each of set added (DatabaseURL: adminURL with
// its path replaced by it, and its query's pairs kept byte for byte but for any dbname or database
// and those set replaces). This diagnostic branch copies template through WAL, or template1 where
// template is "", Postgres's own default. The name is prefix, an underscore and eight random bytes
// in hex (NewDatabaseName): it is random because every test of every package sharing one server
// takes a name there. Each statement quotes the name, as the URL names it: Postgres folds a bare
// name to lowercase, so a prefix with a capital would make a database the URL and the drop miss.
//
// The create and alter use one direct connection; the drop in cleanup opens another (Drop).
// Both close after use, so neither can keep a temporary admin database or login open.
// A harness whose admin database and login outlive the tests can use AdminPool.DatabaseOn.
//
// A failure names the server's host and the database, never adminURL: a DSN carries a credential,
// and a test here prints none (docs/solutions/testing/a-proof-script-never-prints-a-dsn-a-userinfo-scrubber-leaks-the-query-and-keyword-password-forms-INFRA-229.md).
// This function reads no environment variable and starts no container, so its failures can name
// neither.
// Every connect to adminURL here, and to the URL it returns, waits until the test binary's deadline
// less testwait.Margin (WithConnectDeadline), whatever connect_timeout adminURL names. The
// cleanup's drop ends where DropContext's context ends.
//
// It times the create and the drop as testdbcost spans of t's (packages/envoy/testdbcost): the
// create from before its connection until the turn of JIT off, and the drop in the cleanup. The
// create span sends no statement; the diagnostic drop reads the database's writes in both recorder
// modes and attaches the attributes only where its span records (ReadWrites).
func DatabaseOn(t testing.TB, adminURL, template, prefix string, set ...string) string {
	t.Helper()
	return databaseOn(t, nil, adminURL, template, prefix, set...)
}

func databaseOn(t testing.TB, pool *pgxpool.Pool, adminURL, template, prefix string, set ...string) string {
	t.Helper()
	adminURL = WithConnectDeadline(t, adminURL)
	server, err := url.Parse(adminURL)
	if err != nil {
		// WithConnectDeadline already parsed adminURL, failing the test on a URL that does not
		// parse, so this parse of the URL it returned does not fail. Were it to, no part of it is
		// printed: url.Parse's error quotes the URL, and even the error it wraps can (an invalid
		// port's quotes what follows the authority's last colon, which for a password holding an
		// unescaped '#', '/' or '?' is the password's first part).
		t.Fatal("the admin URL of the Postgres server does not parse")
	}
	name, err := NewDatabaseName(prefix)
	if err != nil {
		t.Fatal(err)
	}
	from, source := "", "empty"
	if template != "" {
		from, source = " template "+pgx.Identifier{template}.Sanitize(), "template"
	}
	create := testdbcost.Start(t, "create", "testdb.DatabaseOn", testdbcost.String("database", "test"),
		testdbcost.String("from", source), testdbcost.String("strategy", "wal_log"), testdbcost.DB(name))
	conn, err := acquireAdmin(t, pool, adminURL, server.Host, name)
	if err == nil {
		defer conn.release()
		// This diagnostic branch copies the source through WAL instead of copying its files
		// (docs/testing/a-database-a-go-test-creates.md).
		err = create.Statement(func() error {
			return adminExec(conn.Conn, server.Host, "create database "+pgx.Identifier{name}.Sanitize()+from+" strategy wal_log")
		})
	}
	if err == nil {
		t.Cleanup(func() {
			ctx, cancel := DropContext(t)
			defer cancel()
			drop := testdbcost.Start(t, "drop", "testdb.DatabaseOn", testdbcost.String("database", "test"), testdbcost.DB(name))
			conn, err := acquireAdmin(t, pool, adminURL, server.Host, name)
			if err == nil {
				defer conn.release()
				writes := ReadWrites(context.Background(), conn.Conn, DatabaseURL(*server, name), name)
				if drop != nil {
					drop.Set(writes...)
				}
				if err = Drop(ctx, conn.Conn, name, drop); err != nil {
					err = fmt.Errorf("drop the test database on %s: %w", server.Host, err)
				}
			}
			drop.End(err)
			if err != nil {
				t.Fatal(err)
			}
		})
		err = adminExec(conn.Conn, server.Host, WithoutJIT(name))
	}
	create.End(err)
	if err != nil {
		t.Fatal(err)
	}
	return DatabaseURL(*server, name, set...)
}

// Drop drops name on conn, which must be connected to another database and outside a transaction,
// trying again until the drop succeeds or ctx ends. Each attempt ends the database's client
// sessions other than conn's own, then drops the database in a statement of its own. A client can
// connect between the two, as a pool still in use does once its connections were ended: the drop
// then waits up to 5 s for that session to exit (CountOtherDBBackends) and fails with SQLSTATE
// 55006 (object_in_use). On that answer Drop pauses dropPause and makes another attempt, whose
// first statement ends the session that came in late, so such a client does not keep a test
// database on a shared server. Any other error returns at once, naming the statement. A client
// that reconnects between the two statements of every attempt keeps the database until ctx ends:
// Drop then fails naming the database, the attempts that ran, the last 55006 answer and the
// backends still in the database (holdingBackends). Each caller passes the test binary's bound (a
// test's cleanup takes DropContext, and a helper that has no test takes testwait.MainGiveUpAt), so
// such a client fails the drop before go test's alarm rather than holding the binary until it.
//
// The drop is not forced. A forced drop tries to terminate every backend, including autovacuum
// workers. Postgres refuses a forced drop that would terminate an autovacuum worker ("permission
// denied to terminate process", SQLSTATE 42501) to a caller that has neither the SUPERUSER
// attribute nor the privileges of pg_signal_backend, and the login a test makes (the broker's
// storetest newLogin) holds neither. A plain drop sends each autovacuum worker in the database
// SIGTERM itself and waits up to 5 s for other backends to exit (CountOtherDBBackends).
//
// IF EXISTS covers a cleanup that already dropped the database before dropping a role with
// objects in it, such as internal/dispatch/store's dropRoleAfterTestDatabase.
func Drop(ctx context.Context, conn *pgx.Conn, name string, span *testdbcost.Span) error {
	const terminate = "select pg_terminate_backend(pid) from pg_stat_activity" +
		" where datname = $1 and backend_type = 'client backend' and pid <> pg_backend_pid()"
	statement := dropStatement(name)
	// refused is the last drop Postgres answered with objectInUse, backends what the read after it
	// found still in the database, and attempts the attempts begun: what Drop's error names once
	// ctx ends.
	var (
		refused  error
		backends = "not read"
		attempts int
	)
	// failed is the error of the statement what, which failed with err: dropGaveUp's where ctx
	// ended while a refused drop was being tried again, and the statement's own otherwise.
	failed := func(what string, err error) error {
		if refused != nil && ctx.Err() != nil {
			return dropGaveUp(ctx.Err(), refused, attempts, name, backends)
		}
		return fmt.Errorf("%s: %w", what, err)
	}
	for {
		attempts++
		if _, err := conn.Exec(ctx, terminate, name); err != nil {
			return failed(fmt.Sprintf("%s for database %q", terminate, name), err)
		}
		err := span.Statement(func() error {
			_, err := conn.Exec(ctx, statement)
			return err
		})
		if err == nil {
			return nil
		}
		var postgres *pgconn.PgError
		if !errors.As(err, &postgres) || postgres.Code != objectInUse {
			return failed(statement, err)
		}
		refused = err
		if read := holdingBackends(ctx, conn, name); read != "" {
			backends = read
		}
		pause := time.NewTimer(dropPause)
		select {
		case <-ctx.Done():
			pause.Stop()
			return dropGaveUp(ctx.Err(), refused, attempts, name, backends)
		case <-pause.C:
		}
	}
}

// dropStatement is the statement Drop drops name with. A test finds Drop's backend by this text
// in pg_stat_activity, so it takes the text from here rather than keeping a copy.
func dropStatement(name string) string {
	return "drop database if exists " + pgx.Identifier{name}.Sanitize()
}

// objectInUse is Postgres's SQLSTATE 55006 (object_in_use), which a plain drop answers when a
// session of the database has not exited within the 5 s the drop waits for it.
const objectInUse = "55006"

// dropPause is how long Drop waits after a drop Postgres answered with objectInUse before its next
// attempt: the pause of the daemon's testdb.Drop, short beside the 5 s the refused drop has
// already waited.
const dropPause = 250 * time.Millisecond

// holdingBackends names the backends still in the database name, other than conn's own, by pid,
// type, user, state and wait event, for Drop's error once its context ends. It prints no
// statement's text, which can hold a role's password. It answers "" where the read fails, so Drop
// keeps what the last read that succeeded found rather than a cut read's error.
func holdingBackends(ctx context.Context, conn *pgx.Conn, name string) string {
	var backends string
	if err := conn.QueryRow(ctx, `select coalesce(string_agg(
		'pid=' || pid::text || ' type=' || coalesce(backend_type, 'not visible') ||
		' user=' || coalesce(usename, '') || ' state=' || coalesce(state, '') || ' wait=' ||
		coalesce(nullif(coalesce(wait_event_type, '') || '/' || coalesce(wait_event, ''), '/'), 'none'),
		'; ' order by pid), 'none')
		from pg_stat_activity where datname = $1 and pid <> pg_backend_pid()`, name).Scan(&backends); err != nil {
		return ""
	}
	return backends
}

// dropGaveUp is Drop's error once ctx ended (cause) while a drop Postgres answered with
// objectInUse was being tried again: it names the database, the attempts that ran, the last
// refusal and the backends the last read after a refusal found in the database.
func dropGaveUp(cause, refused error, attempts int, name, backends string) error {
	return fmt.Errorf("gave up dropping database %q after %d attempt(s) as its context ended (%w); the last drop answered: %w; backends still in the database: %s",
		name, attempts, cause, refused, backends)
}

// DropContext is the context a test's cleanup hands Drop, whose attempts end only with their
// context. It ends where every wait of t gives up (testwait.GiveUpAt), so a client that never
// stops reconnecting fails the cleanup, naming its backends, before go test's alarm rather than
// holding the binary until it. A cleanup that runs after a wait of its test gave up begins past
// that moment, so the context ends testwait.CleanupShare after the call where that is later, and
// such a cleanup still makes its drop. Under -timeout 0 it has no deadline. The caller cancels it
// once its cleanup is done.
func DropContext(t testing.TB) (context.Context, context.CancelFunc) {
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return context.WithCancel(context.Background())
	}
	if late := time.Now().Add(testwait.CleanupShare); late.After(end) {
		end = late
	}
	return context.WithDeadline(context.Background(), end)
}

// WithoutJIT is the statement that turns JIT off for every session that connects to the database
// name from then on. Dispatch runs on a Cloud SQL for PostgreSQL instance (packages/envoy/infra's
// gcp:Dispatch), and Cloud SQL lists LLVM JIT compilation among the features it does not support
// (https://cloud.google.com/sql/docs/postgres/features, "Unsupported features"); CI's Postgres
// image runs with jit = on. Under jit = on a statement whose estimate passes jit_above_cost
// compiles before it runs, which production never pays: main's closure statement, the oracle of
// internal/dispatch/refs's comparisons, estimates past a million on a fixture of 200 issues and
// spent 445-475 ms of each 453-564 ms run compiling 141 functions, 200 times, most of that
// package's time. The setting is the database's, so it reaches every pool and process a test opens
// there, and it goes with the database: no setting of the server changes. A clone does not copy
// its template's settings, so every database takes it when it is made, a template included, so a
// migration runs as production's does too (docs/testing.md, "A database a Go test creates").
//
// name is the database's name as Postgres holds it: the statement quotes it, so a capital in it
// names that database rather than its lowercase form.
func WithoutJIT(name string) string {
	return "alter database " + pgx.Identifier{name}.Sanitize() + " set jit = off"
}

// NewDatabaseName is prefix, an underscore and eight random bytes in hex: the name of a database a
// test, or a harness, makes of its own on a server others share.
func NewDatabaseName(prefix string) (string, error) {
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", fmt.Errorf("random database name: %w", err)
	}
	return prefix + "_" + hex.EncodeToString(suffix[:]), nil
}

// DatabaseURL is server's URL naming database in every field pgx selects a database by, with each
// of set, a raw key=value query pair, added: its path is replaced by database, and its query loses
// each dbname or database pair, which pgx reads over the path, so a server URL that carried one
// would put every caller in the one database it names, and each pair of a key set names, which
// set's pair replaces (a test's search_path or pool size). Every other pair is kept byte for byte,
// as are the pairs' order and escapes: re-encoding the query (url.Values.Encode) would write a
// space as a plus, which pgx reads as a plus, so an options pair such as
// -c%20statement_timeout%3D5000 would stop connecting. An empty pair is dropped, and set's pairs
// follow the kept ones, in set's order.
func DatabaseURL(server url.URL, database string, set ...string) string {
	replaced := []string{"dbname", "database"}
	for _, pair := range set {
		key, _, _ := strings.Cut(pair, "=")
		if name, err := url.PathUnescape(key); err == nil {
			replaced = append(replaced, name)
		}
	}
	server.Path, server.RawPath = "/"+database, ""
	server.RawQuery = strings.Join(append(otherPairs(server.RawQuery, replaced...), set...), "&")
	return server.String()
}

// otherPairs is the pairs of rawQuery but those whose key, unescaped, is one of names: every other
// pair kept byte for byte and in its order, an empty pair dropped (DatabaseURL says why).
func otherPairs(rawQuery string, names ...string) []string {
	var kept []string
	for _, pair := range strings.Split(rawQuery, "&") {
		if pair == "" {
			continue
		}
		key, _, _ := strings.Cut(pair, "=")
		if name, err := url.PathUnescape(key); err == nil && slices.Contains(names, name) {
			continue
		}
		kept = append(kept, pair)
	}
	return kept
}

// WithConnectDeadline returns databaseURL with connect_timeout set to the whole seconds left until
// t's deadline, the test binary's own (go test's -timeout), less testwait.Margin, rounded down and
// at least 1, in place of any connect_timeout the URL names. pgx bounds the whole of a new
// connection (the dial, the authentication and the server's startup answer) by connect_timeout,
// through pgx.Connect and every pool. A URL that names none has no bound through pgx.Connect,
// which bounds a connect only by the connect_timeout it is given (pgconn's connectPreferred), and
// two minutes in a pgxpool pool, which sets them where its config has none (pgxpool's
// constructor; both at pgx v5.13.0). On a loaded machine Postgres can take longer than two
// minutes to answer a new connection, and a test then failed on its connect, whatever it checked
// (rows-md:101: TestAMachineExchangeOfAnEndedCredentialIsRefused failed after 182.44 s). With the
// binary's deadline less the margin as the bound, a slow server only slows a test, and one that
// never answers fails it on pgx's own error with the margin left for the failure and the test's
// cleanups, as a testwait wait gives up, before go test's alarm would end the binary with neither.
// A shorter connect_timeout in the URL would make the test depend on load again, so it is
// replaced. Where t names no deadline (ConnectEnd says which callers) it is
// NoDeadlineConnectTimeout, two minutes. Every other pair of the query is kept byte for byte
// (otherPairs), as DatabaseURL keeps them, so an options pair still connects. It is WithConnectEnd
// with t's ConnectEnd, and fails t with WithConnectEnd's error, a fixed text that prints nothing of
// the URL, since the URL carries a credential.
func WithConnectDeadline(t testing.TB, databaseURL string) string {
	t.Helper()
	end, bounded := ConnectEnd(t)
	bound, err := WithConnectEnd(databaseURL, end, bounded)
	if err != nil {
		t.Fatal(err)
	}
	return bound
}

// WithConnectEnd is WithConnectDeadline for a caller that has no t, such as a TestMain, which
// names the end its connects must end by instead (testwait.MainGiveUpAt): it returns databaseURL
// with connect_timeout set to the whole seconds left until end (TimeoutUntil), or to
// NoDeadlineConnectTimeout without bounded, in place of any connect_timeout the URL names, and
// keeps every other pair of the query byte for byte. Its error on a URL that does not parse is a
// fixed text that carries nothing of the URL: url.Parse's error quotes the URL, and the error it
// wraps can quote the part of it that holds the password.
func WithConnectEnd(databaseURL string, end time.Time, bounded bool) (string, error) {
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		return "", errors.New("the URL of the test database does not parse")
	}
	parsed.RawQuery = strings.Join(append(otherPairs(parsed.RawQuery, "connect_timeout"), "connect_timeout="+connectTimeout(end, bounded)), "&")
	return parsed.String(), nil
}

// ServerKey is adminURL without its connect_timeout pairs, the server and query a test names apart
// from the bound WithConnectDeadline gives that test's connects, which differs from test to test
// of one binary: the key of a cache a harness keeps per server, such as the broker storetest's
// templates. A URL url.Parse refuses is its own key.
func ServerKey(adminURL string) string {
	parsed, err := url.Parse(adminURL)
	if err != nil {
		return adminURL
	}
	parsed.RawQuery = strings.Join(otherPairs(parsed.RawQuery, "connect_timeout"), "&")
	return parsed.String()
}

// connectTimeout is the connect_timeout WithConnectEnd sets for end, in whole seconds
// (TimeoutUntil), and NoDeadlineConnectTimeout without bounded.
func connectTimeout(end time.Time, bounded bool) string {
	if !bounded {
		return strconv.FormatInt(int64(NoDeadlineConnectTimeout/time.Second), 10)
	}
	return strconv.FormatInt(int64(TimeoutUntil(end)/time.Second), 10)
}

// NoDeadlineConnectTimeout is the connect bound of a connect that no test deadline bounds: two
// minutes, pgxpool's own default (pgxpool/pool.go:291-292 at pgx v5.13.0), which a plain
// pgx.Connect would otherwise not have. A caller with no deadline (ConnectEnd) gets it; the
// longest connect_timeout pgx holds, 9,223,372,036 s, would leave it no bound at all.
const NoDeadlineConnectTimeout = 2 * time.Minute

// ConnectEnd is the moment every connect a test of t's binary makes must end by: the binary's
// deadline (go test's -timeout, the one t.Deadline names for every test of the binary) less
// testwait.Margin. It is false where t names no deadline: a *testing.T under -timeout 0, and a
// testing.TB with no Deadline method, as a benchmark's *testing.B and a fuzz target's *testing.F
// are at Go 1.27.3. A TB that embeds a *testing.T has its Deadline, as storetest's stopsOnFatal
// (pool_hold_test.go) does, and is read as that test is. Nothing inside go test ends a benchmark
// (testing's alarm stops before benchmarks run, and cmd/go sets no kill for -bench), so
// NoDeadlineConnectTimeout is the only bound a benchmark's connect has. Inside a
// synctest bubble it panics, as T.Deadline does there (testing.go:2323-2327 at Go 1.27.3); no
// test that opens a test store runs in one.
func ConnectEnd(t testing.TB) (time.Time, bool) {
	named, ok := t.(interface{ Deadline() (time.Time, bool) })
	if !ok {
		return time.Time{}, false
	}
	deadline, bounded := named.Deadline()
	if !bounded {
		return time.Time{}, false
	}
	return deadline.Add(-testwait.Margin), true
}

// TimeoutUntil is the connect timeout of a connect that begins now and must end by end: the whole
// seconds left, rounded down, and a second where less than one is left (pgx reads 0 as no bound
// at all). A pool that outlives the test that opened it sets it on each new connection as it
// makes it (pgxpool.Config.BeforeConnect), so a connection made late gets what is left then, not
// what was left when the pool was opened.
func TimeoutUntil(end time.Time) time.Duration {
	return time.Duration(max(1, int64(time.Until(end)/time.Second))) * time.Second
}

// AdminPool holds connections for a harness's create, alter and drop statements.
// The caller owns the pool and must keep the admin database and login alive while it is in use,
// including during test cleanup.
type AdminPool struct {
	url  string
	pool *pgxpool.Pool
}

// DatabaseOn works like DatabaseOn, but acquires connections from p instead of opening its own.
func (p *AdminPool) DatabaseOn(t testing.TB, template, prefix string, set ...string) string {
	t.Helper()
	return databaseOn(t, p.pool, p.url, template, prefix, set...)
}

// Close closes the admin pool after every database it made has been dropped.
func (p *AdminPool) Close() { p.pool.Close() }

// Pool is the pool itself, for a harness that runs statements of its own on it (Dispatch's
// storetest, whose admin pool OpenAdminPoolConfiguredForTest opens).
func (p *AdminPool) Pool() *pgxpool.Pool { return p.pool }

// OpenAdminPool opens a pool of up to four connections to adminURL.
func OpenAdminPool(adminURL string) (*AdminPool, error) {
	return OpenAdminPoolConfiguredForTest(adminURL, nil)
}

// OpenAdminPoolConfiguredForTest is OpenAdminPool with configure's change to the configuration it
// builds, made after its own settings and before the pool opens, and so before its first acquire;
// with a nil configure it is OpenAdminPool. A harness gives it its own settings and the copy policy
// of a set-and-unset copy (PingEveryAcquireForTest), so the admin pool pings on every acquire in
// both copies alike.
func OpenAdminPoolConfiguredForTest(adminURL string, configure func(*pgxpool.Config)) (*AdminPool, error) {
	server, err := url.Parse(adminURL)
	if err != nil {
		return nil, fmt.Errorf("the admin URL does not parse")
	}
	// Leave the dialer unbounded until BeforeConnect sets the timeout for the whole
	// connection attempt. Otherwise ParseConfig can shorten the dial via PGCONNECT_TIMEOUT.
	server.RawQuery = strings.Join(append(otherPairs(server.RawQuery, "connect_timeout"), "connect_timeout=0"), "&")
	config, err := pgxpool.ParseConfig(server.String())
	if err != nil {
		return nil, fmt.Errorf("the admin connection settings are invalid")
	}
	config.MaxConns = 4
	config.MinConns, config.MinIdleConns = 0, 0
	config.BeforeConnect = func(ctx context.Context, conn *pgx.ConnConfig) error {
		// pgxpool may keep opening a connection after Acquire returns. Pass the end as a
		// context value so the constructor can read it even after cancellation is detached.
		conn.ConnectTimeout = NoDeadlineConnectTimeout
		if end, ok := ctx.Value(adminConnectEndKey{}).(time.Time); ok {
			conn.ConnectTimeout = TimeoutUntil(end)
		}
		return nil
	}
	if configure != nil {
		configure(config)
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		return nil, err
	}
	return &AdminPool{url: adminURL, pool: pool}, nil
}

// PingEveryAcquireForTest is the change both copies of a set-and-unset scenario
// (packages/envoy/testdbcost/setunset) make to the configuration of each pool they open for the
// helpers the scenario compares, before the pool opens (OpenAdminPoolConfiguredForTest,
// testpool.NewPoolConfiguredForTest): a ShouldPing that answers true, so the pool pings each
// connection it hands out on every acquire, a connection just made included. A pool with no
// ShouldPing pings a connection only where it sat idle more than a second (pgxpool/pool.go at pgx
// v5.13.0), so whether an acquire sends a ping (`-- ping`) turns on how long its connection waited,
// which each copy's timing decides. With every acquire pinging, the pings follow the acquires, in
// both copies alike, and the comparison still reads each one. Every pool outside the copies keeps
// its own policy: nil stays nil.
func PingEveryAcquireForTest(config *pgxpool.Config) {
	config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return true }
}

type adminConnectEndKey struct{}

type adminConn struct {
	*pgx.Conn
	pooled *pgxpool.Conn
}

func (c adminConn) release() {
	if c.pooled != nil {
		c.pooled.Release()
	} else {
		c.Close(context.Background())
	}
}

// acquireAdmin answers a connection to adminURL for the create, alter or drop of the database
// name: one of pool's where pool is not nil, else one of its own. Its error names host and name,
// never adminURL, which carries a credential.
func acquireAdmin(t testing.TB, pool *pgxpool.Pool, adminURL, host, name string) (adminConn, error) {
	ctx := context.Background()
	timeout := NoDeadlineConnectTimeout
	end, bounded := ConnectEnd(t)
	if bounded {
		timeout = TimeoutUntil(end)
	}
	if pool != nil {
		if bounded {
			ctx = context.WithValue(ctx, adminConnectEndKey{}, end)
		}
		wait, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		conn, err := pool.Acquire(wait)
		if err != nil {
			return adminConn{}, fmt.Errorf("acquire an admin connection for database %s: %w", name, pgdsn.ConnectError("admin URL", adminURL, err))
		}
		return adminConn{Conn: conn.Conn(), pooled: conn}, nil
	}
	config, err := pgx.ParseConfig(adminURL)
	if err != nil {
		return adminConn{}, fmt.Errorf("invalid admin connection settings for the Postgres server at %s for database %s", host, name)
	}
	config.ConnectTimeout = timeout
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return adminConn{}, fmt.Errorf("get an admin connection for database %s: %w", name, pgdsn.ConnectError("admin URL", adminURL, err))
	}
	return adminConn{Conn: conn}, nil
}

// adminExec runs one statement on conn: neither create database nor drop database may run inside
// a transaction or against the database it names. host is that server's host, which its error
// names in place of the admin URL, which carries a credential.
func adminExec(conn *pgx.Conn, host, statement string) error {
	if _, err := conn.Exec(context.Background(), statement); err != nil {
		return fmt.Errorf("%s on %s: %w", statement, host, err)
	}
	return nil
}

// Querier is the admin handle ReadWrites reads on: a *pgx.Conn or a pgx pool.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// writesPoll and writesWait are how often, and for how long at most, ReadWrites polls for the
// database's backends to end before it reads what they wrote; writesBound bounds the whole read,
// its connect to the database included.
const (
	writesPoll  = 10 * time.Millisecond
	writesWait  = 2 * time.Second
	writesBound = 10 * time.Second
)

// ReadWrites reads what name, a test's database, took in writes, as attributes of its drop span,
// before the drop: DatabaseOn's and storetest's (goDrop). admin is a connection to another database
// of the server, and databaseURL names name itself.
//
//   - backends_left: the backends still attached once it has polled pg_stat_activity every
//     writesPoll for writesWait at most, 0 normally. A backend writes its statistics before it
//     leaves pg_stat_activity, so once none is left the counters below hold every write.
//   - tuples_inserted, tuples_updated, tuples_deleted: pg_stat_database's counters, read on admin.
//     A new database's start at zero. A row written into a catalog counts, so a table the test
//     creates reads as inserts.
//   - sequence_blocks: the blocks of the database's sequences read or hit, read on a connection of
//     its own to databaseURL, closed before it returns. A nextval moves a sequence in place, which
//     no tuple counter counts, but it touches the sequence's block.
//
// A read that fails records writes = "not read: <why>" beside what it read before, and the caller
// drops the database as it would have.
//
// Diagnostic only (a branch that never merges): callers read in both recorder modes and attach
// the attributes only where a span records. The current set-and-unset scenarios compare these
// statements too, with none omitted. This census classifies tests, not a timing cut: its reads
// add work and are no saving.
func ReadWrites(ctx context.Context, admin Querier, databaseURL, name string) []testdbcost.Attr {
	ctx, cancel := context.WithTimeout(ctx, writesBound)
	defer cancel()
	var left int64
	for waited := time.Now(); ; time.Sleep(writesPoll) {
		if err := admin.QueryRow(ctx, "select count(*) from pg_stat_activity where datname = $1", name).Scan(&left); err != nil {
			return []testdbcost.Attr{notRead("count the backends", err)}
		}
		if left == 0 || time.Since(waited) >= writesWait {
			break
		}
	}
	attrs := []testdbcost.Attr{testdbcost.Int64("backends_left", left)}
	var inserted, updated, deleted int64
	if err := admin.QueryRow(ctx, "select tup_inserted, tup_updated, tup_deleted from pg_stat_database where datname = $1",
		name).Scan(&inserted, &updated, &deleted); err != nil {
		return append(attrs, notRead("read pg_stat_database", err))
	}
	attrs = append(attrs, testdbcost.Int64("tuples_inserted", inserted), testdbcost.Int64("tuples_updated", updated),
		testdbcost.Int64("tuples_deleted", deleted))
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return append(attrs, notRead("connect to the database", err))
	}
	var blocks int64
	err = conn.QueryRow(ctx, "select coalesce(sum(blks_hit + blks_read), 0)::bigint from pg_statio_all_sequences").Scan(&blocks)
	if closed := conn.Close(ctx); err == nil {
		err = closed
	}
	if err != nil {
		return append(attrs, notRead("read pg_statio_all_sequences", err))
	}
	return append(attrs, testdbcost.Int64("sequence_blocks", blocks))
}

// notRead is the attribute a failed ReadWrites records: what it was doing and the error.
func notRead(step string, err error) testdbcost.Attr {
	return testdbcost.String("writes", "not read: "+step+": "+err.Error())
}

// readingBound bounds a reading of a server's counters, connect included (ServerReading).
const readingBound = 5 * time.Second

// ServerReading reads the checkpoint counters and the WAL insertion position of a Postgres server
// the test started itself, at serverURL, and records them as phase through
// testdbcost.ServerReading: "before" once the server takes connections, "after" before the test
// stops it, so the reader puts the checkpoints and the log the test made there on that server, by
// its instance id ("own:<testdbcost.InstanceID>"), never on the CI service a job's variables name.
// It runs testdbcost's ProbeQuery, IdentityQuery and the CountersQuery the probe chooses on a
// connection of its own, within readingBound. A reading it could not take records its fixed reason
// (testdbcost.UnreadTimeout where the bound ran out, UnreadConnectFailed for any other failure),
// under the server "own:unread" where the server never named itself. Where nothing records
// (testdbcost.Recording), it returns at once and opens no connection: the reading is only for the
// record. It never fails t: no test's result depends on the record.
func ServerReading(t testing.TB, serverURL, phase string) {
	if !testdbcost.Recording() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), readingBound)
	defer cancel()
	server, read := "own:unread", testdbcost.Counters{}
	readStart := time.Now()
	err := readCounters(ctx, serverURL, &read)
	readEnd := time.Now()
	switch {
	case err == nil:
		server = "own:" + read.InstanceID
	case ctx.Err() != nil:
		read = testdbcost.Counters{Unread: testdbcost.UnreadTimeout}
	default:
		read = testdbcost.Counters{Unread: testdbcost.UnreadConnectFailed}
	}
	read.ReadStart = testdbcost.UnixSeconds(readStart)
	read.ReadEnd = testdbcost.UnixSeconds(readEnd)
	testdbcost.ServerReading(t, server, phase, read)
}

// readCounters fills read from the server at serverURL, as ServerReading says.
func readCounters(ctx context.Context, serverURL string, read *testdbcost.Counters) error {
	conn, err := pgx.Connect(ctx, serverURL)
	if err != nil {
		return err
	}
	// Close sends the server its goodbye within what is left of the bound, and closes the socket
	// whether or not that is sent.
	defer conn.Close(ctx)
	var checkpointer, numDone bool
	if err := conn.QueryRow(ctx, testdbcost.ProbeQuery).Scan(&read.ServerVersionNum, &checkpointer, &numDone); err != nil {
		return err
	}
	var started, dataDir string
	if err := conn.QueryRow(ctx, testdbcost.IdentityQuery).Scan(&read.SystemIdentifier, &started, &dataDir, &read.ServerVersion); err != nil {
		return err
	}
	read.InstanceID = testdbcost.InstanceID(read.SystemIdentifier, started, dataDir)
	read.Source = testdbcost.SourceBgwriter
	if checkpointer {
		read.Source = testdbcost.SourceCheckpointer
	}
	return conn.QueryRow(ctx, testdbcost.CountersQuery(checkpointer, numDone)).Scan(&read.NumTimed, &read.NumRequested,
		&read.NumDone, &read.WriteTime, &read.SyncTime, &read.BuffersWritten, &read.StatsReset, &read.WALInsertLSN)
}
