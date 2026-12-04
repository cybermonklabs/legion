package dispatchstack

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// testServerAdmin is a connection to the postgres database of the server DISPATCH_TEST_DATABASE_URL
// names, closed when the test ends, and that database's URL; it skips the test when the variable
// is unset.
func testServerAdmin(t *testing.T) (*pgx.Conn, string) {
	t.Helper()
	raw := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("DISPATCH_TEST_DATABASE_URL must name the Postgres server the test makes its databases on")
	}
	server, err := url.Parse(raw)
	if err != nil {
		// url.Parse's error can quote the URL's password, so none of it is printed.
		t.Fatal("DISPATCH_TEST_DATABASE_URL does not parse")
	}
	server.Path = "/postgres"
	ctx := context.Background()
	adminURL := testdb.WithConnectDeadline(t, server.String())
	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		t.Fatalf("connect to the test server: %v", err)
	}
	t.Cleanup(func() { _ = admin.Close(ctx) })
	return admin, adminURL
}

// databaseNamed is a database name of the test's own, prefix's random name with suffix after it,
// spelt with capitals so that only a quoted name keeps it, dropped from admin's server when the
// test ends.
func databaseNamed(t *testing.T, admin *pgx.Conn, prefix, suffix string) string {
	t.Helper()
	name, err := testdb.NewDatabaseName(prefix)
	if err != nil {
		t.Fatal(err)
	}
	name += suffix
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "drop database if exists "+pgx.Identifier{name}.Sanitize()+" with (force)"); err != nil {
			t.Errorf("drop the database %s: %v", name, err)
		}
	})
	return name
}

// connectTo is a connection to the database name on admin's server, closed when the test ends.
func connectTo(t *testing.T, admin *pgx.Conn, name string) *pgx.Conn {
	t.Helper()
	config := admin.Config().Copy()
	config.Database = name
	conn, err := pgx.ConnectConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("connect to %s: %v", name, err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// extensionsOf is the extensions installed in the database conn is on, by name.
func extensionsOf(t *testing.T, conn *pgx.Conn) []string {
	t.Helper()
	rows, err := conn.Query(context.Background(), "select extname from pg_extension order by extname")
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// requireJITOff fails the test unless a session on the database conn is on starts with JIT off.
func requireJITOff(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	var jit string
	if err := conn.QueryRow(context.Background(), "show jit").Scan(&jit); err != nil {
		t.Fatal(err)
	}
	if jit != "off" {
		t.Fatalf("a session on the new database starts with jit = %s", jit)
	}
}

// createStackDatabase makes the database it is named, spelt as given, with the vector extension
// Dispatch's migrations need and JIT off.
func TestCreateStackDatabaseMakesTheNamedDatabaseWithVector(t *testing.T) {
	t.Parallel()
	admin, _ := testServerAdmin(t)
	name := databaseNamed(t, admin, "Stack_Database", "")
	if err := createStackDatabase(context.Background(), admin, name); err != nil {
		t.Fatalf("createStackDatabase: %v", err)
	}
	conn := connectTo(t, admin, name)
	var current string
	if err := conn.QueryRow(context.Background(), "select current_database()").Scan(&current); err != nil {
		t.Fatal(err)
	}
	if current != name {
		t.Fatalf("the database made is %q, not %q", current, name)
	}
	if extensions := extensionsOf(t, conn); !slices.Contains(extensions, "vector") {
		t.Fatalf("the stack database holds the extensions %v, and no vector", extensions)
	}
	requireJITOff(t, conn)
}

// The real broker's database, <database>_broker, is made by createDatabase alone: a copy of
// template1 holding the extensions any other copy of it holds, none added, with JIT off.
func TestTheBrokerDatabaseIsCreatedWithoutTheStackFunction(t *testing.T) {
	t.Parallel()
	admin, adminURL := testServerAdmin(t)
	name := databaseNamed(t, admin, "Stack_Database", "_broker")
	if err := createDatabase(context.Background(), admin, name); err != nil {
		t.Fatalf("createDatabase: %v", err)
	}
	broker := connectTo(t, admin, name)
	// Another copy of template1, made by the shared fixture, rather than a connection to template1
	// itself, which would refuse every copy of it made on the server meanwhile.
	reference, err := pgx.Connect(context.Background(), testdb.DatabaseOn(t, adminURL, "", "dispatchstack_reference"))
	if err != nil {
		t.Fatalf("connect to the reference copy of template1: %v", err)
	}
	t.Cleanup(func() { _ = reference.Close(context.Background()) })
	if got, want := extensionsOf(t, broker), extensionsOf(t, reference); !slices.Equal(got, want) {
		t.Fatalf("the broker's database holds the extensions %v, not template1's %v", got, want)
	}
	requireJITOff(t, broker)
}

// runCommand runs the launcher command binary with environ, and nothing of the test's own
// environment, and args to its end, and returns what it wrote to its standard output and its
// standard error, and its status.
func runCommand(t *testing.T, binary string, environ []string, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(binary, args...)
	var stdout, stderr bytes.Buffer
	// A nil Env would be the test's own, which may name a DATABASE_URL of its own.
	cmd.Env, cmd.Stdout, cmd.Stderr = append([]string{}, environ...), &stdout, &stderr
	var exited *exec.ExitError
	if err := cmd.Run(); err != nil && !errors.As(err, &exited) {
		t.Fatalf("run %s %v: %v", binary, args, err)
	}
	return stdout.String(), stderr.String(), cmd.ProcessState.ExitCode()
}

// `dispatch-stack create-db` makes the database it is named through createStackDatabase, with the
// vector extension Dispatch's migrations need and JIT off, on the server DATABASE_URL names, and
// writes its URL alone: DATABASE_URL naming it (withDatabase). `dispatch-stack drop-db` drops it,
// and once it is gone drops nothing and does not fail. Each runs as the built command, as a row
// that starts its own servers on a database of its own runs it. A DATABASE_URL whose query names
// its database too, in a dbname pair pgx reads over the path, gives a URL that names the new
// database alone.
func TestCreateAndDropStackDatabaseSubcommands(t *testing.T) {
	t.Parallel()
	admin, adminURL := testServerAdmin(t)
	binary := launcherCommand(t)
	// adminURL's query holds its connect_timeout (testdb.WithConnectDeadline), so a pair follows.
	for _, row := range []struct{ name, server string }{
		{"a URL naming its database in its path", adminURL},
		{"a URL naming its database in a dbname pair too", adminURL + "&dbname=postgres"},
	} {
		// One at a time: every row asks admin, one connection.
		t.Run(row.name, func(t *testing.T) {
			name := databaseNamed(t, admin, "Stack_Database", "_Row")
			environ := []string{databaseURLVariable + "=" + row.server}
			stdout, stderr, code := runCommand(t, binary, environ, "create-db", "--name", name)
			if code != 0 {
				t.Fatalf("create-db exited %d:\n%s", code, stderr)
			}
			made, err := withDatabase(row.server, name)
			if err != nil {
				t.Fatal(err)
			}
			if stdout != made+"\n" {
				t.Fatalf("create-db wrote %q, not the new database's URL alone", stdout)
			}
			ctx := context.Background()
			conn, err := pgx.Connect(ctx, made)
			if err != nil {
				t.Fatalf("connect to the URL create-db wrote: %v", err)
			}
			var current string
			if err := conn.QueryRow(ctx, "select current_database()").Scan(&current); err != nil || current != name {
				t.Errorf("the URL create-db wrote names the database %q (%v), not %q", current, err, name)
			}
			if extensions := extensionsOf(t, conn); !slices.Contains(extensions, "vector") {
				t.Errorf("the database create-db made holds the extensions %v, and no vector", extensions)
			}
			requireJITOff(t, conn)
			if err := conn.Close(ctx); err != nil {
				t.Fatal(err)
			}
			for _, run := range []string{"the drop", "a second drop"} {
				stdout, stderr, code := runCommand(t, binary, environ, "drop-db", "--name", name)
				if code != 0 || stdout != "" {
					t.Fatalf("drop-db, %s, exited %d and wrote %q:\n%s", run, code, stdout, stderr)
				}
				var left int
				if err := admin.QueryRow(ctx, "select count(*) from pg_database where datname = $1", name).Scan(&left); err != nil || left != 0 {
					t.Fatalf("after %s the server holds %d databases named %s (%v)", run, left, name, err)
				}
			}
		})
	}
}

// The database subcommands refuse, before they connect, a DATABASE_URL whose host is not this
// machine's and a DATABASE_URL unset, and they refuse a run without --name, or with an argument
// they do not take, as a usage error.
func TestTheDatabaseSubcommandsRefuseBeforeTheyConnect(t *testing.T) {
	t.Parallel()
	binary := launcherCommand(t)
	remote := []string{databaseURLVariable + "=postgres://e2e@db.example.com/e2e"}
	local := []string{databaseURLVariable + "=postgres://e2e@127.0.0.1:1/e2e"}
	rows := []struct {
		name    string
		environ []string
		args    []string
		code    int
		refusal string
	}{
		{"create-db on another machine's server", remote, []string{"create-db", "--name", "row"}, 1, "not db.example.com"},
		{"drop-db on another machine's server", remote, []string{"drop-db", "--name", "row"}, 1, "not db.example.com"},
		{"create-db on no server", nil, []string{"create-db", "--name", "row"}, 2, "DATABASE_URL must name the Postgres server"},
		{"drop-db on no server", nil, []string{"drop-db", "--name", "row"}, 2, "DATABASE_URL must name the Postgres server"},
		{"create-db without a name", local, []string{"create-db"}, 2, "--name names the database to create"},
		{"drop-db without a name", local, []string{"drop-db"}, 2, "--name names the database to drop"},
		{"create-db with an argument it does not take", local, []string{"create-db", "--name", "row", "more"}, 2, `unexpected argument "more"`},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			stdout, stderr, code := runCommand(t, binary, row.environ, row.args...)
			if code != row.code || !strings.Contains(stderr, row.refusal) || stdout != "" {
				t.Fatalf("%v exited %d and wrote %q, not %d with a refusal saying %q:\n%s", row.args, code, stdout, row.code, row.refusal, stderr)
			}
		})
	}
}
