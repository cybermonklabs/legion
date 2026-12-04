package dispatchstack

import (
	"context"
	"net/url"
	"os"
	"slices"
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
