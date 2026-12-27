package testdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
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
)

func Endpoint(adminURL string) string {
	config, err := pgconn.ParseConfig(adminURL)
	if err != nil || config.Host == "" {
		return ""
	}
	return net.JoinHostPort(config.Host, strconv.FormatUint(uint64(config.Port), 10))
}

func DatabaseOn(t testing.TB, adminURL, template, prefix string, set ...string) string {
	t.Helper()
	return databaseOn(t, nil, adminURL, template, prefix, set...)
}

func databaseOn(t testing.TB, pool *pgxpool.Pool, adminURL, template, prefix string, set ...string) string {
	t.Helper()
	adminURL = WithConnectDeadline(t, adminURL)
	server, err := url.Parse(adminURL)
	if err != nil {
		t.Fatal("the admin URL of the Postgres server does not parse")
	}
	name, err := NewDatabaseName(prefix)
	if err != nil {
		t.Fatal(err)
	}
	conn := acquireAdmin(t, pool, adminURL, server.Host, name)
	defer conn.release()
	create(t, conn.Conn, server.Host, template, name)
	t.Cleanup(func() { drop(t, pool, adminURL, server.Host, name) })
	adminExec(t, conn.Conn, server.Host, WithoutJIT(name))
	return DatabaseURL(*server, name, set...)
}

func create(t testing.TB, conn *pgx.Conn, host, template, name string) {
	t.Helper()
	from := ""
	if template != "" {
		from = " template " + pgx.Identifier{template}.Sanitize()
	}
	adminExec(t, conn, host, "create database "+pgx.Identifier{name}.Sanitize()+from+" strategy file_copy")
}

func drop(t testing.TB, pool *pgxpool.Pool, adminURL, host, name string) {
	t.Helper()
	ctx, cancel := DropContext(t)
	defer cancel()
	conn := acquireAdmin(t, pool, adminURL, host, name)
	defer conn.release()
	if err := Drop(ctx, conn.Conn, name); err != nil {
		t.Fatalf("drop the test database on %s: %v", host, err)
	}
}

func Drop(ctx context.Context, conn *pgx.Conn, name string) error {
	const terminate = "select pg_terminate_backend(pid) from pg_stat_activity" +
		" where datname = $1 and backend_type = 'client backend' and pid <> pg_backend_pid()"
	statement := dropStatement(name)
	defer Cost("drop database", name, time.Now(), "")
	var (
		refused  error
		backends = "not read"
		attempts int
	)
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
		_, err := conn.Exec(ctx, statement)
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

func dropStatement(name string) string {
	return "drop database if exists " + pgx.Identifier{name}.Sanitize()
}

const objectInUse = "55006"

const dropPause = 250 * time.Millisecond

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

func dropGaveUp(cause, refused error, attempts int, name, backends string) error {
	return fmt.Errorf("gave up dropping database %q after %d attempt(s) as its context ended (%w); the last drop answered: %w; backends still in the database: %s",
		name, attempts, cause, refused, backends)
}

func DropContext(t testing.TB) (context.Context, context.CancelFunc) {
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return context.WithCancel(context.Background())
	}
	if late := time.Now().Add(testwait.CleanupShare()); late.After(end) {
		end = late
	}
	return context.WithDeadline(context.Background(), end)
}

func WithoutJIT(name string) string {
	return "alter database " + pgx.Identifier{name}.Sanitize() + " set jit = off"
}

// WithRoleStatementTimeout is the statement that gives the role of the login that runs it a
// default statement_timeout of d, in whole milliseconds, for every session of that role on the
// database name from then on: Dispatch's migration 20261224031500_role_statement_timeout gives the
// server's role its default in its own database the same way (store.RoleStatementTimeout). It
// names the role current_user, so the connection that runs it signs in as the login the test's own
// sessions use, as an admin connection to the same server does. A copy of a database keeps none of
// its role settings, so a harness that gives its databases the default runs it on each database it
// makes, beside WithoutJIT. DatabaseOn does not: a database a test makes there starts with no
// statement_timeout of its role's, so a test can read what a migration gives it.
func WithRoleStatementTimeout(name string, d time.Duration) string {
	return "alter role current_user in database " + name + " set statement_timeout = '" + strconv.FormatInt(d.Milliseconds(), 10) + "ms'"
}

// Warm runs statements once on connection, a *pgx.Conn or a *pgxpool.Conn, in a transaction that
// turns its own statement_timeout off and then rolls back, and fails t if one fails. pgx prepares
// a statement new to a connection in a round trip of its own, under the session's default
// statement_timeout and before a batch that lifts that default runs, so on a loaded runner the
// prepare alone can pass a short role default (WithRoleStatementTimeout). A test that times
// statements under such a default warms each connection it times them on: pgx keys a prepared
// statement by its text, so statements sends the texts the timed run sends.
func Warm(t testing.TB, connection interface {
	Begin(context.Context) (pgx.Tx, error)
}, statements func(context.Context, pgx.Tx) error) {
	t.Helper()
	ctx := context.Background()
	tx, err := connection.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the warm-up: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `select set_config('statement_timeout', '0', true)`); err != nil {
		t.Fatalf("turn the warm-up's statement_timeout off: %v", err)
	}
	if err := statements(ctx, tx); err != nil {
		t.Fatalf("run the statements once to prepare them: %v", err)
	}
}

// ExecSetupMaintenance runs statement, a VACUUM or an ANALYZE that a test's setup runs over the rows
// it wrote, on a session of its own with statement_timeout off, then closes that session with a
// fresh 5 s bound, as dispatch-seed's vacuum does. It is for maintenance in a test's setup, never
// for a statement the test measures: the role's default (WithRoleStatementTimeout, and Dispatch's
// store.RoleStatementTimeout) bounds every statement a test database's role sends, and a vacuum or
// an analyze of a large corpus on a loaded runner can pass it. VACUUM runs in no transaction, so a
// transaction-local statement_timeout cannot lift it. The session is a connection taken out of
// pool (pgxpool's Hijack) and closed, so no connection the pool keeps holds the override, and a
// harness that records the connections a pool hands out sees it closed: storetest waits for the
// backend of each one a Fill took out and closed, where a connection opened beside the pool would
// read as a session the Fill left on its template. ctx still cancels the statement. pool is a
// *pgxpool.Pool or Dispatch's *store.Pool: this package imports no store, so store's own tests call
// it too. It waits for a free connection as any Acquire does, so a caller holds none of a full pool's
// connections when it calls.
func ExecSetupMaintenance(ctx context.Context, pool interface {
	Acquire(context.Context) (*pgxpool.Conn, error)
}, statement string) error {
	held, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("take a session for %q: %w", statement, err)
	}
	connection := held.Hijack()
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = connection.Close(closeCtx)
	}()
	if _, err := connection.Exec(ctx, `set statement_timeout = 0`); err != nil {
		return fmt.Errorf("turn the statement_timeout off for %q: %w", statement, err)
	}
	_, err = connection.Exec(ctx, statement)
	return err
}

func NewDatabaseName(prefix string) (string, error) {
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", fmt.Errorf("random database name: %w", err)
	}
	return prefix + "_" + hex.EncodeToString(suffix[:]), nil
}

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

func WithConnectDeadline(t testing.TB, databaseURL string) string {
	t.Helper()
	end, bounded := ConnectEnd(t)
	bound, err := WithConnectEnd(databaseURL, end, bounded)
	if err != nil {
		t.Fatal(err)
	}
	return bound
}

func WithConnectEnd(databaseURL string, end time.Time, bounded bool) (string, error) {
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		return "", errors.New("the URL of the test database does not parse")
	}
	parsed.RawQuery = strings.Join(append(otherPairs(parsed.RawQuery, "connect_timeout"), "connect_timeout="+connectTimeout(end, bounded)), "&")
	return parsed.String(), nil
}

func ServerKey(adminURL string) string {
	parsed, err := url.Parse(adminURL)
	if err != nil {
		return adminURL
	}
	parsed.RawQuery = strings.Join(otherPairs(parsed.RawQuery, "connect_timeout"), "&")
	return parsed.String()
}

func connectTimeout(end time.Time, bounded bool) string {
	if !bounded {
		return strconv.FormatInt(int64(NoDeadlineConnectTimeout/time.Second), 10)
	}
	return strconv.FormatInt(int64(TimeoutUntil(end)/time.Second), 10)
}

const NoDeadlineConnectTimeout = 2 * time.Minute

func ConnectEnd(t testing.TB) (time.Time, bool) {
	if _, ok := t.(interface{ Deadline() (time.Time, bool) }); !ok {
		return time.Time{}, false
	}
	return testwait.GiveUpAt(t)
}

func TimeoutUntil(end time.Time) time.Duration {
	return time.Duration(max(1, int64(time.Until(end)/time.Second))) * time.Second
}

type AdminPool struct {
	url  string
	pool *pgxpool.Pool
}

func (p *AdminPool) DatabaseOn(t testing.TB, template, prefix string, set ...string) string {
	t.Helper()
	return databaseOn(t, p.pool, p.url, template, prefix, set...)
}

// Create makes a copy of template, with JIT off, and answers its name. Nothing drops the copy: Drop
// does, when its caller has no more use for it.
func (p *AdminPool) Create(t testing.TB, template, prefix string) string {
	t.Helper()
	name, err := NewDatabaseName(prefix)
	if err != nil {
		t.Fatal(err)
	}
	p.Do(t, name, func(conn *pgx.Conn, host string) {
		create(t, conn, host, template, name)
		adminExec(t, conn, host, WithoutJIT(name))
	})
	return name
}

// Drop drops the database name, ending the sessions still in it.
func (p *AdminPool) Drop(t testing.TB, name string) {
	t.Helper()
	adminURL := WithConnectDeadline(t, p.url)
	drop(t, p.pool, adminURL, hostOf(adminURL), name)
}

// Do runs use on one of the pool's connections, taken for the database name.
func (p *AdminPool) Do(t testing.TB, name string, use func(conn *pgx.Conn, host string)) {
	t.Helper()
	adminURL := WithConnectDeadline(t, p.url)
	host := hostOf(adminURL)
	conn := acquireAdmin(t, p.pool, adminURL, host, name)
	defer conn.release()
	use(conn.Conn, host)
}

func hostOf(adminURL string) string {
	server, err := url.Parse(adminURL)
	if err != nil {
		return ""
	}
	return server.Host
}

func (p *AdminPool) Close() { p.pool.Close() }

func OpenAdminPool(adminURL string) (*AdminPool, error) {
	server, err := url.Parse(adminURL)
	if err != nil {
		return nil, fmt.Errorf("the admin URL does not parse")
	}
	server.RawQuery = strings.Join(append(otherPairs(server.RawQuery, "connect_timeout"), "connect_timeout=0"), "&")
	config, err := pgxpool.ParseConfig(server.String())
	if err != nil {
		return nil, fmt.Errorf("the admin connection settings are invalid")
	}
	config.MaxConns = 4
	config.MinConns, config.MinIdleConns = 0, 0
	config.BeforeConnect = func(ctx context.Context, conn *pgx.ConnConfig) error {
		conn.ConnectTimeout = NoDeadlineConnectTimeout
		if end, ok := ctx.Value(adminConnectEndKey{}).(time.Time); ok {
			conn.ConnectTimeout = TimeoutUntil(end)
		}
		return nil
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		return nil, err
	}
	return &AdminPool{url: adminURL, pool: pool}, nil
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

func acquireAdmin(t testing.TB, pool *pgxpool.Pool, adminURL, host, name string) adminConn {
	t.Helper()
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
		began := time.Now()
		conn, err := pool.Acquire(wait)
		Cost("acquire", name, began, "")
		if err != nil {
			t.Fatalf("acquire an admin connection for database %s: %v", name, pgdsn.ConnectError("admin URL", adminURL, err))
		}
		return adminConn{Conn: conn.Conn(), pooled: conn}
	}
	config, err := pgx.ParseConfig(adminURL)
	if err != nil {
		t.Fatalf("invalid admin connection settings for the Postgres server at %s for database %s", host, name)
	}
	config.ConnectTimeout = timeout
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("get an admin connection for database %s: %v", name, pgdsn.ConnectError("admin URL", adminURL, err))
	}
	return adminConn{Conn: conn}
}

func adminExec(t testing.TB, conn *pgx.Conn, host, statement string) {
	t.Helper()
	defer Cost(strings.Join(strings.Fields(statement)[:2], " "), strings.Fields(statement)[2], time.Now(), "")
	if _, err := conn.Exec(context.Background(), statement); err != nil {
		t.Fatalf("%s on %s: %v", statement, host, err)
	}
}
