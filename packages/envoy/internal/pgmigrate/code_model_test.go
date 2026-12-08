package pgmigrate

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// These cases exercise the ordered model independently of the fixed contract tests. Each SQL
// marked runs is executed on the second fixture before the census reads it on the first.
func TestCensusTracksPendingCodeIdentityAndTriggerState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, triggersFixtureSQL+`
create schema elsewhere;
create table elsewhere.big (id int primary key, note int) with (autovacuum_enabled = off);
insert into elsewhere.big values (1, 1);
create function cat_f() returns void language sql as $$ `+writesBig+` $$;
create function atomic_cat() returns void language sql set search_path=elsewhere begin atomic `+writesBig+`; end;
create table parent (id int primary key);
create table child (id int primary key, parent_id int references parent(id) on delete cascade on update cascade);
insert into parent values (1);
insert into child values (1, 1);
`)
	big := []reached{{table: "big", route: []string{", which inserts into big"}}}
	const fn = "create function f() returns void language sql as $$ " + writesBig + " $$;\n"
	const trigger = "create trigger small_note after update of note on small for each statement execute function big_write();\n"
	runRoutes(t, ctx, conn, check, []routeRow{
		{name: "a pending function renamed", migrations: []string{fn + "alter function f() rename to moved; select moved();"}, reaches: big, runs: true},
		{name: "a catalog function moved to another schema", migrations: []string{"alter function cat_f() set schema elsewhere; select elsewhere.cat_f();"}, reaches: big, runs: true},
		{name: "a catalog atomic body keeps its bound names", migrations: []string{"select atomic_cat();"}, reaches: big, notRead: []string{"elsewhere.big"}, runs: true},
		{name: "a pending atomic body keeps its bound names", migrations: []string{"create function atomic_pending() returns void language sql set search_path=elsewhere begin atomic " + writesBig + "; end; select atomic_pending();"}, reaches: big, notRead: []string{"elsewhere.big"}, runs: true},
		{name: "a nested function inherits the caller's search path", migrations: []string{fn + "create function g() returns void language sql set search_path=elsewhere as $$ select public.f() $$; select g();"}, reaches: []reached{{table: "elsewhere.big", route: []string{"calls g(", "which calls f(", "inserts into elsewhere.big"}}}, runs: true},
		{name: "an atomic caller keeps its runtime path for a called string body", migrations: []string{fn + "create function g() returns void language sql set search_path=elsewhere begin atomic select public.f(); end; select g();"}, reaches: []reached{{table: "elsewhere.big", route: []string{"calls g(", "which calls f(", "inserts into elsewhere.big"}}}, runs: true},
		{name: "generated SQL takes the body's current schema", migrations: []string{"create function f() returns void language plpgsql set search_path=elsewhere as $fn$ begin execute format('insert into %I.big values (1000,1)', current_schema()); end $fn$; select f();"}, reaches: []reached{{table: "elsewhere.big", route: []string{"calls f(", "inserts into elsewhere.big"}}}, notRead: []string{"big"}, runs: true},
		{name: "a function argument default runs at a call that omits it", migrations: []string{"create function arg() returns int language sql as $$ " + writesBig + " returning id $$; create function f(n int default arg()) returns void language sql as $$ select 1 $$; select f();"}, reaches: big, runs: true},
		{name: "a named argument still leaves the other argument's default", migrations: []string{"create function arg() returns int language sql as $$ " + writesBig + " returning id $$; create function f(n int default arg(), m int default 0) returns void language sql as $$ select 1 $$; select f(m => 1);"}, reaches: big, runs: true},
		{name: "control: a supplied argument does not run its default", migrations: []string{"create function arg() returns int language sql as $$ " + writesBig + " returning id $$; create function f(n int default arg()) returns void language sql as $$ select 1 $$; select f(1);"}, notRead: []string{"big"}, refusesNothing: true, runs: true},
		{name: "a qualified alter resolves argument types on the calling path", migrations: []string{
			"create function elsewhere.f(n int) returns void language sql as $$ " + writesBig + " $$;\n" +
				"alter function elsewhere.f(int) set search_path = elsewhere, pg_catalog; select elsewhere.f(1);"},
			reaches: []reached{{table: "elsewhere.big", route: []string{"calls f(", ", which inserts into elsewhere.big"}}}, runs: true},
		{name: "a pending function renamed after its trigger binds it", migrations: []string{
			"create function tf() returns trigger language plpgsql as $$ begin " + writesBig + "; return null; end $$;\n" +
				"create trigger small_ins after insert on small execute function tf(); alter function tf() rename to moved; insert into small values (1, 1);"}, reaches: big, runs: true},
		{name: "a function whose last argument has a default", migrations: []string{
			"create function f(n int default 1) returns void language sql as $$ " + writesBig + " $$; select f();"}, reaches: big, runs: true},
		{name: "a variadic function", migrations: []string{
			"create function f(variadic n int[]) returns void language sql as $$ " + writesBig + " $$; select f(1, 2);"}, reaches: big, runs: true},
		{name: "a function replaced between calls inside a DO block", migrations: []string{
			"create function f() returns void language sql as $$ select 1 $$;\n" +
				"do $do$ begin perform f(); execute $sql$create or replace function f() returns void language sql as '" + writesBig + "'$sql$; perform f(); end $do$;"}, reaches: big, runs: true},
		{name: "a trigger enabled between writes inside a DO block", migrations: []string{
			"do $$ begin insert into quiet values (1, 1); alter table quiet enable trigger quiet_ins; insert into quiet values (2, 2); end $$;"}, reaches: big, runs: true},
		{name: "an UPDATE OF trigger for a named column", migrations: []string{trigger + "update small set note=1;"}, reaches: big, runs: true},
		{name: "an UPDATE OF trigger after another update in one DO block", migrations: []string{trigger + "do $$ begin update small set id=1; update small set note=1; end $$;"}, reaches: big, runs: true},
		{name: "control: an UPDATE OF trigger for another column", migrations: []string{trigger + "update small set id=1;"}, notRead: []string{"big"}, refusesNothing: true, runs: true},
		{name: "control: a trigger enabled only on a replica", migrations: []string{"alter table fired enable replica trigger fired_ins; insert into fired values (1, 1);"}, notRead: []string{"big"}, refusesNothing: true, runs: true},
		{name: "an always enabled trigger", migrations: []string{"alter table quiet enable always trigger quiet_ins; insert into quiet values (1, 1);"}, reaches: big, runs: true},
		{name: "a trigger whose WHEN is false", migrations: []string{"create trigger small_ins after insert on small for each row when (false) execute function big_write(); insert into small values (1, 1);"}, reaches: big, runs: true},
		{name: "a trigger fired by a cascaded delete", migrations: []string{"create trigger child_del after delete on child execute function big_write(); delete from parent where id=1;"}, reaches: big, runs: true},
		{name: "an UPDATE OF trigger fired by a cascaded update", migrations: []string{"create trigger child_upd after update of parent_id on child execute function big_write(); update parent set id=2;"}, reaches: big, runs: true},
		{name: "a pending cast", migrations: []string{
			"create type target as (id int); create function target_of(n int) returns target language plpgsql as $$ begin " + writesBig + "; return row(n)::target; end $$;\n" +
				"create cast (int as target) with function target_of(int); select 1::target;"}, reaches: big, runs: true},
		// An entry of volatileNativeEffects describes the built-in. Postgres keeps pg_notify's oid
		// across this create or replace, which a superuser may run, but runs be_lo_create.
		{name: "a built-in replaced with another implementation keeps no entry", migrations: []string{
			"create or replace function pg_catalog.pg_notify(text, text) returns void language internal volatile as 'be_lo_create';\nselect pg_notify('c', 'x');"},
			refusal: codeRefusal(2), reason: "pg_notify is a native function whose effect the census does not know"},
		{name: "a built-in replaced in an earlier pending migration keeps no entry", migrations: []string{
			"create or replace function pg_catalog.pg_notify(text, text) returns void language internal volatile as 'be_lo_create';", "select pg_notify('c', 'x');"},
			refusal: codeRefusal(1), reason: "pg_notify is a native function whose effect the census does not know"},
		{name: "a built-in renamed to the name of an entry keeps no entry", migrations: []string{
			"alter function pg_catalog.lo_unlink(oid) rename to pg_notify;\nselect pg_notify(0);"},
			refusal: codeRefusal(2), reason: "pg_notify is a native function whose effect the census does not know"},
		{name: "control: a built-in whose volatility alone is altered keeps its entry", migrations: []string{
			"alter function pg_catalog.pg_notify(text, text) stable;\nselect pg_notify('c', 'x');"}, refusesNothing: true},
	}, nil)
}

// storedModelFixtureSQL adds f(), which writes big and answers 1; ruled, whose insert rule also
// inserts into big; chk, whose check calls f(); dflt, whose column default calls f(); ddef, whose
// column is of a domain whose default calls f(); implicit_dflt, whose default 5 Postgres coerces
// to boxed through an implicit cast whose function writes big, which pg_get_expr does not print
// and pg_depend records; mv, a materialized view whose query calls mvf(), which writes
// public.big, since Postgres runs that query under the search_path pg_catalog, pg_temp; fv, a
// view whose query calls f(), and reads_view(), whose body reads fv; and tv, a view of big whose
// instead of insert trigger writes no table.
const storedModelFixtureSQL = `
create function f() returns int language plpgsql as $$ begin ` + writesBig + `; return 1; end $$;
create table ruled (id int) with (autovacuum_enabled = off);
create rule ruled_ins as on insert to ruled do also insert into big (id, note) values (1000, 1);
create table chk (id int, c int, constraint chk_f check (f() = 1)) with (autovacuum_enabled = off);
create table dflt (id int, c int default f()) with (autovacuum_enabled = off);
create domain ddom as int default f();
create table ddef (id int, c ddom) with (autovacuum_enabled = off);
create type boxed as (v int);
create function boxed_of(n int) returns boxed language plpgsql as $$ begin ` + writesBig + `; return row(n)::boxed; end $$;
create cast (int as boxed) with function boxed_of(int) as implicit;
create table implicit_dflt (id int, b boxed default 5) with (autovacuum_enabled = off);
create function mvf() returns int language plpgsql as $$ begin insert into public.big (id, note) values (1000, 1) on conflict do nothing; return 1; end $$;
create materialized view mv as select mvf() as x;
create view fv as select f() as x;
create function reads_view() returns void language plpgsql as $$ begin perform x from fv; end $$;
create function tv_noop() returns trigger language plpgsql as $$ begin return new; end $$;
create view tv as select * from big;
create trigger tv_ins instead of insert on tv for each row execute function tv_noop();
`

// These cases hold the model of stored expressions, rules and views to the statement order of
// pending changes, beyond the fixed contract tests: a rule or a check dropped, a rule disabled
// and a default dropped before the write run nothing; a default set, and one renamed with its
// column, run where the write leaves the column out or sets it to DEFAULT; a domain's default
// runs for a column that has none; a call only pg_depend names is followed; a refresh runs a
// materialized view's query, which a select of it does not; and a view a body reads runs its
// query. Each SQL marked runs is executed on the second fixture before the census reads it.
func TestCensusTracksPendingStoredExpressionsRulesAndViews(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, storedModelFixtureSQL)
	big := func(route ...string) []reached {
		return []reached{{table: "big", route: append(route, ", which inserts into big")}}
	}
	runRoutes(t, ctx, conn, check, []routeRow{
		{name: "control: a rule the migration drops before its write", migrations: []string{"drop rule ruled_ins on ruled;\ninsert into ruled (id) values (1);"},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
		{name: "control: a rule the migration disables", migrations: []string{"alter table ruled disable rule ruled_ins;\ninsert into ruled (id) values (1);"},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
		{name: "control: a check the migration drops", migrations: []string{"alter table chk drop constraint chk_f;\ninsert into chk (id, c) values (1, 2);"},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
		{name: "control: a default the migration drops", migrations: []string{"alter table dflt alter column c drop default;\ninsert into dflt (id) values (1);"},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
		{name: "a default the migration sets", migrations: []string{"alter table small add column c int;\nalter table small alter column c set default f();\ninsert into small (id) values (1);"},
			reaches: big("(statement 3 inserts into small, which runs the default of c, which calls f("), runs: true},
		{name: "a default renamed with its column", migrations: []string{"alter table dflt rename column c to d;\nupdate dflt set d = default;"},
			reaches: big("(statement 2 updates dflt, which runs the default of d, which calls f("), runs: true},
		{name: "a domain's default for a column an insert leaves out", migrations: []string{"insert into ddef (id) values (1);"},
			reaches: big("(statement 1 inserts into ddef, which runs the default of c, of the domain ddom, which calls f("), runs: true},
		{name: "an implicit cast's function only pg_depend records", migrations: []string{"insert into implicit_dflt (id) values (1);"},
			reaches: big("(statement 1 inserts into implicit_dflt, which runs the default of b, which calls boxed_of("), runs: true},
		{name: "a refresh of a materialized view", migrations: []string{"refresh materialized view mv;"},
			reaches: big("(statement 1 refreshes the materialized view mv, which calls mvf("), runs: true},
		{name: "control: a select of a materialized view", migrations: []string{"select * from mv;"},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
		{name: "a view a function's body reads", migrations: []string{"select reads_view();"},
			reaches: big("(statement 1 calls reads_view(", ", which reads the view fv, which calls f("), runs: true},
	}, nil)
	// An instead of trigger takes the insert over, so Postgres writes and locks no base table:
	// the census still reads big, as a table only a route reaches.
	t.Run("a write through a view whose instead of trigger takes it over", func(t *testing.T) {
		const sql = "insert into tv (id, note) values (1000, 1);"
		requireRuns(t, ctx, check, []string{sql})
		tables, err := CensusTables(ctx, conn, sql)
		if err != nil || !slices.Contains(tables, TouchedTable{Name: "big", Route: "statement 1 inserts into tv, a view whose query reads big", Via: "a view", Conditional: true}) {
			t.Errorf("CensusTables(%q) = %+v, %v; want big through the view, Conditional", sql, tables, err)
		}
	})
}

// The census reads a catalog expression, a view's query and a rule's actions through Postgres's
// deparse (pg_get_expr, pg_get_viewdef, pg_get_ruledef), which takes ACCESS SHARE on each
// relation they name for as long as it reads that relation's column names. Behind another
// session's ACCESS EXCLUSIVE it waits out the census's lock_timeout, and the census refuses the
// migration rather than fail: a write of the held table, whose default the census cannot read, is
// refused once, for the table whose reads wait behind the same lock; a read of a view of it,
// which the census does not size, is refused for the view's query it cannot read.
func TestCensusRefusesCodeALockKeepsItFromReading(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := fixtureDatabase(t, ctx, "pgmigrate_code_locked", "code-route tests", codeBaseFixtureSQL+`
create table held (id int, c int default 1) with (autovacuum_enabled = off);
create view held_v as select * from held;
`)
	holder, err := pgx.ConnectConfig(ctx, conn.Config())
	if err != nil {
		t.Fatalf("connect the holder: %v", err)
	}
	t.Cleanup(func() { holder.Close(context.Background()) })
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder's transaction: %v", err)
	}
	if _, err := tx.Exec(ctx, "lock table held in access exclusive mode"); err != nil {
		t.Fatalf("lock held: %v", err)
	}
	census := func(t *testing.T, sql string) MigrationCensus {
		t.Helper()
		report, err := (Locking{Timeout: 300 * time.Millisecond}).Census(ctx, conn, []Migration{{Version: 2, Name: "0002_row.up.sql", SQL: sql}}, "schema_migrations", CensusOptions{TableLimit: 1})
		if err != nil {
			t.Fatalf("census of %q: %v", sql, err)
		}
		return report.Pending[0]
	}
	t.Run("a write of the held table", func(t *testing.T) {
		entry := census(t, "insert into held (id) values (1);")
		if want := "could not read held within 300ms (SQLSTATE 55P03)"; len(entry.Refusals) != 1 || !strings.HasPrefix(entry.Refusals[0], want) {
			t.Errorf("refusals = %q, want one starting %q", entry.Refusals, want)
		}
	})
	t.Run("a read of a view of the held table", func(t *testing.T) {
		entry := census(t, "select * from held_v;")
		if len(entry.Refusals) != 1 || !strings.HasPrefix(entry.Refusals[0], codeRefusal(1)) || !strings.Contains(entry.Refusals[0], "the view held_v has no definition the census can read") || !strings.Contains(entry.Refusals[0], "SQLSTATE 55P03") {
			t.Errorf("refusals = %q, want one refusing the query of held_v for the lock", entry.Refusals)
		}
	})
}
