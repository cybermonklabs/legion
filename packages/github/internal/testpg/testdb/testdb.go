// Package testdb gives each test of this module a Postgres database of its own on the server
// LEGION_TEST_PG_DSN names: an empty one (Database), or a file copy of a template the package
// migrated once (Template). Every database it makes runs with JIT off, as production's Cloud SQL
// database does (docs/testing/a-database-a-go-test-creates.md).
package testdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/testpool"
)

// DSNVariable names the server the tests run against: a URL naming its admin database.
const DSNVariable = "LEGION_TEST_PG_DSN"

// Server is the URL DSNVariable names. Under go test without it the test skips; under bazel test it
// fails, since there the target's postgres service sets it and an unset variable means the target
// declares no service.
func Server(t testing.TB) string {
	t.Helper()
	dsn, problem, fatal := serverURL(os.LookupEnv)
	switch {
	case fatal:
		t.Fatal(problem)
	case problem != "":
		t.Skip(problem)
	}
	return dsn
}

func serverURL(lookup func(string) (string, bool)) (dsn, problem string, fatal bool) {
	if dsn, ok := lookup(DSNVariable); ok && dsn != "" {
		return dsn, "", false
	}
	if target, ok := lookup("TEST_TARGET"); ok && target != "" {
		return "", DSNVariable + ` is unset under bazel test: give the target services = ["postgres"]`, true
	}
	return "", DSNVariable + " is unset: set it to a URL of a PostgreSQL 18 server's admin database, never a database that holds data", false
}

// Database makes an empty database for t, dropped when t ends, and returns its URL.
func Database(t testing.TB, prefix string) string {
	t.Helper()
	return copyFor(t, Server(t), prefix, "template1")
}

// Pool opens a pool on databaseURL, sized as every test pool of the repository is
// (github.com/sjawhar/envoy/testpool), and closes it when t ends, before the database's drop.
func Pool(t testing.TB, databaseURL string) *pgxpool.Pool {
	t.Helper()
	pool, err := testpool.NewPool(context.Background(), databaseURL)
	if err != nil {
		t.Fatalf("open a pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// WithoutJIT is the statement that turns JIT off for every later session of the database name.
func WithoutJIT(name string) string {
	return "alter database " + pgx.Identifier{name}.Sanitize() + " set jit = off"
}

// Template is a database a package migrates once, which Clone copies for each test. The package's
// TestMain runs its tests through Main, which names the migration and drops the template when they
// end. The zero value is ready for Main.
type Template struct {
	mu      sync.Mutex
	prefix  string
	migrate func(context.Context, *pgxpool.Pool) error
	running bool
	built   bool
	server  string
	name    string
	err     error
}

// Clone makes a file copy of the template for t, named prefix and a random suffix and dropped when
// t ends, and returns its URL. The first Clone of a run builds the template.
func (tp *Template) Clone(t testing.TB, prefix string) string {
	t.Helper()
	tp.mu.Lock()
	running, templatePrefix := tp.running, tp.prefix
	tp.mu.Unlock()
	if !running {
		t.Fatal("the template has no Main running: the package's TestMain must run its tests through Template.Main, which drops the template")
	}
	server := Server(t)
	template, err := tp.template(server)
	if err != nil {
		t.Fatalf("build the template %s: %v", templatePrefix, err)
	}
	return copyFor(t, server, prefix, template)
}

func (tp *Template) template(server string) (string, error) {
	tp.mu.Lock()
	defer tp.mu.Unlock()
	if !tp.built {
		tp.built = true
		tp.server = server
		tp.name, tp.err = tp.build()
	}
	return tp.name, tp.err
}

func (tp *Template) build() (string, error) {
	name, err := newName(tp.prefix + "_template")
	if err != nil {
		return "", err
	}
	ctx := context.Background()
	if err := create(ctx, tp.server, name, "template1"); err != nil {
		return "", err
	}
	target, err := databaseURL(tp.server, name)
	if err != nil {
		return name, err
	}
	pool, err := testpool.NewPool(ctx, target)
	if err != nil {
		return name, err
	}
	defer pool.Close()
	return name, tp.migrate(ctx, pool)
}

// Main runs the package's tests through run and then drops the template, named prefix, _template
// and a random suffix. A drop that fails fails the run, so no template is left on the server in
// silence. migrate builds the template's schema and rows through pool, which Template closes
// afterwards, since Postgres copies no database that has a session; it runs at the first Clone, and
// never when no test clones.
func (tp *Template) Main(prefix string, migrate func(ctx context.Context, pool *pgxpool.Pool) error, run func() int) int {
	tp.mu.Lock()
	tp.prefix, tp.migrate, tp.running = prefix, migrate, true
	tp.mu.Unlock()
	code := run()
	tp.mu.Lock()
	defer tp.mu.Unlock()
	tp.running = false
	if tp.name == "" {
		return code
	}
	ctx, cancel := context.WithDeadline(context.Background(), templateDropEnd(processStart, testTimeout(), time.Now()))
	defer cancel()
	if err := dropDatabase(ctx, tp.server, tp.name); err != nil {
		fmt.Fprintf(os.Stderr, "testdb: drop the template %s: %v\n", tp.name, err)
		return max(code, 1)
	}
	return code
}

// copyFor makes a database for t as a copy of template, dropped when t ends, and returns its URL.
func copyFor(t testing.TB, server, prefix, template string) string {
	t.Helper()
	name, err := newName(prefix)
	if err != nil {
		t.Fatal(err)
	}
	target, err := databaseURL(server, name)
	if err != nil {
		t.Fatal(err)
	}
	if err := create(t.Context(), server, name, template); err != nil {
		t.Fatalf("make the database %s as a copy of %s: %v", name, template, err)
	}
	t.Cleanup(func() { drop(t, server, name) })
	return target
}

var prefixShape = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func newName(prefix string) (string, error) {
	if !prefixShape.MatchString(prefix) {
		return "", fmt.Errorf("the database prefix %q is not lowercase letters, digits and underscores", prefix)
	}
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	return prefix + "_" + hex.EncodeToString(random[:]), nil
}

// create makes name as a file copy of template with JIT off, or leaves no database: a copy through
// the write-ahead log writes every page of its source (docs/testing/a-database-a-go-test-creates.md).
func create(ctx context.Context, server, name, template string) error {
	conn, err := admin(ctx, server)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	return createOn(ctx, conn, server, name, template)
}

// execer is the admin connection createOn runs its statements on. It is an interface, not a
// *pgx.Conn, so a test can fail the JIT setting after the database exists.
type execer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

// createOn is create on an open admin connection. A database whose JIT setting fails is dropped.
func createOn(ctx context.Context, conn execer, server, name, template string) error {
	if _, err := conn.Exec(ctx, "create database "+pgx.Identifier{name}.Sanitize()+" template "+pgx.Identifier{template}.Sanitize()+" strategy file_copy"); err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, WithoutJIT(name)); err != nil {
		return errors.Join(err, dropAfterFailure(server, name))
	}
	return nil
}

// dropAfterFailure drops a database create could not finish, within dropBound: its caller's
// context may be the one that ended.
func dropAfterFailure(server, name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), dropBound)
	defer cancel()
	return dropDatabase(ctx, server, name)
}

const (
	// dropBound bounds a drop that no test deadline bounds.
	dropBound = 2 * time.Minute
	// dropMargin is how long before go test would end the binary a drop gives up, leaving the
	// failure time to be reported.
	dropMargin = 10 * time.Second
)

// processStart stands for the moment cmd/go started this test binary, from which it counts the
// binary's -timeout.
var processStart = time.Now()

func drop(t testing.TB, server, name string) {
	deadline, hasDeadline := time.Time{}, false
	if deadliner, ok := t.(interface{ Deadline() (time.Time, bool) }); ok {
		deadline, hasDeadline = deadliner.Deadline()
	}
	ctx, cancel := context.WithDeadline(context.Background(), dropEnd(time.Now(), deadline, hasDeadline))
	defer cancel()
	if err := dropDatabase(ctx, server, name); err != nil {
		t.Errorf("drop the database %s: %v", name, err)
	}
}

// dropEnd is when a test's drop gives up: dropMargin before the binary's deadline, where go test's
// alarm ends it, or at that deadline when less is left; under -timeout 0, dropBound from now.
func dropEnd(now, deadline time.Time, hasDeadline bool) time.Time {
	if !hasDeadline {
		return now.Add(dropBound)
	}
	if end := deadline.Add(-dropMargin); end.After(now) {
		return end
	}
	return deadline
}

// templateDropEnd is when the drop after every test gives up. go test's alarm stops when the tests
// return, and cmd/go ends the binary a minute past its -timeout; under -timeout 0 nothing ends it,
// so dropBound from now bounds the drop.
func templateDropEnd(start time.Time, timeout time.Duration, now time.Time) time.Time {
	if timeout <= 0 {
		return now.Add(dropBound)
	}
	return start.Add(timeout + time.Minute - dropMargin)
}

// testTimeout is the binary's -timeout, 0 where it has none.
func testTimeout() time.Duration {
	if f := flag.Lookup("test.timeout"); f != nil {
		if getter, ok := f.Value.(flag.Getter); ok {
			if timeout, ok := getter.Get().(time.Duration); ok {
				return timeout
			}
		}
	}
	return 0
}

// dropDatabase drops name, ending its sessions, and tries again while Postgres refuses because a
// session it could not end (an autovacuum worker, to a login without that privilege) is still in it.
func dropDatabase(ctx context.Context, server, name string) error {
	conn, err := admin(ctx, server)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	for {
		_, err := conn.Exec(ctx, "drop database if exists "+pgx.Identifier{name}.Sanitize()+" with (force)")
		var pgErr *pgconn.PgError
		if err == nil || !errors.As(err, &pgErr) || (pgErr.Code != "55006" && pgErr.Code != "42501") {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w (last refusal: %v)", ctx.Err(), err)
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func admin(ctx context.Context, server string) (*pgx.Conn, error) {
	config, err := pgxpool.ParseConfig(server)
	if err != nil {
		return nil, err
	}
	return pgx.ConnectConfig(ctx, config.ConnConfig)
}

// databaseURL is server with its database replaced by name. Every other query pair stays byte for
// byte: re-encoding the query would write a space as a plus, which pgx reads as a plus.
func databaseURL(server, name string) (string, error) {
	u, err := url.Parse(server)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		return "", errors.New(DSNVariable + " is not a postgres:// URL")
	}
	u.Path = "/" + name
	var kept []string
	for _, pair := range strings.Split(u.RawQuery, "&") {
		key, _, _ := strings.Cut(pair, "=")
		if key, err := url.QueryUnescape(key); pair == "" || (err == nil && (key == "dbname" || key == "database")) {
			continue
		}
		kept = append(kept, pair)
	}
	u.RawQuery = strings.Join(kept, "&")
	return u.String(), nil
}
