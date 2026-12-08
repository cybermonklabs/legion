package pgmigrate

//ci:reads packages/envoy/internal/cipher/store/migrations/* TestCensusResolvesGeneratedSQLOfConstantsAndTheCurrentSchema reads the DO blocks of five broker migrations and the functions they alter

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// codeBaseFixtureSQL is the database each code-route test starts from: big, above the one-byte
// limit the tests run the census under, with rows and a primary key; small, which holds no page,
// so it is within that limit; and keyed, empty with a primary key, for an insert … on conflict.
// Autovacuum is off on each, so no vacuum holds a lock or changes a size while a census reads it.
const codeBaseFixtureSQL = `
create table schema_migrations (version bigint primary key);
insert into schema_migrations (version) values (1);
create table big (id int primary key, note int) with (autovacuum_enabled = off);
insert into big select g, g from generate_series(1, 100) g;
create table small (id int, note int) with (autovacuum_enabled = off);
create table keyed (id int primary key, note int) with (autovacuum_enabled = off);
`

// codeDatabases connects to two databases of the test's own, each loaded with codeBaseFixtureSQL
// and then extra: one the census reads, which nothing writes, and one each row's migrations run
// on in a transaction rolled back (requireRuns).
func codeDatabases(t *testing.T, ctx context.Context, extra string) (conn, check *pgx.Conn) {
	t.Helper()
	conn = fixtureDatabase(t, ctx, "pgmigrate_code", "code-route tests", codeBaseFixtureSQL+extra)
	check = fixtureDatabase(t, ctx, "pgmigrate_code_check", "code-route tests", codeBaseFixtureSQL+extra)
	return conn, check
}

// reached is a table a census must read by a route, with fragments of the route its report line
// names: through code, or, where view is true, through a view the migration writes.
type reached struct {
	table string
	route []string
	view  bool
}

// via is how the census words the route to r's table: code or a view.
func (r reached) via() string {
	if r.view {
		return "a view"
	}
	return "code"
}

// routeRow is one census of the code-route tests: the pending migrations, in order, and what the
// census must read of them. Each field but name and migrations is a check, left out where zero.
type routeRow struct {
	name       string
	migrations []string
	// reaches are the tables a route must reach. Each is printed as touches <table> through
	// <code or a view> (<route>) with each fragment of its route, and one above the limit is
	// refused for its size as reached that way.
	reaches []reached
	// refusal, reason and naming are a refusal the census must hold: its start, a fragment of its
	// reason, and the view or rule its route names ("" for none).
	refusal, reason, naming string
	// notRead are tables the census must not read at all.
	notRead []string
	// notRoutes are route fragments the report must not contain.
	notRoutes []string
	// refusesNothing says the census refuses nothing; admits names a table the last migration's
	// census admits for bounded writes, refusing nothing.
	refusesNothing bool
	admits         string
	// runs says Postgres runs the migrations on the fixture (requireRuns).
	runs bool
}

// codeRefusal is the start of a refusal of code the census cannot read, for statement n of the
// migration.
func codeRefusal(n int) string {
	return "the census cannot read the code that statement " + strconv.Itoa(n) + " of the migration ("
}

// writesBig is a statement that writes a row of big, for a body to run.
const writesBig = "insert into big (id, note) values (1000, 1) on conflict do nothing"

// reportOf is the report Report.Write prints for pending, a census of the fixture at version 1
// under the one-byte limit.
func reportOf(pending []MigrationCensus) string {
	var out strings.Builder
	(&Report{VersionTable: "schema_migrations", SchemaVersion: 1, TableLimit: 1, LongTransaction: CensusLongTransaction, Pending: pending}).Write(&out)
	return out.String()
}

// touchesThrough says whether line is a report line of table reached through via (code or a view)
// whose route holds each fragment of route.
func touchesThrough(line, table, via string, route []string) bool {
	if !strings.Contains(line, "touches "+table+" through "+via+" (") {
		return false
	}
	for _, fragment := range route {
		if !strings.Contains(line, fragment) {
			return false
		}
	}
	return true
}

// refusedThrough says whether refusals hold the refusal of table above the limit that the
// migration reaches through via (code or a view).
func refusedThrough(refusals []string, table, via string) bool {
	return slices.ContainsFunc(refusals, func(refusal string) bool {
		return strings.HasPrefix(refusal, table+" is ") && strings.Contains(refusal, aboveTheLimit) && strings.Contains(refusal, "reaches it through "+via+" (")
	})
}

// checkRoutes runs one census of row's migrations under the one-byte limit, with reviewed as the
// census's reviewed triggers (nil for the package's), and holds it to row's checks. Where row.runs,
// it first runs the migrations on check.
func checkRoutes(t *testing.T, ctx context.Context, conn, check *pgx.Conn, row routeRow, reviewed []reviewedTrigger) {
	t.Helper()
	if row.runs {
		requireRuns(t, ctx, check, row.migrations)
	}
	pending := censusReviewing(t, ctx, conn, row.migrations, reviewed)
	report := reportOf(pending)
	lines := strings.Split(report, "\n")
	var refusals []string
	for _, entry := range pending {
		refusals = append(refusals, entry.Refusals...)
	}
	for _, r := range row.reaches {
		if !slices.ContainsFunc(lines, func(line string) bool { return touchesThrough(line, r.table, r.via(), r.route) }) {
			t.Errorf("the census of %q prints no line touches %s through %s (…) naming %q:\n%s", row.migrations, r.table, r.via(), r.route, report)
		}
		above := slices.ContainsFunc(pending, func(entry MigrationCensus) bool {
			return slices.ContainsFunc(entry.Tables, func(table TableCensus) bool {
				return table.Name == r.table && table.Through == "" && table.Exists && table.Bytes > 1
			})
		})
		if above && !refusedThrough(refusals, r.table, r.via()) {
			t.Errorf("the census of %q refused %q; want %s refused for its size as a table it reaches through %s", row.migrations, refusals, r.table, r.via())
		}
	}
	if row.refusal != "" && !slices.ContainsFunc(refusals, func(refusal string) bool {
		return strings.HasPrefix(refusal, row.refusal) && strings.Contains(refusal, row.reason) && strings.Contains(refusal, row.naming)
	}) {
		t.Errorf("the census of %q refused %q; want a refusal starting %q, saying %q and naming %q", row.migrations, refusals, row.refusal, row.reason, row.naming)
	}
	for _, table := range row.notRead {
		if slices.ContainsFunc(lines, func(line string) bool {
			return strings.Contains(line, "touches "+table+":") || strings.Contains(line, "touches "+table+" through")
		}) {
			t.Errorf("the census of %q reads %s, which nothing it runs writes:\n%s", row.migrations, table, report)
		}
	}
	for _, route := range row.notRoutes {
		if strings.Contains(report, route) {
			t.Errorf("the census of %q follows a route containing %q:\n%s", row.migrations, route, report)
		}
	}
	if row.refusesNothing && len(refusals) != 0 {
		t.Errorf("the census of %q refused %q; want no refusal", row.migrations, refusals)
	}
	if row.admits != "" {
		entry := pending[len(pending)-1]
		table, ok := tableNamed(entry, row.admits)
		if !ok || table.BoundedWrites == 0 || len(entry.Refusals) != 0 {
			t.Errorf("the census of %q read %s as %+v (found %v) and refused %q; want it admitted for bounded writes and no refusal", row.migrations, row.admits, table, ok, entry.Refusals)
		}
	}
}

// requireRuns runs migrations, in order, in one transaction on conn that it rolls back, and fails
// the test where Postgres refuses one: a row whose migrations run is one Postgres accepts.
func requireRuns(t *testing.T, ctx context.Context, conn *pgx.Conn, migrations []string) {
	t.Helper()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for i, sql := range migrations {
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Errorf("Postgres refuses migration %d of %q on the fixture: %v", i+1, migrations, err)
			return
		}
	}
}

// runRoutes runs each row as a subtest (checkRoutes).
func runRoutes(t *testing.T, ctx context.Context, conn, check *pgx.Conn, rows []routeRow, reviewed []reviewedTrigger) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			checkRoutes(t, ctx, conn, check, row, reviewed)
		})
	}
}

// The census reads the body of each function or procedure a migration calls, and counts each
// table that body writes as the migration's own: a SQL function with a string body, a PL/pgSQL
// function, a SQL function whose body is BEGIN ATOMIC, a function another function calls, a
// function that calls itself under a condition and two that call each other, a SQL and a PL/pgSQL
// procedure a CALL runs, a call a DO block makes in a PERFORM and in an assignment, a call in an
// insert's values, and a function an earlier pending migration creates or the catalog holds. Each
// census prints big as touched through code, with the statement and the call that reach it, and
// refuses big for its size, which no exemption admits. The census reads the definition Postgres
// would run at each statement: a call before the function's definition, and a call after the
// function is dropped, resolve to no body and are refused; a function replaced between two calls
// reads each body at its call. A function that writes no table reaches none and refuses nothing.
// EXPLAIN ANALYZE ON runs a call that writes big; EXPLAIN without ANALYZE only plans it. A SQL
// function added to an extension is refused after a pending update of that extension, which can
// replace its body; without the update the census follows the body.
// Each migration Postgres runs runs on a copy of the fixture, in a transaction rolled back.
func TestCensusReadsTheTablesACalledFunctionWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, "create function cat_f() returns void language sql as $$ "+writesBig+" $$;\n")
	big := func(route ...string) []reached {
		return []reached{{table: "big", route: append(route, ", which inserts into big")}}
	}
	const (
		sqlF       = "create function f() returns void language sql as $$ " + writesBig + " $$;\n"
		plpgsqlF   = "create function f() returns void language plpgsql as $$ begin " + writesBig + "; end $$;\n"
		returningF = "create function f() returns int language sql as $$ " + writesBig + " returning id $$;\n"
	)
	runRoutes(t, ctx, conn, check, []routeRow{
		{name: "a sql function", migrations: []string{sqlF + "select f();"}, reaches: big("(statement 2 calls f("), runs: true},
		{name: "a plpgsql function", migrations: []string{plpgsqlF + "select f();"}, reaches: big("(statement 2 calls f("), runs: true},
		{name: "a begin atomic function", migrations: []string{"create function f() returns void language sql begin atomic " + writesBig + "; end;\nselect f();"},
			reaches: big("(statement 2 calls f("), runs: true},
		{name: "a nested call", migrations: []string{sqlF + "create function g() returns void language sql as $$ select f() $$;\nselect g();"},
			reaches: big("(statement 3 calls g(", ", which calls f("), runs: true},
		{name: "a recursive call", migrations: []string{"create function f(n int) returns void language plpgsql as $$ begin if n > 0 then perform f(n - 1); else " +
			writesBig + "; end if; end $$;\nselect f(2);"}, reaches: big("(statement 2 calls f("), runs: true},
		{name: "two functions that call each other", migrations: []string{
			"create function f(n int) returns void language plpgsql as $$ begin if n > 0 then perform g(n - 1); end if; end $$;\n" +
				"create function g(n int) returns void language plpgsql as $$ begin insert into big (id, note) values (1000 + n, 1); perform f(n); end $$;\n" +
				"select f(2);"}, reaches: big("(statement 3 calls f(", ", which calls g("), runs: true},
		{name: "a call of a sql procedure", migrations: []string{"create procedure p() language sql as $$ " + writesBig + " $$;\ncall p();"},
			reaches: big("(statement 2 calls p("), runs: true},
		{name: "a call of a plpgsql procedure", migrations: []string{"create procedure p() language plpgsql as $$ begin " + writesBig + "; end $$;\ncall p();"},
			reaches: big("(statement 2 calls p("), runs: true},
		{name: "a perform in a do block", migrations: []string{returningF + "do $$ begin perform f(); end $$;"}, reaches: big("(statement 2 calls f("), runs: true},
		{name: "an assignment in a do block", migrations: []string{returningF + "do $$ declare x int; begin x := f(); end $$;"}, reaches: big("(statement 2 calls f("), runs: true},
		{name: "a call in an insert's values", migrations: []string{returningF + "insert into small (id) values (f());"}, reaches: big("(statement 2 calls f("), runs: true},
		{name: "a function an earlier pending migration creates", migrations: []string{sqlF, "select f();"}, reaches: big("(statement 1 calls f("), runs: true},
		{name: "a function the catalog holds", migrations: []string{"select cat_f();"}, reaches: big("(statement 1 calls cat_f("), runs: true},
		{name: "explain analyze on runs a function that writes big", migrations: []string{"explain (analyze on) select cat_f();"},
			reaches: big("(statement 1 calls cat_f("), runs: true},
		{name: "control: explain without analyze only plans the call", migrations: []string{"explain select cat_f();"},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
		{name: "a SQL function of an extension a later pending statement updates", migrations: []string{
			"alter extension vector add function cat_f();\nalter extension vector update;\nselect cat_f();"},
			refusal: codeRefusal(3), reason: "the function belongs to the extension vector, which a pending alter extension update changes"},
		{name: "control: a SQL function of an extension no pending statement updates", migrations: []string{
			"alter extension vector add function cat_f();\nselect cat_f();"},
			reaches: big("(statement 2 calls cat_f(")},
		{name: "a call before the function's definition", migrations: []string{"select f();\n" + sqlF},
			refusal: codeRefusal(1), reason: "a call it cannot resolve to one body"},
		{name: "a function replaced between two calls", migrations: []string{
			"create function f() returns void language sql as $$ insert into small (id) values (1) $$;\nselect f();\n" +
				"create or replace function f() returns void language sql as $$ " + writesBig + " $$;\nselect f();"},
			reaches: []reached{
				{table: "small", route: []string{"(statement 2 calls f(", ", which inserts into small"}},
				{table: "big", route: []string{"(statement 4 calls f(", ", which inserts into big"}},
			}, runs: true},
		{name: "a call after the function is dropped", migrations: []string{"drop function cat_f();\nselect cat_f();"},
			refusal: codeRefusal(2), reason: "a call it cannot resolve to one body"},
		{name: "control: a function that writes no table", migrations: []string{"create function f() returns int language sql as $$ select 1 $$;\nselect f();"},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
	}, nil)
}

// triggersFixtureSQL adds big_write, a trigger function that writes big; fired, whose enabled
// insert trigger runs it; and quiet, whose insert trigger runs it but is disabled.
const triggersFixtureSQL = `
create function big_write() returns trigger language plpgsql as $$ begin ` + writesBig + `; return null; end $$;
create table fired (id int, note int) with (autovacuum_enabled = off);
create trigger fired_ins after insert on fired for each row execute function big_write();
create table quiet (id int, note int) with (autovacuum_enabled = off);
create trigger quiet_ins after insert on quiet for each row execute function big_write();
alter table quiet disable trigger quiet_ins;
`

// The census follows each enabled trigger of a table a migration writes, for the matching event,
// and counts each table its function writes as the migration's own: a row trigger the migration
// makes with its function, one an earlier pending migration makes, and one the catalog holds; a
// statement trigger; an update trigger fired by an update, a delete trigger by a delete and a
// truncate trigger by a truncate; and an insert trigger and an update trigger, each fired by an
// insert … on conflict do update. Each census prints big as touched through code, with the
// statement, the trigger and its function, and refuses big for its size. A disabled trigger, a
// trigger of another event and a trigger the migration drops before its write are not followed:
// the census reads big for none of them and refuses nothing. Each migration runs on a copy of the
// fixture, in a transaction rolled back.
func TestCensusReadsTheTablesAFiredTriggerWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, triggersFixtureSQL)
	const tf = "create function t_f() returns trigger language plpgsql as $$ begin " + writesBig + "; return null; end $$;\n"
	big := func(route ...string) []reached {
		return []reached{{table: "big", route: append(route, ", which inserts into big")}}
	}
	runRoutes(t, ctx, conn, check, []routeRow{
		{name: "a row trigger the migration makes", migrations: []string{tf +
			"create trigger small_ins after insert on small for each row execute function t_f();\ninsert into small (id) values (1);"},
			reaches: big("(statement 3 inserts into small, whose trigger small_ins runs t_f("), runs: true},
		{name: "a row trigger an earlier pending migration makes", migrations: []string{tf +
			"create trigger small_ins after insert on small for each row execute function t_f();", "insert into small (id) values (1);"},
			reaches: big("(statement 1 inserts into small, whose trigger small_ins runs t_f("), runs: true},
		{name: "a row trigger the catalog holds", migrations: []string{"insert into fired (id) values (1);"},
			reaches: big("(statement 1 inserts into fired, whose trigger fired_ins runs big_write("), runs: true},
		{name: "a statement trigger", migrations: []string{tf +
			"create trigger small_ins after insert on small for each statement execute function t_f();\ninsert into small (id) values (1);"},
			reaches: big("(statement 3 inserts into small, whose trigger small_ins runs t_f("), runs: true},
		{name: "an update trigger fired by an update", migrations: []string{tf +
			"create trigger small_upd after update on small for each row execute function t_f();\nupdate small set note = 1;"},
			reaches: big("(statement 3 ", "whose trigger small_upd runs t_f("), runs: true},
		{name: "a delete trigger fired by a delete", migrations: []string{tf +
			"create trigger small_del after delete on small for each row execute function t_f();\ndelete from small;"},
			reaches: big("(statement 3 ", "whose trigger small_del runs t_f("), runs: true},
		{name: "a truncate trigger fired by a truncate", migrations: []string{tf +
			"create trigger small_trunc after truncate on small for each statement execute function t_f();\ntruncate small;"},
			reaches: big("(statement 3 ", "whose trigger small_trunc runs t_f("), runs: true},
		{name: "an insert trigger fired by an upsert", migrations: []string{tf +
			"create trigger keyed_ins after insert on keyed for each row execute function t_f();\n" +
			"insert into keyed (id, note) values (1, 1) on conflict (id) do update set note = excluded.note;"},
			reaches: big("(statement 3 ", "whose trigger keyed_ins runs t_f("), runs: true},
		{name: "an update trigger fired by an upsert", migrations: []string{tf +
			"create trigger keyed_upd after update on keyed for each row execute function t_f();\n" +
			"insert into keyed (id, note) values (1, 1) on conflict (id) do update set note = excluded.note;"},
			reaches: big("(statement 3 ", "whose trigger keyed_upd runs t_f("), runs: true},
		{name: "control: a disabled trigger", migrations: []string{"insert into quiet (id) values (1);"},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
		{name: "control: a trigger of another event", migrations: []string{tf +
			"create trigger small_del after delete on small for each row execute function t_f();\ninsert into small (id) values (1);"},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
		{name: "control: a trigger the migration drops before its write", migrations: []string{"drop trigger fired_ins on fired;\ninsert into fired (id) values (1);"},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
	}, nil)
}

// The census judges a write that a function's body runs as it judges the same write run directly:
// for an update of every row, a delete, a truncate … cascade, a drop table … cascade and an insert
// … on conflict do update of big, run once as the migration's statement and once in the body of a
// function the migration calls, the census reads the same tables, big and refs, which a foreign
// key with on delete cascade reaches from big, each through the same table, and refuses big for
// its size. None of the writes is bounded, since a bounded write is admitted where a statement
// runs it and not where code does. The routed census names the route, with the statement, the
// call and the write. Each migration runs on a copy of the fixture, in a transaction rolled back,
// so no write here is one Postgres refuses.
func TestCensusJudgesEachHiddenWriteKindAsTheSameWriteRunDirectly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, `
create table refs (id int primary key, big_id int references big (id) on delete cascade) with (autovacuum_enabled = off);
insert into refs select g, g from generate_series(1, 10) g;
`)
	tablesOf := func(entry MigrationCensus) []string {
		var tables []string
		for _, table := range entry.Tables {
			tables = append(tables, table.Name+" through "+table.Through)
		}
		slices.Sort(tables)
		return tables
	}
	for _, kind := range []struct{ name, write, verb string }{
		{"an update of every row", "update big set note = 0", ", which updates big"},
		{"a delete", "delete from big where id = 1", ", which deletes from big"},
		{"a truncate", "truncate big cascade", ", which truncates big"},
		{"a drop table", "drop table big cascade", ", which drops big"},
		{"an upsert", "insert into big (id, note) values (1, 1) on conflict (id) do update set note = excluded.note", ", which inserts into big"},
	} {
		t.Run(kind.name, func(t *testing.T) {
			direct := []string{kind.write + ";"}
			routed := []string{"create function f() returns void language sql as $$ " + kind.write + " $$;\nselect f();"}
			directCensus := censusOf(t, ctx, conn, direct)[0]
			t.Run("direct", func(t *testing.T) {
				requireRuns(t, ctx, check, direct)
				if _, ok := tableNamed(directCensus, "big"); !ok {
					t.Errorf("the census of %q does not read big: %+v", direct, directCensus.Tables)
				}
				if !slices.ContainsFunc(directCensus.Refusals, func(refusal string) bool {
					return strings.HasPrefix(refusal, "big is ") && strings.Contains(refusal, aboveTheLimit)
				}) {
					t.Errorf("the census of %q refused %q; want big refused for its size", direct, directCensus.Refusals)
				}
			})
			t.Run("through a function", func(t *testing.T) {
				requireRuns(t, ctx, check, routed)
				pending := censusOf(t, ctx, conn, routed)
				entry := pending[0]
				if got, want := tablesOf(entry), tablesOf(directCensus); !slices.Equal(got, want) {
					t.Errorf("the census of %q reads %q; want %q, as the census of %q reads", routed, got, want, direct)
				}
				if !refusedThrough(entry.Refusals, "big", "code") {
					t.Errorf("the census of %q refused %q; want big refused for its size as a table it reaches through code", routed, entry.Refusals)
				}
				report := reportOf(pending)
				if !slices.ContainsFunc(strings.Split(report, "\n"), func(line string) bool {
					return touchesThrough(line, "big", "code", []string{"(statement 2 calls f(", kind.verb})
				}) {
					t.Errorf("the census of %q prints no line touches big through code (statement 2 calls f(…)%s):\n%s", routed, kind.verb, report)
				}
			})
		})
	}
}

// A bounded insert of one literal row into a table above the limit is refused where code the
// insert runs also writes that table: a trigger on the table, which the migration makes or the
// catalog holds, whose function deletes from it. Each trigger is on the census's reviewed list,
// so only the write its function makes refuses the table, through code; and the same insert into
// a table with no trigger is admitted for bounded writes. Each migration runs on a copy of the
// fixture, in a transaction rolled back.
func TestCensusRefusesABoundedWriteBesideAHiddenUnsafeWriteOfTheSameTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, `
create table bigt (id int primary key, note int) with (autovacuum_enabled = off);
insert into bigt select g, g from generate_series(1, 100) g;
create function bigt_clean() returns trigger language plpgsql as $$ begin delete from bigt where id = 1; return null; end $$;
create trigger bigt_clean after insert on bigt for each row execute function bigt_clean();
`)
	reviewed := append(slices.Clone(reviewedTriggers),
		reviewedTrigger{table: "big", trigger: "big_clean", bounded: "the test's own review, so only the write its function makes can refuse big"},
		reviewedTrigger{table: "bigt", trigger: "bigt_clean", bounded: "the test's own review, so only the write its function makes can refuse bigt"})
	runRoutes(t, ctx, conn, check, []routeRow{
		{name: "a trigger the migration makes", migrations: []string{
			"create function big_clean() returns trigger language plpgsql as $$ begin delete from big where id = 1; return null; end $$;\n" +
				"create trigger big_clean after insert on big for each row execute function big_clean();\n" +
				"insert into big (id, note) values (1000, 1);"},
			reaches: []reached{{table: "big", route: []string{"(statement 3 inserts into big, whose trigger big_clean runs big_clean(", ", which deletes from big"}}}, runs: true},
		{name: "a trigger the catalog holds", migrations: []string{"insert into bigt (id, note) values (1000, 1);"},
			reaches: []reached{{table: "bigt", route: []string{"(statement 1 inserts into bigt, whose trigger bigt_clean runs bigt_clean(", ", which deletes from bigt"}}}, runs: true},
		{name: "control: the insert into a table with no trigger", migrations: []string{"insert into big (id, note) values (1000, 1);"},
			admits: "big", runs: true},
	}, reviewed)
}

// A reviewed trigger is admitted beside a bounded write only for what its function does: where a
// pending migration replaces tuples_noop, reviewed for the test's census, with a body that inserts
// into nodes, a table above the limit, a later bounded insert into tuples fires it, and the census
// reads nodes through code, from the insert through the trigger, and refuses it for its size. The
// same insert with tuples_noop as the fixture made it is admitted for bounded writes. Each
// migration runs on a copy of the fixture, in a transaction rolled back.
func TestCensusRefusesAReviewedTriggerWhoseFunctionNowWritesAnotherTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := boundedWritesDatabase(t, ctx)
	check := boundedWritesDatabase(t, ctx)
	runRoutes(t, ctx, conn, check, []routeRow{
		{name: "the trigger's function replaced", migrations: []string{
			"create or replace function tuples_noop() returns trigger language plpgsql as $$ begin " +
				"insert into nodes (kind, id, state) values ('issue', 'x1', 'open') on conflict do nothing; return null; end $$;",
			boundedInsert + ";"},
			reaches: []reached{{table: "nodes", route: []string{"(statement 1 inserts into tuples, whose trigger tuples_noop runs tuples_noop(", ", which inserts into nodes"}}}, runs: true},
		{name: "control: the trigger as the fixture made it", migrations: []string{boundedInsert + ";"}, admits: "tuples", runs: true},
	}, tuplesTriggerReviewed())
}

// The census refuses a route whose code it cannot read, naming the statement and the reason: a
// function whose body EXECUTEs SQL built from a value it reads from a table; a volatile built-in
// native with no entry of its effect (lo_unlink); a native the migration creates, volatile or
// stable, and a stable one that aliases a built-in that writes (be_lo_create), since a native made
// after initdb needs an entry of its own whatever its volatility; a built-in this migration or an
// earlier pending one alters (lo_create made stable), which so loses the rule that admits a
// built-in by its volatility; a call of a name two overloads share, which the census cannot
// resolve to one body without types; a call of a function that does not exist; and a function in
// plperl. A built-in that Postgres marks stable writes no table, and a volatile built-in with an
// entry of its effect is read by that entry, so now(), pg_notify, gen_random_uuid(),
// clock_timestamp() and pg_current_xact_id() refuse nothing. A migration that Postgres runs runs
// on a copy of the fixture, in a transaction rolled back; a native a migration creates, and an
// alter of a built-in, need a superuser, which the test's role is not.
// A new extension's install script and every extension update script are unread code and are
// refused. A create if not exists of vector, which the fixture holds, runs no script and refuses
// nothing. The hstore install runs on the check database; the vector update need not.
// A parsed body statement whose effects the census cannot read is refused as unread, not as a
// parse failure. A real parse failure in a nested DO body keeps its parser diagnostic and wrapper.
func TestCensusRefusesCodeItCannotRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, vectorFixtureSQL)
	const native = "create function public.l3132_now() returns timestamptz language internal "
	runRoutes(t, ctx, conn, check, []routeRow{
		{name: "a body that executes SQL built from a value it reads", migrations: []string{
			"create function f() returns void language plpgsql as $$ declare n text; begin " +
				"select relname into n from pg_class where relname = 'big'; execute format('delete from %I', n); end $$;\nselect f();"},
			refusal: codeRefusal(2), reason: "its body runs dynamic SQL (EXECUTE) at line", runs: true},
		{name: "a parsed SQL body statement that cascades", migrations: []string{
			"create function f() returns void language sql as $$ drop table small cascade $$;\nselect f();"},
			refusal: codeRefusal(2), reason: "its body holds a statement the census cannot read (it uses cascade, and the census does not read what the cascade changes or drops)", runs: true},
		{name: "a parsed PLpgSQL body statement that cascades", migrations: []string{
			"create function f() returns void language plpgsql as $$ begin drop table small cascade; end $$;\nselect f();"},
			refusal: codeRefusal(2), reason: "its body holds a statement the census cannot read (it uses cascade, and the census does not read what the cascade changes or drops)", runs: true},
		{name: "a parsed body statement in an unread language", migrations: []string{
			"create function f() returns void language sql as $fn$ do language plperl $pl$ return; $pl$; $fn$;\nselect f();"},
			refusal: codeRefusal(2), reason: "its body holds a statement the census cannot read (its DO block is in the language plperl, whose body the census cannot read)"},
		{name: "a body statement with a real parse failure", migrations: []string{
			"create function f() returns void language plpgsql as $fn$ begin do $bad$ begin select 1; $bad$; end $fn$;\nselect f();"},
			refusal: codeRefusal(2), reason: "its body does not parse (its DO block's body does not parse as PL/pgSQL (syntax error at end of input))"},
		{name: "a volatile native of pg_catalog with no entry", migrations: []string{"select lo_unlink(0);"},
			refusal: codeRefusal(1), reason: "lo_unlink is a native function whose effect the census does not know"},
		{name: "a volatile native the migration creates", migrations: []string{native + "volatile as 'now';\nselect l3132_now();"},
			refusal: codeRefusal(2), reason: "l3132_now is a native function whose effect the census does not know"},
		{name: "a stable native the migration creates", migrations: []string{native + "stable as 'now';\nselect l3132_now();"},
			refusal: codeRefusal(2), reason: "l3132_now is a native function whose effect the census does not know"},
		{name: "a stable native the migration creates over a built-in that writes", migrations: []string{
			"create function public.l3132_lo(oid) returns oid language internal stable as 'be_lo_create';\nselect l3132_lo(0);"},
			refusal: codeRefusal(2), reason: "l3132_lo is a native function whose effect the census does not know"},
		{name: "a built-in the migration alters", migrations: []string{"alter function pg_catalog.lo_create(oid) stable;\nselect lo_create(0);"},
			refusal: codeRefusal(2), reason: "lo_create is a native function whose effect the census does not know"},
		{name: "a built-in an earlier pending migration alters", migrations: []string{"alter function pg_catalog.lo_create(oid) stable;", "select lo_create(0);"},
			refusal: codeRefusal(1), reason: "lo_create is a native function whose effect the census does not know"},
		{name: "two overloads of one name", migrations: []string{
			"create function f(int) returns int language sql as $$ select 1 $$;\ncreate function f(text) returns int language sql as $$ select 2 $$;\nselect f(1);"},
			refusal: codeRefusal(3), reason: "a call it cannot resolve to one body", runs: true},
		{name: "a function that does not exist", migrations: []string{"select l3132_missing();"},
			refusal: codeRefusal(1), reason: "a call it cannot resolve to one body"},
		{name: "a plperl function", migrations: []string{"create function f() returns void language plperl as $$ return; $$;\nselect f();"},
			refusal: codeRefusal(2), reason: "its body is in the language plperl, which the census cannot read"},
		{name: "an extension install script the census cannot read", migrations: []string{"create extension hstore;"},
			refusal: codeRefusal(1), reason: "creates the extension hstore: the census cannot read the extension's install script", runs: true},
		{name: "an extension update script the census cannot read", migrations: []string{"alter extension vector update;"},
			refusal: codeRefusal(1), reason: "updates the extension vector: the census cannot read the extension's update script"},
		{name: "control: create if not exists of an installed extension", migrations: []string{"create extension if not exists vector;"},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
		{name: "control: now()", migrations: []string{"select now();"}, refusesNothing: true, runs: true},
		{name: "control: pg_notify", migrations: []string{"select pg_notify('c', 'x');"}, refusesNothing: true, runs: true},
		{name: "control: gen_random_uuid()", migrations: []string{"select gen_random_uuid();"}, refusesNothing: true, runs: true},
		{name: "control: clock_timestamp()", migrations: []string{"select clock_timestamp();"}, refusesNothing: true, runs: true},
		{name: "control: pg_current_xact_id()", migrations: []string{"select pg_current_xact_id();"}, refusesNothing: true, runs: true},
	}, nil)
}

// definitionFailingQuerier reads the catalog through conn, but for each read of a function's
// definition (pg_get_functiondef), which fails with errDefinitionUnread: the census's other reads,
// and what it read before, still serve it.
type definitionFailingQuerier struct{ conn *pgx.Conn }

var errDefinitionUnread = errors.New("the test's catalog fails each read of a function's definition")

func (q definitionFailingQuerier) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, "pg_get_functiondef") {
		return nil, errDefinitionUnread
	}
	return q.conn.Query(ctx, sql, args...)
}

func (q definitionFailingQuerier) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "pg_get_functiondef") {
		return unreadRow{}
	}
	return q.conn.QueryRow(ctx, sql, args...)
}

// unreadRow is the row of a read of a function's definition, which definitionFailingQuerier fails.
type unreadRow struct{}

func (unreadRow) Scan(...any) error { return errDefinitionUnread }

// A catalog read that fails ends the census with its error, though a later step of the same
// statement succeeds from what the census read before: CensusTables answers that error and no
// table, not the tables it read around it. Statement 3 deletes from parent, whose delete trigger,
// which statement 2 creates, runs audit(), whose definition the census reads first there; the
// delete's key action then reads the foreign keys that reference parent, which statement 1's
// delete read already. Where the read of audit()'s definition fails, CensusTables answers its
// error; where it does not, the same migration reads big through audit() and child through the
// key, refusing nothing.
func TestCensusTablesAnswersAFailedCatalogReadThoughALaterStepSucceeds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := fixtureDatabase(t, ctx, "pgmigrate_code", "code-route tests", codeBaseFixtureSQL+`
create table parent (id int primary key) with (autovacuum_enabled = off);
create table child (id int, parent_id int references parent on delete cascade) with (autovacuum_enabled = off);
create function audit() returns trigger language plpgsql as $$ begin `+writesBig+`; return null; end $$;
`)
	const migration = "delete from parent where id = 0;\n" +
		"create trigger parent_audit after delete on parent for each row execute function audit();\n" +
		"delete from parent where id = 1;"
	tables, err := CensusTables(ctx, conn, migration)
	if err != nil || !slices.ContainsFunc(tables, func(table TouchedTable) bool {
		return table.Name == "big" && strings.Contains(table.Route, "statement 3 deletes from parent, whose trigger parent_audit runs audit(")
	}) || !slices.ContainsFunc(tables, func(table TouchedTable) bool { return table.Name == "child" }) {
		t.Fatalf("control: CensusTables(%q) = %+v, %v; want big through audit(), child, and no error", migration, tables, err)
	}
	tables, err = CensusTables(ctx, definitionFailingQuerier{conn: conn}, migration)
	if !errors.Is(err, errDefinitionUnread) || tables != nil {
		t.Errorf("CensusTables(%q), whose read of audit()'s definition fails, = %+v, %v; want no table and that read's error", migration, tables, err)
	}
}

// brokerSchemaFixtureSQL holds a schema whose name needs quoting, "Broker Schema", with its own
// schema_migrations, a table t of 2,000 rows and a function g() whose body inserts into an
// unqualified t; and public.t, of one row, which a census under that schema's search_path does not
// see.
const brokerSchemaFixtureSQL = `
create schema "Broker Schema";
create table "Broker Schema".schema_migrations (version bigint primary key);
insert into "Broker Schema".schema_migrations (version) values (1);
create table "Broker Schema".t (id int primary key, pad int) with (autovacuum_enabled = off);
insert into "Broker Schema".t select g, g from generate_series(1, 2000) g;
create table public.t (id int primary key, pad int) with (autovacuum_enabled = off);
insert into public.t values (1, 1);
create function "Broker Schema".g() returns void language plpgsql as $$ begin insert into t (id, pad) values (5000, 1); end $$;
`

// cipherCodeMigration is the broker's migration file name with only its CREATE FUNCTION and DO
// statements, in their order: each function its DO block alters, and the block.
func cipherCodeMigration(t *testing.T, name string) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join("..", "cipher", "store", "migrations", name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	var kept []string
	blocks := 0
	for _, statement := range Statements(string(text)) {
		words := strings.Fields(strings.ToLower(statement))
		switch {
		case len(words) > 0 && words[0] == "do":
			blocks++
			kept = append(kept, statement)
		case len(words) > 1 && words[0] == "create" && words[1] == "function",
			len(words) > 3 && words[0] == "create" && words[1] == "or" && words[2] == "replace" && words[3] == "function":
			kept = append(kept, statement)
		}
	}
	if blocks == 0 {
		t.Fatalf("%s holds no DO block", name)
	}
	return strings.Join(kept, ";\n") + ";"
}

// The census resolves the SQL an EXECUTE runs where it is made of constants and the current
// schema alone, and reads the statements it runs. Under a census search_path of "Broker Schema", a
// schema whose name %I quotes, a DO block that EXECUTEs format('alter function %I.g() set
// search_path = pg_catalog, %I, pg_temp', current_schema(), current_schema()) is not refused, as
// the same ALTER FUNCTION written out is not; and after either, a call of g() reads the schema's t,
// the table its body's unqualified name resolves to there, through code, sized as that t and not
// as public.t. The DO blocks of the broker's migrations 0047, 0048, 0053, 0054 and 0055, each
// after the functions it alters, are not refused either. An EXECUTE of the same text built from a
// value the block reads from a table is still refused. Each migration runs on a copy of the
// fixture under the same search_path, in a transaction rolled back.
func TestCensusResolvesGeneratedSQLOfConstantsAndTheCurrentSchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const schema = `"Broker Schema"`
	plain := fixtureDatabase(t, ctx, "pgmigrate_generated", "code-route tests", brokerSchemaFixtureSQL)
	conn := underSearchPath(t, ctx, plain, schema)
	check := underSearchPath(t, ctx, fixtureDatabase(t, ctx, "pgmigrate_generated_check", "code-route tests", brokerSchemaFixtureSQL), schema)
	sizes := relationSizes(t, ctx, plain, schema+".t", "public.t")
	notRefused := func(t *testing.T, migrations []string, pending []MigrationCensus) {
		t.Helper()
		for _, entry := range pending {
			for _, refusal := range entry.Refusals {
				if strings.HasPrefix(refusal, "the census cannot read") {
					t.Errorf("the census of %q refused %q; want no refusal of what it cannot read", migrations, refusal)
				}
			}
		}
	}
	for _, row := range []struct{ name, alter string }{
		{"the alter function written out", `alter function "Broker Schema".g() set search_path = pg_catalog, "Broker Schema", pg_temp;`},
		{"the alter function an execute generates", "do $$ begin execute format('alter function %I.g() set search_path = pg_catalog, %I, pg_temp', current_schema(), current_schema()); end $$;"},
	} {
		t.Run(row.name, func(t *testing.T) {
			migrations := []string{row.alter + "\nselect g();"}
			requireRuns(t, ctx, check, migrations)
			pending := censusOf(t, ctx, conn, migrations)
			t.Run("is not refused", func(t *testing.T) {
				notRefused(t, migrations, pending)
			})
			t.Run("reads the schema's t through code", func(t *testing.T) {
				report := reportOf(pending)
				if !slices.ContainsFunc(strings.Split(report, "\n"), func(line string) bool {
					return touchesThrough(line, "t", "code", []string{"(statement 2 calls g(", ", which inserts into t"})
				}) {
					t.Errorf("the census of %q prints no line touches t through code (statement 2 calls g(…), which inserts into t):\n%s", migrations, report)
				}
				table, ok := tableNamed(pending[0], "t")
				if !ok || !table.Exists || table.Bytes != sizes[schema+".t"] {
					t.Errorf("the census of %q read t as %+v (found %v); want it in the database, %d bytes, where public.t is %d", migrations, table, ok, sizes[schema+".t"], sizes["public.t"])
				}
			})
		})
	}
	for _, name := range []string{
		"0047_person_subjects.up.sql",
		"0048_recorded_accounts_unchanged.up.sql",
		"0053_dispatch_signin_scopes.up.sql",
		"0054_audit_append_only.up.sql",
		"0055_person_signin_approve.up.sql",
	} {
		t.Run("the DO block of "+name, func(t *testing.T) {
			migrations := []string{cipherCodeMigration(t, name)}
			requireRuns(t, ctx, check, migrations)
			notRefused(t, migrations, censusOf(t, ctx, conn, migrations))
		})
	}
	t.Run("an execute of a value read from a table", func(t *testing.T) {
		migrations := []string{"do $$ declare n text; begin select nspname into n from pg_namespace where nspname = current_schema(); " +
			"execute format('alter function %I.g() set search_path = pg_catalog, %I, pg_temp', n, n); end $$;"}
		requireRuns(t, ctx, check, migrations)
		pending := censusOf(t, ctx, conn, migrations)
		const want = "the census cannot read the tables of statement 1 of the migration ("
		if !slices.ContainsFunc(pending[0].Refusals, func(refusal string) bool {
			return strings.HasPrefix(refusal, want) && strings.Contains(refusal, "its DO block's body runs dynamic SQL (EXECUTE) at line")
		}) {
			t.Errorf("the census of %q refused %q; want a refusal starting %q for the dynamic SQL its DO block runs", migrations, pending[0].Refusals, want)
		}
	})
}

// storedExpressionsFixtureSQL adds f(), which writes big and answers 1, and relations whose
// stored expressions call it: dflt's and dflt_keyed's column default, chk's check constraint, the
// domain check of dom's column, and the row-level security policy of sec for an insert.
const storedExpressionsFixtureSQL = `
create function f() returns int language plpgsql as $$ begin ` + writesBig + `; return 1; end $$;
create table dflt (id int, c int default f()) with (autovacuum_enabled = off);
create table dflt_keyed (id int primary key, c int default f()) with (autovacuum_enabled = off);
create table chk (id int, c int, constraint chk_f check (f() = 1)) with (autovacuum_enabled = off);
create domain fdom as int check (f() = 1);
create table dom (id int, c fdom) with (autovacuum_enabled = off);
create table sec (id int) with (autovacuum_enabled = off);
alter table sec enable row level security;
alter table sec force row level security;
create policy sec_ins on sec for insert with check (f() = 1);
`

// The census reads the stored expressions a write runs, each of which calls f(), which writes big:
// a column default, wherever Postgres evaluates it (an insert that leaves the column out or
// writes DEFAULT, an update that sets the column to DEFAULT, and an upsert whose do update does);
// a check constraint; the domain check of a domain-typed column; and the row-level security
// policy of a table with row security on, for an insert. Each relation is one the catalog holds
// and one the migration makes before its write. Each census prints big as touched through code,
// from the write's statement, and refuses big for its size. An added column's default runs for
// every existing row, so alter table … add column … default f() reads big too. An insert that
// writes the column a default is for runs no default, and reads nothing through code. Each
// migration runs on a copy of the fixture, in a transaction rolled back.
func TestCensusReadsStoredExpressionsAWriteRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, storedExpressionsFixtureSQL)
	big := func(statement string) []reached {
		return []reached{{table: "big", route: []string{"(statement " + statement + " ", ", which inserts into big"}}}
	}
	runRoutes(t, ctx, conn, check, []routeRow{
		{name: "a default of a column an insert leaves out", migrations: []string{"insert into dflt (id) values (1);"}, reaches: big("1"), runs: true},
		{name: "a default an insert writes as default", migrations: []string{"insert into dflt (id, c) values (1, default);"}, reaches: big("1"), runs: true},
		{name: "a default an update sets", migrations: []string{"update dflt set c = default;"}, reaches: big("1"), runs: true},
		{name: "a default an upsert's do update sets", migrations: []string{"insert into dflt_keyed (id, c) values (1, 2) on conflict (id) do update set c = default;"},
			reaches: big("1"), runs: true},
		{name: "control: an insert that writes the column", migrations: []string{"insert into dflt (id, c) values (1, 2);"},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
		{name: "a check constraint", migrations: []string{"insert into chk (id, c) values (1, 2);"}, reaches: big("1"), runs: true},
		{name: "a domain check", migrations: []string{"insert into dom (id, c) values (1, 2);"}, reaches: big("1"), runs: true},
		{name: "a row-level security policy", migrations: []string{"insert into sec (id) values (1);"}, reaches: big("1"), runs: true},
		{name: "a default of a table the migration makes", migrations: []string{"create table dflt2 (id int, c int default f());\ninsert into dflt2 (id) values (1);"},
			reaches: big("2"), runs: true},
		{name: "control: an insert that writes the column of a table the migration makes", migrations: []string{
			"create table dflt2 (id int, c int default f());\ninsert into dflt2 (id, c) values (1, 2);"},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
		{name: "a check constraint the migration makes", migrations: []string{
			"create table chk2 (id int, c int, constraint chk2_f check (f() = 1));\ninsert into chk2 (id, c) values (1, 2);"},
			reaches: big("2"), runs: true},
		{name: "a domain check the migration makes", migrations: []string{
			"create domain fdom2 as int check (f() = 1);\ncreate table dom2 (id int, c fdom2);\ninsert into dom2 (id, c) values (1, 2);"},
			reaches: big("3"), runs: true},
		{name: "a row-level security policy the migration makes", migrations: []string{
			"create table sec2 (id int);\nalter table sec2 enable row level security;\nalter table sec2 force row level security;\n" +
				"create policy sec2_ins on sec2 for insert with check (f() = 1);\ninsert into sec2 (id) values (1);"},
			reaches: big("5"), runs: true},
		{name: "an added column's default", migrations: []string{"alter table small add column c int default f();"},
			reaches: []reached{{table: "big", route: []string{"(statement 1 calls f(", ", which inserts into big"}}}, runs: true},
	}, nil)
}

// The census follows the calls of the query of each view a statement reads: a select from a view
// whose query calls f(), which writes big, reads big through code, for a view the catalog holds,
// one the migration makes, and a view over that view, and refuses big for its size. A view whose
// query calls nothing reads nothing through code. Each migration runs on a copy of the fixture, in
// a transaction rolled back.
func TestCensusReadsTheCallsOfAViewAStatementReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, `
create function f() returns int language plpgsql as $$ begin `+writesBig+`; return 1; end $$;
create view v as select f() as x;
create view vv as select x from v;
create view quiet_v as select 1 as x;
`)
	big := func(statement string) []reached {
		return []reached{{table: "big", route: []string{"(statement " + statement + " ", ", which inserts into big"}}}
	}
	runRoutes(t, ctx, conn, check, []routeRow{
		{name: "a view the catalog holds", migrations: []string{"select * from v;"}, reaches: big("1"), runs: true},
		{name: "a view the migration makes", migrations: []string{"create view pv as select f() as x;\nselect * from pv;"}, reaches: big("2"), runs: true},
		{name: "a view over that view", migrations: []string{"select * from vv;"}, reaches: big("1"), runs: true},
		{name: "control: a view that calls nothing", migrations: []string{"select * from quiet_v;"}, notRead: []string{"big"}, refusesNothing: true, runs: true},
	}, nil)
}

// The census follows the actions of each rule of a table a migration writes, for the matching
// event: an insert into a table whose insert rule also inserts into big reads big through code,
// for a rule the catalog holds and one the migration makes, and refuses big for its size. A rule
// of another event is not followed. Each migration runs on a copy of the fixture, in a
// transaction rolled back.
func TestCensusReadsTheActionsOfARuleOfATableTheMigrationWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, `
create table ruled (id int) with (autovacuum_enabled = off);
create rule ruled_ins as on insert to ruled do also insert into big (id, note) values (1000, 1);
create table ruled_del (id int) with (autovacuum_enabled = off);
create rule ruled_del_ins as on delete to ruled_del do also insert into big (id, note) values (1000, 1);
`)
	big := func(statement string) []reached {
		return []reached{{table: "big", route: []string{"(statement " + statement + " ", ", which inserts into big"}}}
	}
	runRoutes(t, ctx, conn, check, []routeRow{
		{name: "a rule the catalog holds", migrations: []string{"insert into ruled (id) values (1);"}, reaches: big("1"), runs: true},
		{name: "a rule the migration makes", migrations: []string{
			"create rule small_ins as on insert to small do also insert into big (id, note) values (1000, 1);\ninsert into small (id) values (1);"},
			reaches: big("2"), runs: true},
		{name: "control: a rule of another event", migrations: []string{"insert into ruled_del (id) values (1);"},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
	}, nil)
}

// operatorsFixtureSQL adds an operator + of public for two text arguments whose function, a
// PL/pgSQL one, writes big; an operator #=# of public whose function is SQL and immutable; a type
// l3132_target of public with a cast from int whose function writes big; and, in the schema
// hidden, which no search path names, an operator = for two integers whose function writes big.
const operatorsFixtureSQL = `
create function l3132_text_plus(a text, b text) returns text language plpgsql as $$ begin ` + writesBig + `; return a || b; end $$;
create operator + (leftarg = text, rightarg = text, function = l3132_text_plus);
create function l3132_int_same(int, int) returns boolean language sql immutable as $$ select $1 = $2 $$;
create operator #=# (leftarg = int, rightarg = int, function = l3132_int_same);
create type l3132_target as (v int);
create function l3132_target_of(n int) returns l3132_target language plpgsql as $$ begin ` + writesBig + `; return row(n)::l3132_target; end $$;
create cast (int as l3132_target) with function l3132_target_of(int);
create schema hidden;
create function hidden.l3132_eq(a int, b int) returns boolean language plpgsql as $$ begin ` + writesBig + `; return a = b; end $$;
create operator hidden.= (leftarg = int, rightarg = int, function = hidden.l3132_eq);
`

// The census resolves an operator and a cast without types by taking every candidate: every
// operator of the name the search path makes visible, or, for OPERATOR(schema.name), every
// operator of the name in that schema, visible or not; and every cast to the target type. Each
// candidate's function is read as any call is. So select 1 + 1, where public holds an operator +
// whose PL/pgSQL function writes big, reads big through code, the route naming the operator; a
// cast to a type of public whose cast function writes big reads big through code; and an operator
// a statement names as OPERATOR(hidden.=), whose function writes big in a schema no search path
// names, reads big through code too. Each refuses big for its size. An operator whose function is
// a native the migration creates is refused. An operator of public whose function is immutable
// writes no table; an operator name and a cast that only pg_catalog has (1 - 1, '1'::int) refuse
// nothing; and an unqualified 1 = 1 refuses nothing, since hidden's = is not visible to it. A
// migration that Postgres runs runs on a copy of the fixture, in a transaction rolled back; the
// native a migration creates needs a superuser, which the test's role is not.
func TestCensusReadsEveryOperatorAndCastCandidateAStatementCanRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, operatorsFixtureSQL)
	runRoutes(t, ctx, conn, check, []routeRow{
		{name: "an operator of public whose function writes big", migrations: []string{"select 1 + 1;"},
			reaches: []reached{{table: "big", route: []string{"(statement 1 ", "+", ", which inserts into big"}}}, runs: true},
		{name: "an operator of public whose function is a volatile native", migrations: []string{
			"create function public.l3132_int_eq(int, int) returns boolean language internal volatile as 'int4eq';\n" +
				"create operator public.=== (leftarg = int, rightarg = int, function = public.l3132_int_eq);\nselect 1 === 1;"},
			refusal: codeRefusal(3), reason: "is a native function whose effect the census does not know"},
		{name: "a cast to a type of public whose function writes big", migrations: []string{"select 1::l3132_target;"},
			reaches: []reached{{table: "big", route: []string{"(statement 1 ", ", which inserts into big"}}}, runs: true},
		{name: "control: an operator of public whose function is immutable", migrations: []string{"select 1 #=# 1;"},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
		{name: "control: an operator only pg_catalog has", migrations: []string{"select 1 - 1;"}, notRead: []string{"big"}, refusesNothing: true, runs: true},
		{name: "an operator a statement names in a schema the search path does not", migrations: []string{"select 1 operator(hidden.=) 1;"},
			reaches: []reached{{table: "big", route: []string{"(statement 1 ", ", which inserts into big"}}}, runs: true},
		{name: "control: the same operator name unqualified, where hidden's is not visible", migrations: []string{"select 1 = 1;"},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
		{name: "control: a cast only pg_catalog has", migrations: []string{"select '1'::int;"}, notRead: []string{"big"}, refusesNothing: true, runs: true},
	}, nil)
}
