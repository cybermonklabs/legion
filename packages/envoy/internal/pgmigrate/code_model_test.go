package pgmigrate

import (
	"context"
	"testing"
)

// These cases exercise the ordered model independently of the fixed contract tests. Each SQL
// marked runs is executed on the second fixture before the census reads it on the first.
func TestCensusTracksPendingCodeIdentityAndTriggerState(t *testing.T) {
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
	}, nil)
}
