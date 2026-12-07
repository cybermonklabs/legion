package storetest

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testdbcost/setunset"
)

// The server-template rows' own helpers that make and drop databases by hand (createRowDatabase,
// cloneRowTemplate and dropDatabases), whose only change is testdbcost's measurement, do the same
// database work with the recorder set and unset (packages/envoy/testdbcost/setunset): the same
// values and errors, and the same statements in the same order.
// TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset calls them too, but on its
// connection to the server itself, which the comparison does not read. Here each runs on a
// connection through the proxy: rowAdmin's, or, for the drop Postgres refuses, one to the database
// it drops.
//
// Each call runs under failuresOf, so what the helper reports through t, each Errorf and its
// Fatalf, is a value and fails neither the copy nor the test. The scenario makes a database of a
// scheme of its own (createRowDatabase), then asks for it again, which Postgres refuses (42P04).
// It gives the database a table (rowMigrate) and clones it (cloneRowTemplate), then clones a
// database that is not there (3D000). It has dropDatabases drop the database and the clone on a
// connection to the database, where Postgres refuses the drop of the connection's own database
// (55006) and the drop of the clone goes on, and then drop the database on rowAdmin's connection.
// After each call it prints what the helper reported and what the server then holds: whether the
// database is there and its own settings, and the clones the scenario's prefix lists. It reads and
// drops the clone through those listed names alone, so a name cloneRowTemplate answers that is not
// the clone it made differs as a value, not as a later step that fails. When the test ends,
// rowAdmin drops whatever the scenario's prefix still lists.
//
// Postgres refuses to copy a database while another session is on it, once it has waited a few
// seconds for that session to leave. Before the clone the scenario therefore waits, on a connection
// of its own to the server itself (setunset.Upstream), which the comparison does not read, until
// the server has ended rowMigrate's backend. dropDatabases drops with force, which ends any session
// still on the database within its one statement, so neither drop needs such a wait. Neither
// helper's second statement, the turn of JIT off, fails here: it fails only where the create before
// it succeeded and the alter on the same connection then did not, which no step of a scenario can
// bring about without a hook into the helper.
func TestTheRowHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset(t *testing.T) {
	t.Parallel()
	setunset.Run(t, setunset.Scenario{
		Variables: []string{DatabaseURLEnv},
		Spans: []string{
			"create storetest_test.createRowDatabase",
			"create storetest_test.cloneRowTemplate",
			"drop storetest_test.dropDatabases",
		},
		Run: rowHelpersScenario,
	})
}

// rowHelpersScenario is TestTheRowHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset's
// scenario, run in each copy of the binary.
func rowHelpersScenario(t *testing.T) {
	ctx := context.Background()
	s := rowScheme(t)
	admin := rowAdmin(t, s)
	observer, err := pgx.Connect(ctx, databaseURL(urlOf(t, setunset.Upstream(t, DatabaseURLEnv)), "postgres"))
	if err != nil {
		t.Fatalf("connect to the server itself: %v", err)
	}
	defer observer.Close(ctx)
	// described is whether a database named name is on the server, and its own settings.
	described := func(name string) (there bool, settings string) {
		if err := admin.QueryRow(ctx, `select exists (select from pg_database where datname = $1),
			coalesce((select array_to_string(setconfig, ',') from pg_db_role_setting
				where setrole = 0 and setdatabase = (select oid from pg_database where datname = $1)), '')`, name).Scan(&there, &settings); err != nil {
			t.Fatalf("describe the database %s: %v", name, err)
		}
		return there, settings
	}
	// clones lists the clones under s's prefix, as cloneRowTemplate names them.
	clones := func() []string { return rowDatabases(t, admin, s.prefix+"clone_") }
	// normalized is each of texts through setunset.Normalize.
	normalized := func(texts []string) []string {
		each := make([]string, len(texts))
		for i, text := range texts {
			each[i] = setunset.Normalize(text)
		}
		return each
	}

	template := s.prefix + "template"
	reported, fatal := failuresOf(t, func(t testing.TB) { createRowDatabase(t, admin, template) })
	there, settings := described(template)
	setunset.Value(t, "createRowDatabase of %s: on the server %t, its settings (%s), its errors %q, its failure %q",
		setunset.Normalize(template), there, settings, normalized(reported), setunset.Normalize(fatal))
	reported, fatal = failuresOf(t, func(t testing.TB) { createRowDatabase(t, admin, template) })
	there, settings = described(template)
	setunset.Value(t, "createRowDatabase of %s again: on the server %t, its settings (%s), its errors %q, its failure %q",
		setunset.Normalize(template), there, settings, normalized(reported), setunset.Normalize(fatal))

	if err := rowMigrate(testdb.WithConnectDeadline(t, databaseURL(shared.server, template))); err != nil {
		t.Fatalf("give %s a table: %v", template, err)
	}
	testwait.Until(t, "the server to end every backend on "+template, func() (int, bool) {
		var backends int
		if err := observer.QueryRow(ctx, "select count(*) from pg_stat_activity where datname = $1", template).Scan(&backends); err != nil {
			t.Fatalf("count the backends on %s: %v", template, err)
		}
		return backends, backends == 0
	})
	var answered string
	reported, fatal = failuresOf(t, func(t testing.TB) { answered = cloneRowTemplate(t, admin, s, template) })
	made := clones()
	setunset.Value(t, "cloneRowTemplate of %s: it answered %s, the clones on the server %q, it answered the clone it made %t, its errors %q, its failure %q",
		setunset.Normalize(template), setunset.Normalize(answered), normalized(made), len(made) == 1 && made[0] == answered,
		normalized(reported), setunset.Normalize(fatal))
	if len(made) == 1 {
		conn, err := pgx.Connect(ctx, testdb.WithConnectDeadline(t, databaseURL(shared.server, made[0])))
		if err != nil {
			t.Fatalf("connect to the clone %s: %v", made[0], err)
		}
		var table bool
		err = conn.QueryRow(ctx, "select to_regclass('storetest_row_set') is not null").Scan(&table)
		conn.Close(ctx)
		if err != nil {
			t.Fatalf("look for storetest_row_set in the clone %s: %v", made[0], err)
		}
		_, settings = described(made[0])
		setunset.Value(t, "the clone: its settings (%s), the template's table storetest_row_set in it %t", settings, table)
	} else {
		setunset.Value(t, "the clone: %d clones on the server, none read", len(made))
	}
	absent := s.prefix + "absent"
	reported, fatal = failuresOf(t, func(t testing.TB) { cloneRowTemplate(t, admin, s, absent) })
	setunset.Value(t, "cloneRowTemplate of %s, which is not on the server: the clones on the server %q, its errors %q, its failure %q",
		setunset.Normalize(absent), normalized(clones()), normalized(reported), setunset.Normalize(fatal))

	on, err := pgx.Connect(ctx, testdb.WithConnectDeadline(t, databaseURL(shared.server, template)))
	if err != nil {
		t.Fatalf("connect to %s: %v", template, err)
	}
	dropped := append([]string{template}, clones()...)
	reported, fatal = failuresOf(t, func(t testing.TB) { dropDatabases(t, on, dropped...) })
	on.Close(ctx)
	there, _ = described(template)
	setunset.Value(t, "dropDatabases, on a connection to %s, of it and the clones: it on the server %t, the clones on the server %q, its errors %q, its failure %q",
		setunset.Normalize(template), there, normalized(clones()), normalized(reported), setunset.Normalize(fatal))
	reported, fatal = failuresOf(t, func(t testing.TB) { dropDatabases(t, admin, template) })
	there, _ = described(template)
	setunset.Value(t, "dropDatabases of %s: on the server %t, its errors %q, its failure %q",
		setunset.Normalize(template), there, normalized(reported), setunset.Normalize(fatal))
}

// recordsErrors is stopsOnFatal with t's Error and Errorf recorded too, for a call whose errors the
// scenario prints: until returned is closed, each appends its message to errors and lets the call
// go on, as t's own does. After that, each fails t itself, as stopsOnFatal's Fatal does then. The
// call reports from the goroutine failuresOf runs it in, which alone appends to errors.
type recordsErrors struct {
	stopsOnFatal
	errors *[]string
}

func (r recordsErrors) Errorf(format string, args ...any) {
	select {
	case <-r.returned:
		r.T.Helper()
		r.T.Errorf(format, args...)
		return
	default:
	}
	*r.errors = append(*r.errors, fmt.Sprintf(format, args...))
}

func (r recordsErrors) Error(args ...any) {
	select {
	case <-r.returned:
		r.T.Helper()
		r.T.Error(args...)
		return
	default:
	}
	*r.errors = append(*r.errors, fmt.Sprint(args...))
}

// failuresOf runs call as fatalOf does, with t's Error and Errorf recorded too (recordsErrors), and
// answers what call reported through t: each error, in order, and its Fatal's message, "" where
// call returned.
func failuresOf(t *testing.T, call func(t testing.TB)) (reported []string, fatal string) {
	failed := make(chan string, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		call(recordsErrors{stopsOnFatal: stopsOnFatal{T: t, failed: failed, returned: done}, errors: &reported})
	}()
	<-done
	select {
	case fatal = <-failed:
	default:
	}
	return reported, fatal
}
