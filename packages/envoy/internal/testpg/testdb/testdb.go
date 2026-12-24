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
	from := ""
	if template != "" {
		from = " template " + pgx.Identifier{template}.Sanitize()
	}
	conn := acquireAdmin(t, pool, adminURL, server.Host, name)
	defer conn.release()
	adminExec(t, conn.Conn, server.Host, "create database "+pgx.Identifier{name}.Sanitize()+from+" strategy file_copy")
	t.Cleanup(func() {
		ctx, cancel := DropContext(t)
		defer cancel()
		conn := acquireAdmin(t, pool, adminURL, server.Host, name)
		defer conn.release()
		if err := Drop(ctx, conn.Conn, name); err != nil {
			t.Fatalf("drop the test database on %s: %v", server.Host, err)
		}
	})
	adminExec(t, conn.Conn, server.Host, WithoutJIT(name))
	return DatabaseURL(*server, name, set...)
}

func Drop(ctx context.Context, conn *pgx.Conn, name string) error {
	const terminate = "select pg_terminate_backend(pid) from pg_stat_activity" +
		" where datname = $1 and backend_type = 'client backend' and pid <> pg_backend_pid()"
	statement := dropStatement(name)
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
	if late := time.Now().Add(testwait.CleanupShare); late.After(end) {
		end = late
	}
	return context.WithDeadline(context.Background(), end)
}

func WithoutJIT(name string) string {
	return "alter database " + pgx.Identifier{name}.Sanitize() + " set jit = off"
}

func WithRoleStatementTimeout(name string, d time.Duration) string {
	return "alter role current_user in database " + name + " set statement_timeout = '" + strconv.FormatInt(d.Milliseconds(), 10) + "ms'"
}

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
		conn, err := pool.Acquire(wait)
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
	if _, err := conn.Exec(context.Background(), statement); err != nil {
		t.Fatalf("%s on %s: %v", statement, host, err)
	}
}
