package testdb

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testdbcost"
)

// plantedPart is the first part of a password that holds an unescaped '#'. url.Parse ends the
// URL's authority at the '#', reads the user, a colon and this part as host:port, and refuses the
// port, quoting this part, in the error it wraps too.
const plantedPart = "plantedfirstpart"

const unparsableDSN = "postgres://u:" + plantedPart + "#rest@db.example:5432/postgres"

type fatalRecorder struct {
	testing.TB
	messages []string
}

func (r *fatalRecorder) Helper() {}

func (r *fatalRecorder) Fatal(args ...any) {
	r.messages = append(r.messages, fmt.Sprint(args...))
	runtime.Goexit()
}

func (r *fatalRecorder) Fatalf(format string, args ...any) {
	r.messages = append(r.messages, fmt.Sprintf(format, args...))
	runtime.Goexit()
}

// A server URL that does not parse fails DatabaseOn with no part of the URL in the message: not
// the password's first part, which even the error url.Parse wraps quotes. The refusal it reads
// comes from WithConnectDeadline, the first thing DatabaseOn does. Control: that wrapped error
// does quote it, so a DatabaseOn that printed it would fail this test.
func TestAServerURLThatDoesNotParseIsNeverPrinted(t *testing.T) {
	t.Parallel()
	_, err := url.Parse(unparsableDSN)
	if err == nil || !strings.Contains(errors.Unwrap(err).Error(), plantedPart) {
		t.Fatalf("control: url.Parse of the planted DSN answers %v; want an error whose wrapped error quotes the password's first part, or this test proves nothing", err)
	}
	recorder := &fatalRecorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		DatabaseOn(recorder, unparsableDSN, "", "never_made")
	}()
	<-done
	if len(recorder.messages) != 1 || !strings.Contains(recorder.messages[0], "does not parse") {
		t.Fatalf("DatabaseOn of a URL that does not parse failed with %d messages, want one saying it does not parse", len(recorder.messages))
	}
	for _, part := range []string{plantedPart, "rest", "db.example"} {
		if strings.Contains(recorder.messages[0], part) {
			t.Errorf("DatabaseOn's failure prints %q of the URL it could not parse; want no part of it", part)
		}
	}
}

// testServer is the BROKER_TEST_DATABASE_URL server, skipping t when the variable is unset.
func testServer(t *testing.T) string {
	t.Helper()
	admin := os.Getenv("BROKER_TEST_DATABASE_URL")
	if admin == "" {
		t.Skip("BROKER_TEST_DATABASE_URL must be set to run the Postgres rows of testdb")
	}
	return admin
}

// withPairs is server with the raw query pairs added to its query.
func withPairs(server, pairs string) string {
	if strings.Contains(server, "?") {
		return server + "&" + pairs
	}
	return server + "?" + pairs
}

// DatabaseURL replaces the path and drops each dbname or database pair of the query, whatever its
// escapes, and keeps every other pair byte for byte and in order: an options value whose space is
// %20 stays %20, where re-encoding the query writes it as +, which pgx reads as a plus. An empty
// pair goes.
func TestADatabaseURLDropsOnlyTheQuerysDatabasePairs(t *testing.T) {
	t.Parallel()
	server, err := url.Parse("postgres://u@h:5432/postgres?sslmode=disable&options=-c%20statement_timeout%3D5000&dbname=postgres&&db%6Eame=x&database=other&application_name=a+b")
	if err != nil {
		t.Fatal(err)
	}
	const want = "postgres://u@h:5432/t_db?sslmode=disable&options=-c%20statement_timeout%3D5000&application_name=a+b"
	if got := DatabaseURL(*server, "t_db"); got != want {
		t.Errorf("DatabaseURL =\n  %s\nwant\n  %s", got, want)
	}
}

// A test's database on a server URL whose options pair holds an escaped space connects, with the
// option in force. The option is work_mem, which bounds nothing in time: the admin URL carries it
// too, so a statement_timeout there would also bound the create database, which a loaded server
// can take longer than that over (5 s did, once, in a run here). Control: re-encode the query in
// DatabaseURL (url.Values.Encode), and the connection is refused for an unrecognized
// configuration parameter "+work_mem".
func TestATestDatabaseOnAnOptionsURLConnectsWithTheOption(t *testing.T) {
	t.Parallel()
	database := DatabaseOn(t, withPairs(testServer(t), "options=-c%20work_mem%3D7MB"), "", "testdb_options_test")
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, database)
	if err != nil {
		t.Fatalf("connect to the test's database: %v", err)
	}
	defer conn.Close(ctx)
	var workMem string
	if err := conn.QueryRow(ctx, "show work_mem").Scan(&workMem); err != nil {
		t.Fatalf("show work_mem: %v", err)
	}
	if workMem != "7MB" {
		t.Errorf("work_mem = %s, want 7MB: the options pair did not reach the connection", workMem)
	}
}

// WithConnectDeadline replaces every connect_timeout pair with its own and keeps each other pair
// byte for byte, as DatabaseURL keeps them: an options pair's escaped space stays %20, which a
// re-encoded query (url.Values.Encode) would write as a plus that pgx reads as a plus.
func TestAConnectDeadlineKeepsTheQuerysOtherPairsByteForByte(t *testing.T) {
	t.Parallel()
	got := WithConnectDeadline(t, "postgres://u@h:5432/db?sslmode=disable&options=-c%20work_mem%3D7MB&connect_timeout=3&connect%5Ftimeout=4&application_name=a+b")
	prefix := "postgres://u@h:5432/db?sslmode=disable&options=-c%20work_mem%3D7MB&application_name=a+b&connect_timeout="
	rest, ok := strings.CutPrefix(got, prefix)
	if !ok {
		t.Fatalf("WithConnectDeadline =\n  %s\nwant the other pairs byte for byte, then the bound:\n  %s<seconds>", got, prefix)
	}
	if seconds, err := strconv.Atoi(rest); err != nil || seconds < 1 {
		t.Fatalf("WithConnectDeadline set connect_timeout=%q; want a whole number of seconds, at least 1", rest)
	}
}

// A database DatabaseOn makes runs with JIT off, set on the database itself (WithoutJIT), empty or
// a copy of a template, since a copy does not keep its template's settings: a session of it reads
// jit = off from the source 'database', which no server default, role or client gives. Control:
// take the WithoutJIT statement out of DatabaseOn, and both rows read jit from the server's
// default, 'on' on CI's image.
func TestADatabaseOnRunsWithoutJIT(t *testing.T) {
	t.Parallel()
	admin := testServer(t)
	ctx := context.Background()
	template := DatabaseOn(t, admin, "", "testdb_jit_template")
	parsed, err := url.Parse(template)
	if err != nil {
		t.Fatal("the template's URL does not parse")
	}
	name := strings.TrimPrefix(parsed.Path, "/")
	for _, row := range []struct{ name, template string }{{"empty", ""}, {"a copy of a template", name}} {
		conn, err := pgx.Connect(ctx, DatabaseOn(t, admin, row.template, "testdb_jit_test"))
		if err != nil {
			t.Fatalf("connect to the test's %s database: %v", row.name, err)
		}
		if setting, source := jitOn(t, conn); setting != "off" || source != "database" {
			t.Errorf("DatabaseOn's %s database runs with jit = %s, from the %s; want off, set on the database (WithoutJIT)", row.name, setting, source)
		}
		conn.Close(ctx)
	}
}

// A prefix with a capital names one database from DatabaseOn's create to its cleanup's drop, made
// directly or through an AdminPool: its URL connects, with jit = off from the database, and once
// the test that made it has ended, neither its name nor that name in lowercase is on the server.
// Control: write the name bare in the create and the alter, which Postgres folds to lowercase, and
// the URL names no database and the drop of the quoted name leaves the lowercase one, which this
// test reports and then drops.
func TestADatabaseOnWithAMixedCasePrefixIsTheOneItsCleanupDrops(t *testing.T) {
	t.Parallel()
	admin := testServer(t)
	ctx := testwait.Context(t)
	observer, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatalf("connect to the test server: %v", err)
	}
	t.Cleanup(func() { observer.Close(context.Background()) })
	// The prefix is this run's own, so this cleanup drops each database the test made, under its
	// name or that name in lowercase, and no other run's. It is registered before any database is
	// made, so a DatabaseOn whose own cleanup misses its database still leaves none behind. Each
	// drop is a drop span of t's (packages/envoy/testdbcost), from the call on the observer's
	// connection, which the test already holds, to Drop's error; the span sends no statement.
	prefix, err := NewDatabaseName("testdb_MixedCase")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		dropCtx, cancel := DropContext(t)
		defer cancel()
		var made []string
		if err := observer.QueryRow(dropCtx, "select array_agg(datname::text) from pg_database where starts_with(lower(datname), lower($1))", prefix+"_").Scan(&made); err != nil {
			t.Errorf("list the databases this test made: %v", err)
			return
		}
		for _, name := range made {
			drop := testdbcost.Start(t, "drop", "testdb.TestADatabaseOnWithAMixedCasePrefixIsTheOneItsCleanupDrops",
				testdbcost.String("database", "test"), testdbcost.DB(name))
			err := Drop(dropCtx, observer, name, drop)
			drop.End(err)
			if err != nil {
				t.Errorf("drop %s, which this test made: %v", name, err)
			}
		}
	})
	pool, err := OpenAdminPool(admin)
	if err != nil {
		t.Fatalf("open the test's admin pool: %v", err)
	}
	t.Cleanup(pool.Close)
	for _, row := range []struct {
		name     string
		database func(t *testing.T) string
	}{
		{"direct", func(t *testing.T) string { return DatabaseOn(t, admin, "", prefix) }},
		{"admin pool", func(t *testing.T) string { return pool.DatabaseOn(t, "", prefix) }},
	} {
		// The row is a child that is not parallel, so t.Run returns once the child's cleanup,
		// DatabaseOn's drop, has run.
		var name string
		t.Run(row.name, func(t *testing.T) {
			database := row.database(t)
			parsed, err := url.Parse(database)
			if err != nil {
				t.Fatal("the test database's URL does not parse")
			}
			name = strings.TrimPrefix(parsed.Path, "/")
			if name == strings.ToLower(name) {
				t.Fatalf("control: the database's name %s has no capital, so this row proves nothing", name)
			}
			conn, err := pgx.Connect(ctx, database)
			if err != nil {
				t.Fatalf("connect to the database %s: %v", name, err)
			}
			defer conn.Close(context.Background())
			if setting, source := jitOn(t, conn); setting != "off" || source != "database" {
				t.Errorf("the database %s runs with jit = %s, from the %s; want off, set on the database (WithoutJIT)", name, setting, source)
			}
		})
		if name == "" {
			continue
		}
		var left []string
		if err := observer.QueryRow(ctx, "select array_agg(datname::text) from pg_database where datname = any($1)", []string{name, strings.ToLower(name)}).Scan(&left); err != nil {
			t.Fatalf("read pg_database: %v", err)
		}
		if len(left) > 0 {
			t.Errorf("%s: once the test that made %s ended, pg_database still holds %s", row.name, name, strings.Join(left, " and "))
		}
	}
}

func jitOn(t *testing.T, conn *pgx.Conn) (setting, source string) {
	t.Helper()
	if err := conn.QueryRow(context.Background(), `select setting, source from pg_settings where name = 'jit'`).Scan(&setting, &source); err != nil {
		t.Errorf("read jit: %v", err)
	}
	return setting, source
}
