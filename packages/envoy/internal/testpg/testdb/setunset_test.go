package testdb

import (
	"context"
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testdbcost/setunset"
)

// setUnsetServerEnv names the server the set-and-unset scenario makes its databases on, as the
// package's other tests do.
const setUnsetServerEnv = "BROKER_TEST_DATABASE_URL"

// The package's helpers, whose only change is testdbcost's measurement (databaseOn, adminExec,
// acquireAdmin), do the same database work with the recorder set and unset
// (packages/envoy/testdbcost/setunset): the same values and errors, and the same statements in the
// same order. In each copy of the binary the scenario makes a database with DatabaseOn, which
// opens a connection of its own for the create and another for the drop, then a copy of it, then
// two through an AdminPool, which reuses its connection; it asks DatabaseOn for a copy of a
// template that is not there, acquireAdmin for a connection to a port no server listens on and
// adminExec for a statement the server refuses. It prints what each gave: each database's rows and
// settings, and each failure's text. A database is dropped by its own test's cleanup; before each
// step ends it closes its connections and waits, on a connection of its own to the server itself
// (setunset.Upstream), until the server has ended their backends, so a copy never waits on one.
func TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset(t *testing.T) {
	t.Parallel()
	setunset.Run(t, setunset.Scenario{
		Variables: []string{setUnsetServerEnv},
		Spans:     []string{"create testdb.DatabaseOn", "drop testdb.DatabaseOn"},
		Run:       helpersScenario,
	})
}

// helpersScenario is TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset's scenario, run
// in each copy of the binary.
func helpersScenario(t *testing.T) {
	ctx := context.Background()
	admin := os.Getenv(setUnsetServerEnv)
	observer, err := pgx.Connect(ctx, setunset.Upstream(t, setUnsetServerEnv))
	if err != nil {
		t.Fatalf("connect to the server itself: %v", err)
	}
	defer observer.Close(ctx)
	// settled waits until no backend is connected to database.
	settled := func(t *testing.T, database string) {
		t.Helper()
		testwait.Until(t, "the server to end every backend on "+database, func() (int, bool) {
			var backends int
			if err := observer.QueryRow(ctx, "select count(*) from pg_stat_activity where datname = $1", database).Scan(&backends); err != nil {
				t.Fatalf("count the backends on %s: %v", database, err)
			}
			return backends, backends == 0
		})
	}
	// described runs statement, where it is not empty, in the database databaseURL names, prints
	// what the database then holds, its table probe among it, and answers the database's name once
	// its connection has closed and the server has ended its backend.
	described := func(t *testing.T, what, databaseURL, statement string) string {
		t.Helper()
		conn, err := pgx.Connect(ctx, databaseURL)
		if err != nil {
			t.Fatalf("connect to %s: %v", what, err)
		}
		if statement != "" {
			if _, err := conn.Exec(ctx, statement); err != nil {
				t.Fatalf("%s on %s: %v", statement, what, err)
			}
		}
		var tables int
		var settings, probe string
		if err := conn.QueryRow(ctx, `select (select count(*) from pg_class c join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'public'),
			(select coalesce(array_to_string(setconfig, ','), '') from pg_db_role_setting
				where setrole = 0 and setdatabase = (select oid from pg_database where datname = current_database())),
			coalesce((select string_agg(n::text, ',' order by n) from probe), '')`).Scan(&tables, &settings, &probe); err != nil {
			t.Fatalf("describe %s: %v", what, err)
		}
		name := conn.Config().Database
		setunset.Value(t, "%s: %s, %d relations in public, its settings (%s), probe (%s)", what, setunset.Normalize(name), tables, settings, probe)
		conn.Close(ctx)
		settled(t, name)
		return name
	}

	t.Run("DatabaseOn", func(t *testing.T) {
		source := described(t, "DatabaseOn", DatabaseOn(t, admin, "", "testdb_setunset"),
			"create table probe (n int); insert into probe values (1), (2), (3)")
		described(t, "DatabaseOn's copy of it", DatabaseOn(t, admin, source, "testdb_setunset_copy"), "")
	})

	t.Run("AdminPool", func(t *testing.T) {
		// The body runs only in a copy, so its admin pool pings on every acquire in both copies.
		pool, err := OpenAdminPoolConfiguredForTest(admin, PingEveryAcquireForTest)
		if err != nil {
			t.Fatalf("open the admin pool: %v", err)
		}
		// Registered first, so it runs after the drops of the pool's databases.
		t.Cleanup(pool.Close)
		described(t, "AdminPool's first", pool.DatabaseOn(t, "", "testdb_setunset_pooled"), "create table probe (n int); insert into probe values (4)")
		described(t, "AdminPool's second", pool.DatabaseOn(t, "", "testdb_setunset_pooled"), "create table probe (n int)")
	})

	t.Run("failures", func(t *testing.T) {
		recorder := &fatalRecorder{TB: t}
		done := make(chan struct{})
		go func() {
			defer close(done)
			DatabaseOn(recorder, admin, "testdb_setunset_no_template", "testdb_setunset_never")
		}()
		<-done
		setunset.Value(t, "DatabaseOn of no template: %s", setunset.Normalize(firstOf(recorder.messages)))

		_, err := acquireAdmin(t, nil, "postgres://nobody@127.0.0.1:1/postgres", "127.0.0.1:1", "testdb_setunset_unreached")
		setunset.Value(t, "acquireAdmin of no server: %v", err)

		server, err := url.Parse(admin)
		if err != nil {
			t.Fatal("the server's URL does not parse")
		}
		conn, err := acquireAdmin(t, nil, admin, server.Host, "testdb_setunset_refused")
		if err != nil {
			t.Fatalf("acquireAdmin of the server: %v", err)
		}
		setunset.Value(t, "adminExec of a refused statement: %v", adminExec(conn.Conn, server.Host, "select from testdb_setunset_missing"))
		conn.release()
	})
}

// firstOf is the first of messages, or <none>.
func firstOf(messages []string) string {
	if len(messages) == 0 {
		return "<none>"
	}
	return messages[0]
}
