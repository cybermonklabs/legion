package pgmigrate

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg"
)

func placedOf(t *testing.T, sql string) []Placed {
	t.Helper()
	reading, err := ReadPieces(sql)
	if err != nil {
		t.Fatalf("ReadPieces(%q): %v", shortSQL(sql), err)
	}
	var placed []Placed
	for _, piece := range reading.Pieces {
		if piece.Err != nil {
			t.Fatalf("ReadPieces(%q) reads %q: %v", shortSQL(sql), shortSQL(piece.Text), piece.Err)
		}
		placed = append(placed, piece.Placed...)
	}
	return placed
}

func refusalsOf(t *testing.T, sql string) []string {
	t.Helper()
	var refusals []string
	for _, p := range placedOf(t, sql) {
		why, fix := AnySizeRefusal(p)
		if why == "" {
			continue
		}
		if fix == "" {
			t.Errorf("the refusal %q of %q names no fix", why, sql)
		}
		refusals = append(refusals, why+": "+fix)
	}
	return refusals
}

func TestAnySizeRefusalRefusesEachForm(t *testing.T) {
	t.Parallel()
	inDo := func(body string) string { return "do $$ " + body + " $$" }
	function := func(body string) string {
		return "create function f() returns void language plpgsql as $f$ " + body + " $f$"
	}
	top := func(st Statement) Placed { return Placed{Statement: st} }
	body := func(st Statement) Placed { return Placed{Statement: st, InBody: true} }
	inFunction := func(st Statement) Placed { return Placed{Statement: st, InBody: true, Function: true} }
	template := func(st Statement) Placed { return Placed{Statement: st, InBody: true, Template: true} }
	allowed := Placed{}
	for _, row := range []struct {
		sql     string
		refused Placed
		dynamic string
	}{
		{"create event trigger e on ddl_command_start execute function f()", top(Unclassified{}), ""},
		{"copy t from program 'cat'", top(Unclassified{}), ""},
		{"create table t (c int) frobnicate", top(Unclassified{}), ""},
		{inDo("begin execute 'select 1'; end"), body(DynamicSQL{}), dynamicLiteral},
		{inDo("declare r record; begin for r in execute 'select 1' loop end loop; end"), body(DynamicSQL{}), dynamicLiteral},
		{inDo("declare q text := 'select 1'; begin execute q; end"), body(DynamicSQL{}), ""},
		{inDo("begin execute format('select %s', 'x'); end"), body(DynamicSQL{}), dynamicTemplate},
		{inDo("declare v text; begin execute format('alter table t add constraint k %s not valid', v); end"), body(PlaceholderConstraint{}), ""},
		{inDo("begin execute format('alter %I things rename to small_t', 'index'); end"), template(DynamicSQL{}), dynamicKeyword},
		{inDo("begin reindex table t; end"), body(ReindexTable{}), ""},
		{inDo("begin if false then alter table t rename to u; end if; end"), body(RenameRelation{}), ""},
		{function("begin create index x on t (c); end"), inFunction(IndexBuildStatement{}), ""},
		{function("begin alter table l inherit p; end"), inFunction(UnclassifiedAlter{}), ""},
		{inDo("begin execute format('create index x on %I (c)', 't'); end"), template(IndexBuildStatement{}), ""},
		{"do 'begin alter table t add constraint u unique (c); end'", body(AddIndexConstraint{}), ""},
		{inDo("begin execute format('alter table t add constraint k check (c <> %L)', public.f()); end"), template(TableStatement{}), ""},
		{inDo("begin execute format('alter table t add constraint k check (c <> %L)', public.d '1'); end"), template(TableStatement{}), ""},
		{inDo("begin execute format('alter table t add constraint u unique (c)') using public.f(); end"), Placed{Statement: AddIndexConstraint{}, InBody: true, Template: true, Using: true}, ""},
		{inDo("begin begin alter table t add constraint u unique (c); exception when others then null; end; end"), Placed{Statement: AddIndexConstraint{}, InBody: true, Handled: true}, ""},
		{inDo("begin begin if true then alter table t add constraint u unique (c); end if; end; exception when others then null; end"), Placed{Statement: AddIndexConstraint{}, InBody: true, Handled: true}, ""},
		{"alter table p attach partition c for values in (public.f())", allowed, ""},
		{"create table c partition of p for values from (now()) to (maxvalue)", allowed, ""},
		{"create table c partition of p for values in ('1'::int)", allowed, ""},
		{"alter table p attach partition c for values from (minvalue) to (-5)", allowed, ""},
		{"create table c partition of p for values with (modulus 4, remainder 0)", allowed, ""},
		{"alter table p attach partition c default", allowed, ""},
		{inDo("begin execute format('alter table p attach partition c for values in (%L)', 'x'); end"), template(AttachPartition{}), ""},
		{"create domain d as integer check (public.f() is not null)", top(AlterDomain{}), ""},
		{"create domain d as integer default f()", top(AlterDomain{}), ""},
		{"alter domain d add constraint c check (pg_catalog.query_to_xml('select 1', true, false, '') is not null)", top(AlterDomain{}), ""},
		{"alter domain d set default public.f()", top(AlterDomain{}), ""},
		{"create domain d as integer check (value operator(public.===) 0)", top(AlterDomain{}), ""},
		{"create domain d as integer check (value operator(===) 0)", top(AlterDomain{}), ""},
		{"create domain d as integer check (value === 0)", top(AlterDomain{}), ""},
		{"alter domain d add constraint c check (value::public.t is not null)", top(AlterDomain{}), ""},
		{"create domain d as integer check (cast(value as t) is not null)", top(AlterDomain{}), ""},
		{"create domain d as text default public.t '1'", top(AlterDomain{}), ""},
		{"create domain d as text check (value like 'a%' and value <> public.t 'b')", top(AlterDomain{}), ""},
		{"create domain d as numeric(10,2) check (value > 0)", allowed, ""},
		{`create domain d as integer check (value > "PI"())`, top(AlterDomain{}), ""},
		{`create domain d as double precision default "PI"()`, top(AlterDomain{}), ""},
		{"create domain d as double precision default s.pi()", top(AlterDomain{}), ""},
		{"create domain d as double precision default pg_catalog.pi()", allowed, ""},
		{"create domain d as character varying(40) default lower('X')", allowed, ""},
		{"alter domain d add constraint c check (value is not null)", allowed, ""},
		{"create domain d as text check (value operator(pg_catalog.~~) 'a%' and value != '' and value::text ~ '^[a-z]' and cast(value as varchar(9)) like 'x%' escape '!')", allowed, ""},
		{"create domain d as timestamptz check (value at time zone 'UTC' > timestamp '2020-01-01' and value < now() + interval '1' day)", allowed, ""},
		{"create domain d as text check (value is distinct from '' and char_length(value) <= 40)", allowed, ""},
		{"create domain d as bigint default nextval('public.graph_commit_position_seq')", allowed, ""},
		{"create domain d as bigint default pg_catalog.nextval('s'::regclass) check (value <> pg_catalog.currval('s') and value <> setval('s', 1))", allowed, ""},
		{"create operator public.=== (leftarg = integer, rightarg = integer, function = public.imm2)", top(NoTable{}), ""},
		{"alter operator public.=== (integer, integer) set (restrict = eqsel)", top(NoTable{}), ""},
		{"alter operator public.=== (integer, integer) owner to r", top(NoTable{}), ""},
		{"create operator class ib_ops for type integer using btree as operator 1 <, function 1 btint4cmp(integer, integer)", top(NoTable{}), ""},
		{"create operator family ib_fam using btree", top(NoTable{}), ""},
		{"alter operator family ib_fam using btree add function 1 (integer, integer) btint4cmp(integer, integer)", top(NoTable{}), ""},
		{"create cast (integer as ib_c) with function ib_to_c(integer)", top(NoTable{}), ""},
		{"create aggregate ib_sum(integer) (sfunc = int4pl, stype = integer)", top(NoTable{}), ""},
		{"create or replace aggregate ib_sum(integer) (sfunc = int4pl, stype = integer)", top(NoTable{}), ""},
		{"create type ib_base (input = ib_in, output = ib_out)", top(NoTable{}), ""},
		{"create type ib_range as range (subtype = float8, subtype_diff = float8mi)", top(NoTable{}), ""},
		{"create type ib_range as range (subtype = int4, canonical = ib_canonical)", top(NoTable{}), ""},
		{"create type ib_range as range (subtype = int4, multirange_type_name = ib_ranges)", allowed, ""},
		{"alter operator class ib_ops using btree rename to ib_ops2", allowed, ""},
		{"drop operator if exists public.=== (integer, integer)", allowed, ""},
		{inDo("begin execute format('insert into %I (k) values (1) on conflict (k) do nothing', 't'); end"), template(DML{}), ""},
		{inDo("begin execute format('insert into t (k) values (1) on conflict (%I) do nothing', 'k'); end"), template(DML{}), ""},
		{inDo("begin execute format('insert into t (k) values (1) on conflict on constraint %I do nothing', 'k'); end"), template(DML{}), ""},
		{"create temporary table t (c int)", top(CreateTable{}), ""},
		{"create table pg_temp.t (c int)", top(CreateTable{}), ""},
		{"create temporary table int4 (a text, b text)", top(CreateTable{}), ""},
		{"create temp view v as select 1", top(NoTable{}), ""},
		{"create temp sequence q", top(NoTable{}), ""},
		{"create table s.t (c int)", top(CreateTable{}), ""},
		{"drop table if exists s.t", top(NoTable{}), ""},
		{"insert into s.t values (1)", top(DML{}), ""},
		{"lock table s.t in share mode", top(TableStatement{}), ""},
		{"create index x on s.t (c)", top(IndexBuildStatement{}), ""},
		{"alter table s.t add column c int", top(AddColumn{}), ""},
		{"alter table t set schema s", top(RenameRelation{}), ""},
		{"create view s.v as select 1", top(NoTable{}), ""},
		{"alter sequence s.q owned by none", top(NoTable{}), ""},
		{"create table c (x int) inherits (s.p)", top(CreateTable{}), ""},
		{"create table c partition of s.p for values in (1)", top(CreateTable{}), ""},
		{"update pg_settings set setting = 'x' where name = 'search_path'", top(DML{}), ""},
		{"create schema s", top(NoTable{}), ""},
		{"drop schema s cascade", top(NoTable{}), ""},
		{"create function s.f() returns int language sql as 'select 1'", top(CreateFunction{}), ""},
		{"create type s.e as enum ('a')", top(CreateType{}), ""},
		{"create domain s.d as int", top(AlterDomain{}), ""},
		{"create domain pg_temp.text as pg_catalog.text check (value is distinct from 'x')", top(AlterDomain{}), ""},
		{"set local search_path = public, pg_temp", top(NoTable{}), ""},
		{"set search_path to s", top(NoTable{}), ""},
		{"set schema 's'", top(NoTable{}), ""},
		{"reset search_path", top(NoTable{}), ""},
		{"reset all", top(NoTable{}), ""},
		{"set standard_conforming_strings = off", top(NoTable{}), ""},
		{"select set_config('search_path', 's, public', true)", top(NoTable{}), ""},
		{inDo("begin perform set_config('search_path', 's', true); end"), body(NoTable{}), ""},
		{inDo("begin perform set_config('standard_conforming_strings', 'off', true); end"), body(NoTable{}), ""},
		{inDo("declare v text; begin v := set_config('search_path', 'x', true); end"), body(NoTable{}), ""},
		{"select set_config(name, 'x', true) from t", top(NoTable{}), ""},
		{"alter role current_user set search_path = s, public", top(NoTable{}), ""},
		{"alter role r in database d reset all", top(NoTable{}), ""},
		{"alter database d set standard_conforming_strings = off", top(NoTable{}), ""},
		{inDo("begin execute format('alter role %I set %I = %L', 'r', 'search_path', 's'); end"), template(NoTable{}), ""},
		{"create function f() returns int language sql set standard_conforming_strings = off as 'select 1'", top(CreateFunction{}), ""},
		{"alter function f() set standard_conforming_strings to off", top(AlterFunction{}), ""},
		{"set local enable_partition_pruning = off", top(NoTable{}), ""},
		{"set constraint_exclusion to off", top(NoTable{}), ""},
		{"reset max_parallel_workers_per_gather", top(NoTable{}), ""},
		{"set session debug_parallel_query = on", top(NoTable{}), ""},
		{"SET Track_Counts TO off", top(NoTable{}), ""},
		{"select set_config('enable_partition_pruning', 'off', true)", top(NoTable{}), ""},
		{"select pg_catalog.set_config('track_counts', 'off', true)", top(NoTable{}), ""},
		{"select set_config(E'search_path', 's', true)", top(NoTable{}), ""},
		{"select set_config($q$lock_timeout$q$, '1s', true)", top(NoTable{}), ""},
		{"select set_config('lock_'\n'timeout', '1s', true)", top(NoTable{}), ""},
		{`set "search_path" = s`, top(NoTable{}), ""},
		{"set local myext.pruning = off", top(NoTable{}), ""},
		{"alter role r set debug_parallel_query = on", top(NoTable{}), ""},
		{"alter user r reset track_counts", top(NoTable{}), ""},
		{"alter database d reset constraint_exclusion", top(NoTable{}), ""},
		{"alter database d reset all", top(NoTable{}), ""},
		{"create function f() returns int language sql set max_parallel_workers_per_gather = 0 as 'select 1'", top(CreateFunction{}), ""},
		{"alter function f() set enable_partition_pruning = off", top(AlterFunction{}), ""},
		{"alter routine f() reset track_counts", top(AlterFunction{}), ""},
		{"do $$\n#variable_conflict use_variable\nbegin perform 1; end $$", allowed, ""},
		{"create function f() returns void language plpgsql as $f$ #variable_conflict use_column\nbegin perform 1; end $f$", allowed, ""},
		{"do $$\n#print_strict_params on\nbegin perform 1; end $$", allowed, ""},
		{"create materialized view m as select 1", top(Unclassified{}), ""},
		{"create function public.format(text, integer) returns text language sql as 'select 1'", top(CreateFunction{}), ""},
		{"create type text as enum ('a')", top(CreateType{}), ""},
		{"create domain uuid as text", top(AlterDomain{}), ""},
		{"alter type e rename to int4", top(RenameType{}), ""},
		{inDo(`begin perform 'a\'' ; select 1; --'; end`), body(DynamicSQL{}), dynamicBackslash},
		{"alter function f() rename to g", top(RenameFunction{}), ""},
		{"alter function f() set schema s", top(RenameFunction{}), ""},
		{"alter schema s rename to s2", top(RenameSchema{}), ""},
		{"alter type c alter attribute a type bigint", top(AlterTypeAttribute{}), ""},
		{"create function f() returns void language plpython3u as $$ pass $$", inFunction(DynamicSQL{}), dynamicLanguage},
		{"do language plpython3u $$ pass $$", body(DynamicSQL{}), dynamicLanguage},
		{"create role r nologin", allowed, ""},
		{inDo("begin if not exists (select from pg_catalog.pg_roles where rolname = 'r') then create role r; end if; grant r to current_user; end"), allowed, ""},
		{"grant r to current_user with set true, inherit false", allowed, ""},
		{inDo("begin execute format('alter role %I in database %I set statement_timeout = %L', current_user, current_database(), '30s'); end"), allowed, ""},
		{"create function f() returns trigger language plpgsql as $f$ begin lock table t in row exclusive mode; return new; end $f$", allowed, ""},
		{inDo("begin lock table t; update t set c = 1; insert into t values (1); truncate t; end"), allowed, ""},
		{"select set_config('lock_timeout', '1s', true)", allowed, ""},
		{"set local lock_timeout = '1s'", allowed, ""},
		{"select set_config('dispatch.priority_members_exclusive', 'on', true)", allowed, ""},
		{"set local statement_timeout = '77s'", allowed, ""},
		{"alter function f() reset search_path", allowed, ""},
		{"alter procedure p() reset all", allowed, ""},
		{"create function f() returns void language plpgsql security definer set search_path = public, pg_temp as $f$ begin perform 1; end $f$", allowed, ""},
		{"alter function f() security definer set search_path = public, pg_temp", allowed, ""},
		{"select relname from pg_class", allowed, ""},
		{"select * from pg_catalog.pg_class", allowed, ""},
		{inDo("begin execute format('insert into %I (a) values (1)', 't'); end"), template(DML{}), ""},
		{inDo("begin execute format('insert into public.%I (a) values (1)', 't'); end"), allowed, ""},
		{"create policy p on t using (true)", allowed, ""},
		{"alter default privileges grant select on tables to r", allowed, ""},
		{"alter table t enable row level security", allowed, ""},
		{"alter sequence q owned by t.c", allowed, ""},
		{"create table t (c int)", allowed, ""},
		{"create view v as select 1", allowed, ""},
		{"create schema if not exists public", allowed, ""},
		{"create trigger g before insert on t for each row execute function f()", allowed, ""},
	} {
		t.Run(row.sql, func(t *testing.T) {
			var refused []Placed
			for _, p := range placedOf(t, row.sql) {
				why, fix := AnySizeRefusal(p)
				if why == "" {
					continue
				}
				if fix == "" {
					t.Errorf("AnySizeRefusal refuses %#v with no remedy", p)
				}
				refused = append(refused, p)
			}
			if row.refused.Statement == nil {
				if len(refused) != 0 {
					t.Fatalf("AnySizeRefusal refuses %#v; want every statement of %q allowed", refused, row.sql)
				}
				return
			}
			if !slices.ContainsFunc(refused, func(p Placed) bool {
				why, _ := AnySizeRefusal(p)
				return reflect.TypeOf(p.Statement) == reflect.TypeOf(row.refused.Statement) &&
					p.InBody == row.refused.InBody && p.Function == row.refused.Function && p.Template == row.refused.Template &&
					p.Handled == row.refused.Handled && p.Using == row.refused.Using && (row.dynamic == "" || why == row.dynamic)
			}) {
				t.Fatalf("AnySizeRefusal of %q refuses %#v; want a refused %T placed in body=%t function=%t template=%t handled=%t using=%t",
					row.sql, refused, row.refused.Statement, row.refused.InBody, row.refused.Function, row.refused.Template, row.refused.Handled, row.refused.Using)
			}
		})
	}
}

func TestAnySizeRefusalRefusesUnconfinedTemplateTargetsAndDottedPlaceholders(t *testing.T) {
	t.Parallel()
	template := func(sql string) string { return "do $$ begin execute format('" + sql + "', 't'); end $$" }
	unknown := RelationName{Placeholder: "%I"}
	writes, locks := confinementRefusal("writes", unknown), confinementRefusal("locks", unknown)
	callee := anySize{dynamicCallee, fixCallee}
	for _, row := range []struct {
		sql  string
		want anySize
	}{
		{"insert into %I (a) values (1)", writes},
		{"update %I set a = 1", writes},
		{"update only %I set a = 1", writes},
		{"update %I * set a = 1", writes},
		{"delete from %I", writes},
		{"delete from only %I where a = 1", writes},
		{"merge into %I as m using public.ib_source s on m.a = s.a when matched then delete", writes},
		{"with w as (insert into %I (a) values (1) returning a) select a from w", writes},
		{"with w as (delete from %I returning a) select a from w", writes},
		{"truncate %I", writes},
		{"truncate only %I", writes},
		{"truncate table public.ib_a, %I", writes},
		{"lock table %I in access share mode", locks},
		{"lock table only %I in access share mode", locks},
		{"lock table public.ib_a, %I in access share mode", locks},
		{"lock %I", locks},
		{"insert into %I (k) values (1) on conflict (k) do nothing", conflictRefusal},
		{"insert into public.%I (k) values (1) on conflict (k) do nothing", conflictRefusal},
		{"insert into %I.ib_a (a) values (1)", relationRefusal("writes", RelationName{Name: "ib_a", Placeholder: "%I", SchemaPlaceholder: "%I"}, false)},
		{"select s.%I from public.ib_source s", callee},
		{"select (s).%I from public.ib_source s", callee},
		{"select public.ib_source.%I from public.ib_source", callee},
		{"select 1 from public.ib_source s where s.%I > 0", callee},
		{"select 1 from public.ib_source s order by s.%I", callee},
		{"insert into public.ib_sink (a) select a.id from public.ib_a a join public.ib_b b on a.%I = b.id", callee},
		{"update public.ib_sink set a = s.%I from public.ib_source s", callee},
		{"update public.ib_sink set a = 1 returning ib_sink.%I", callee},
		{"insert into public.%I (a) values (1)", anySize{}},
		{"update public.%I set a = 1", anySize{}},
		{"update public.%I * set a = 1", anySize{}},
		{"delete from public.%I", anySize{}},
		{"merge into public.%I as m using public.ib_source s on m.a = s.a when matched then delete", anySize{}},
		{"with w as (insert into public.%I (a) values (1) returning a) select a from w", anySize{}},
		{"truncate only public.%I", anySize{}},
		{"lock table public.%I in access share mode", anySize{}},
		{"select a from %I", anySize{}},
		{"insert into public.ib_sink (a) select a from %I", anySize{}},
		{"update public.ib_sink set a = 1 from %I s where s.a = ib_sink.a", anySize{}},
		{"delete from public.ib_sink using %I s where s.a = ib_sink.a", anySize{}},
		{"select a.id from public.ib_a a join public.ib_b b using (%I)", anySize{}},
		{"select a.%I from public.ib_a a", callee},
		{"select %I from public.ib_a", anySize{}},
	} {
		t.Run(row.sql, func(t *testing.T) {
			sql := template(row.sql)
			if _, err := parseTree(strings.ReplaceAll(strings.ReplaceAll(row.sql, "%I", "ib_t"), "''", "'")); err != nil {
				t.Fatalf("PostgreSQL refuses the rendered template %q: %v", row.sql, err)
			}
			var got []anySize
			for _, p := range placedOf(t, sql) {
				if why, fix := AnySizeRefusal(p); why != "" {
					got = append(got, anySize{why, fix})
				}
			}
			switch {
			case row.want == anySize{} && len(got) != 0:
				t.Fatalf("AnySizeRefusal refuses %q with %v; want it admitted", row.sql, got)
			case row.want != anySize{} && (len(got) == 0 || got[0] != row.want):
				t.Fatalf("AnySizeRefusal of %q = %v; want first %v", row.sql, got, row.want)
			}
		})
	}
}

// Over Dispatch's embedded set, AnySizeRefusal meets a rule only in the landed texts that
// store.AdmittedAnySize admits as written, which the guard and Dispatch's added_migrations*_test
// parts admit by their checksum.
func TestAnySizeRefusalMeetsOnlyTheListedLandedTexts(t *testing.T) {
	t.Parallel()
	listed := []string{"0043", "0044", "20261220063613", "20261221081300", "20261221081302"}
	texts := dispatchMigrations(t)
	var met []string
	var unlisted []string
	for _, name := range sortedNames(texts) {
		refusals := refusalsOf(t, texts[name])
		if len(refusals) == 0 {
			continue
		}
		version := name[:strings.IndexByte(name, '_')]
		met = append(met, version)
		if !slices.Contains(listed, version) {
			unlisted = append(unlisted, name+": "+strings.Join(refusals, "; "))
		}
	}
	if len(unlisted) != 0 || !slices.Equal(met, listed) {
		t.Fatalf("the landed texts that meet a rule are %q, want %q; the ones the list leaves out:\n%s", met, listed, strings.Join(unlisted, "\n"))
	}
}

// The names AnySizeRefusal counts as pg_catalog's are the test server's: each function's and
// procedure's, each type's, each relation's and each operator's in pg_catalog.
func TestAnySizeCatalogNamesAreTheTestServers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	for _, row := range []struct {
		query string
		names map[string]bool
	}{
		{"select distinct proname::text from pg_proc where pronamespace = 'pg_catalog'::regnamespace", catalogFunctionNames},
		{"select distinct typname::text from pg_type where typnamespace = 'pg_catalog'::regnamespace", catalogTypeNames},
		{"select distinct relname::text from pg_class where relnamespace = 'pg_catalog'::regnamespace", catalogRelationNames},
		{"select distinct oprname::text from pg_operator where oprnamespace = 'pg_catalog'::regnamespace", catalogOperatorNames},
	} {
		rows, err := conn.Query(ctx, row.query)
		if err != nil {
			t.Fatal(err)
		}
		var server []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatal(err)
			}
			server = append(server, name)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		slices.Sort(server)
		if held := slices.Sorted(maps.Keys(row.names)); !slices.Equal(held, server) {
			t.Errorf("%s: the reader holds %d names, the server %d; the reader's %q, the server's %q", row.query, len(held), len(server), held, server)
		}
	}
}

// Each function QueryFunctions names is a pg_catalog function of the test server, and the
// sequence functions that write only their sequence are none of them.
func TestAnySizeQueryFunctionsAreTheTestServers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	names := QueryFunctions()
	var held []string
	if err := conn.QueryRow(ctx, `select coalesce(array_agg(distinct proname::text collate "C" order by proname::text collate "C"), '{}') from pg_proc
		where pronamespace = 'pg_catalog'::regnamespace and proname = any($1)`, names).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(held, names) {
		t.Errorf("QueryFunctions names %q, of which the server's pg_catalog holds %q", names, held)
	}
	for _, sequence := range []string{"nextval", "currval", "setval"} {
		if queryFunctions[sequence] {
			t.Errorf("QueryFunctions names %s, which writes only its sequence", sequence)
		}
	}
}

// ReadPieces places each statement of a do body, of a defined function's body and of an execute's
// format template, a body of a language the reader does not read among them. At is where the
// statement that runs it starts in its piece: the statement itself at top level and, at its own
// nesting, in a do body written in a dollar quote, a label's for its loop, and the execute's
// statement for a template's; and -1 in a function's body and in a body written in a '…' or E'…'
// literal. ValueArgs says that each argument of a template's format call is a declared variable
// or a string or number constant with no type, and not a call, a typed constant, a bare keyword
// or an undeclared name; Using that the template's execute has a using clause, after an into or
// in a for loop too; and Handled that a block with an exception clause holds the statement, in a
// handler or a nested block too.
func TestReadPiecesPlacesBodiesAndTemplates(t *testing.T) {
	t.Parallel()
	type place struct {
		inBody, template bool
		at               string
		valueArgs        bool
		using, handled   bool
	}
	const (
		key   = "alter table t add constraint u unique (c)"
		check = "execute format('alter table t add constraint k check (c <> %L)', "
	)
	for _, row := range []struct {
		sql  string
		want []place
	}{
		{"select 1;\n" + key, []place{{at: "select 1"}, {at: key}}},
		{"create function f() returns void language plpython3u as $$ pass $$", []place{{at: "create function"}, {inBody: true}}},
		{"create function f() returns void language c as 'lib', 'f'", []place{{at: "create function"}, {inBody: true}}},
		{"create function f() returns void language plpgsql as $f$ begin perform 1; end $f$", []place{{at: "create function"}, {inBody: true}}},
		{"do $$ begin perform 1; execute format('insert into %I (a) values (1)', 't'); end $$",
			[]place{{inBody: true, at: "perform 1"}, {inBody: true, template: true, at: "execute format('insert", valueArgs: true}}},
		{"do $$ begin for i in 1..2 loop if i = 2 then " + key + "; else insert into t values (i); end if; end loop; end $$",
			[]place{{inBody: true, at: key}, {inBody: true, at: "insert into t values (i)"}}},
		{"do $b$ declare v text := 'x'; r record; begin <<l>> for r in execute format('select %L', v) loop " +
			check + "public.f()); " + check + "v); " + check + "'y'); " + check + "1); end loop; end $b$",
			[]place{
				{inBody: true, template: true, at: "<<l>> for r in execute", valueArgs: true},
				{inBody: true, template: true, at: check + "public.f())"},
				{inBody: true, template: true, at: check + "v)", valueArgs: true},
				{inBody: true, template: true, at: check + "'y')", valueArgs: true},
				{inBody: true, template: true, at: check + "1)", valueArgs: true},
			}},
		{"do 'begin " + key + "; end'", []place{{inBody: true}}},
		{"do E'begin " + key + "; end'", []place{{inBody: true}}},
		{"do $b$ declare v text := 'x'; begin " + check + "'1'::int); " + check + "public.d '1'); " + check + "current_user); " +
			check + "B'1'); " + check + "E'x'); " + check + "w); end $b$",
			[]place{
				{inBody: true, template: true, at: check + "'1'::int)"},
				{inBody: true, template: true, at: check + "public.d '1')"},
				{inBody: true, template: true, at: check + "current_user)"},
				{inBody: true, template: true, at: check + "B'1')"},
				{inBody: true, template: true, at: check + "E'x')", valueArgs: true},
				{inBody: true, template: true, at: check + "w)"},
			}},
		{"do $b$ declare v text := 'x'; r record; begin " + check + "v) using v; " + check + "v) into r; " +
			"for r in execute format('select %L', v) using v loop end loop; end $b$",
			[]place{
				{inBody: true, template: true, at: check + "v) using", valueArgs: true, using: true},
				{inBody: true, template: true, at: check + "v) into", valueArgs: true},
				{inBody: true, template: true, at: "for r in execute", valueArgs: true, using: true},
			}},
		{"do $$ begin begin " + key + "; exception when others then " + key + "; end; begin begin " + key + "; end; exception when others then null; end; " + key + "; end $$",
			[]place{
				{inBody: true, at: key + "; exception", handled: true},
				{inBody: true, at: key + "; end; begin", handled: true},
				{inBody: true, at: key + "; end; exception", handled: true},
				{inBody: true, at: key + "; end $$"},
			}},
	} {
		t.Run(row.sql, func(t *testing.T) {
			reading, err := ReadPieces(row.sql)
			if err != nil {
				t.Fatal(err)
			}
			type inPiece struct {
				placed Placed
				text   string
			}
			var placed []inPiece
			for _, piece := range reading.Pieces {
				if piece.Err != nil {
					t.Fatal(piece.Err)
				}
				for _, p := range piece.Placed {
					placed = append(placed, inPiece{p, piece.Text})
				}
			}
			if len(placed) != len(row.want) {
				t.Fatalf("ReadPieces(%q) gives %d statements (%#v), want %d", row.sql, len(placed), placed, len(row.want))
			}
			for i, in := range placed {
				p, want := in.placed, row.want[i]
				at := "at -1"
				if p.At >= 0 && p.At <= len(in.text) {
					at = "at " + strconv.Quote(in.text[p.At:])
				}
				placedAt := p.At == -1 && want.at == "" || want.at != "" && p.At >= 0 && p.At <= len(in.text) && strings.HasPrefix(in.text[p.At:], want.at)
				if p.InBody != want.inBody || p.Template != want.template || p.ValueArgs != want.valueArgs || p.Using != want.using || p.Handled != want.handled || !placedAt {
					t.Errorf("ReadPieces(%q)'s statement %d is %#v %s; want %+v", row.sql, i, p, at, want)
				}
			}
		})
	}
	t.Run("a body of a language the reader does not read is refused", func(t *testing.T) {
		placed := placedOf(t, "create function f() returns void language plpython3u as $$ pass $$")
		why, _ := AnySizeRefusal(placed[len(placed)-1])
		if _, ok := placed[len(placed)-1].Statement.(DynamicSQL); !ok || why == "" {
			t.Fatalf("the plpython3u body reads as %#v, which AnySizeRefusal admits", placed)
		}
	})
}

// BodyDDL lifts a template's DDL only where the template holds no %I: a name a placeholder gives
// can stand for the relation a foreign key references or the index a constraint takes, which no
// reader of the text can resolve, so a %L or a %s stands only for a value.
func TestBodyDDLLiftsATemplateOnlyWhereItsNamesAreLiteral(t *testing.T) {
	t.Parallel()
	body := func(statement string) string { return "do $$ begin " + statement + "; end $$" }
	for _, row := range []struct {
		sql  string
		lift bool
	}{
		{body("execute format('alter table t add constraint k foreign key (c) references %I (id)', 'u')"), false},
		{body("execute format('alter table t add constraint k unique using index %I', 'i')"), false},
		{body("execute format('alter table %I add constraint k check (c <> 0)', 't')"), false},
		{body("execute format('alter table t add constraint k check (c <> %L)', 'x')"), true},
		{body("alter table t add constraint k foreign key (c) references u (id)"), true},
	} {
		t.Run(row.sql, func(t *testing.T) {
			placed := placedOf(t, row.sql)
			lifted := slices.ContainsFunc(placed, BodyDDL)
			if lifted != row.lift {
				t.Errorf("BodyDDL lifts a statement of %q: %t, want %t (%#v)", row.sql, lifted, row.lift, placed)
			}
		})
	}
}

// StatementTexts gives each top-level statement's text as the reader splits it, a begin atomic
// body and a do body's semicolons kept inside their statement, and the texts joined with ";\n"
// run as the text runs.
func TestReadStatementsSplitsStatementTexts(t *testing.T) {
	t.Parallel()
	atomic := "create function ib_texts_f() returns int language sql begin atomic select 1; select 2; end"
	do := "do $$ begin perform 1; perform 'a;b'; end $$"
	dollar := "select $q$;-- not a comment;$q$ as s"
	sql := "-- a comment outside every statement\n" + atomic + ";\n/* another */ " + do + ";\n" + dollar + " -- trailing\n;\n"
	texts, err := StatementTexts(sql)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{atomic, do, dollar}; !slices.Equal(texts, want) {
		t.Fatalf("StatementTexts = %q, want %q", texts, want)
	}
	joined := strings.Join(texts, ";\n")
	again, err := StatementTexts(joined)
	if err != nil || !slices.Equal(again, texts) {
		t.Fatalf("StatementTexts of the joined texts = %q, %v; want %q", again, err, texts)
	}
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, joined); err != nil {
		t.Fatalf("the joined texts do not run: %v", err)
	}
	var two int
	if err := tx.QueryRow(ctx, "select ib_texts_f()").Scan(&two); err != nil || two != 2 {
		t.Fatalf("ib_texts_f() = %d, %v; want 2, its begin atomic body whole", two, err)
	}
}

// ReadPieces reads each piece of every Dispatch migration, and of a do body whose measure offsets
// count in the piece, from one lexing of the whole text, as it reads that piece's text alone, and
// its checksum is TokenChecksum's; a text the lexer refuses is its error.
func TestReadPiecesReadsEachPieceAsItsTextAlone(t *testing.T) {
	t.Parallel()
	texts := dispatchMigrations(t)
	texts["body"] = "create table ib_p (c int);\ndo $$ begin if true then alter table ib_p add constraint k check (c > 0); end if; end $$;\n"
	for _, name := range sortedNames(texts) {
		sql := texts[name]
		reading, err := ReadPieces(sql)
		if err != nil {
			t.Fatalf("%s: ReadPieces: %v", name, err)
		}
		if checksum, _ := TokenChecksum(sql); reading.Checksum != checksum {
			t.Errorf("%s: ReadPieces' checksum %s, TokenChecksum %s", name, reading.Checksum, checksum)
		}
		pieces, _ := StatementTexts(sql)
		if len(reading.Pieces) != len(pieces) {
			t.Fatalf("%s: ReadPieces gives %d pieces, StatementTexts %d", name, len(reading.Pieces), len(pieces))
		}
		for i, text := range pieces {
			got := reading.Pieces[i]
			alone, err := ReadPieces(text)
			if err != nil || len(alone.Pieces) != 1 {
				t.Fatalf("%s piece %d: ReadPieces of %q alone gives %d pieces, %v; want one", name, i, text, len(alone.Pieces), err)
			}
			want := alone.Pieces[0]
			if got.Text != text || sql[got.Start:got.End] != text || fmt.Sprint(got.Err) != fmt.Sprint(want.Err) || !reflect.DeepEqual(got.Placed, want.Placed) || !reflect.DeepEqual(got.Calls, want.Calls) || !reflect.DeepEqual(got.ExecutedCalls, want.ExecutedCalls) || !reflect.DeepEqual(got.RetainedCalls, want.RetainedCalls) {
				t.Errorf("%s piece %d: ReadPieces reads %q as %+v, %v, %v, %v, %v; alone as %+v, %v, %v, %v, %v", name, i, text, got.Placed, got.Calls, got.ExecutedCalls, got.RetainedCalls, got.Err, want.Placed, want.Calls, want.ExecutedCalls, want.RetainedCalls, want.Err)
			}
		}
	}
	if _, err := ReadPieces("select 'unended"); err == nil {
		t.Error("ReadPieces read a text the lexer refuses")
	}
}

func TestReadPiecesKeepsExecutingCallsApartFromDormantDefinitions(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sql string
		executed  []string
		dormant   bool
	}{
		{name: "top level call", sql: "select ib_live()", executed: []string{"ib_live"}},
		{name: "quoted sql definition", sql: "create function ib_wrapper() returns int language sql as $$ select ib_dormant() $$", dormant: true},
		{name: "quoted plpgsql definition", sql: "create function ib_wrapper() returns void language plpgsql as $$ begin perform ib_dormant(); end $$", dormant: true},
		{name: "procedure definition", sql: "create procedure ib_wrapper() language sql as $$ select ib_dormant() $$", dormant: true},
		{name: "begin atomic definition", sql: "create function ib_wrapper() returns int language sql begin atomic select ib_dormant(); end", dormant: true},
		{name: "return definition", sql: "create function ib_wrapper() returns int language sql return ib_dormant()", dormant: true},
		{name: "executing do", sql: "do $$ begin perform ib_live(); end $$", executed: []string{"ib_live"}},
		{name: "executing template", sql: "do $$ begin execute format('select ib_live()'); end $$", executed: []string{"ib_live"}},
		{name: "mixed do with quoted definition", sql: "do $$ begin create function ib_wrapper() returns int language sql as $f$ select ib_dormant() $f$; perform ib_live(); end $$", executed: []string{"ib_live"}, dormant: true},
		{name: "mixed do with return definition", sql: "do $$ begin create function ib_wrapper() returns int language sql return ib_dormant(); perform ib_live(); end $$", executed: []string{"ib_live"}, dormant: true},
		{name: "mixed do with atomic definition", sql: "do $$ begin create function ib_wrapper() returns int language sql begin atomic select ib_dormant(); end; perform ib_live(); end $$", executed: []string{"ib_live"}, dormant: true},
		{name: "nested do inside definition", sql: "create procedure ib_wrapper() language plpgsql as $f$ begin do $$ begin perform ib_dormant(); end $$; end $f$", dormant: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			reading, err := ReadPieces(row.sql)
			if err != nil || len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil {
				t.Fatalf("ReadPieces(%q) = %+v, %v", row.sql, reading, err)
			}
			piece := reading.Pieces[0]
			var executed []string
			for _, call := range piece.ExecutedCalls {
				if strings.HasPrefix(call.Name, "ib_") {
					executed = append(executed, call.Name)
				}
			}
			if !slices.Equal(executed, row.executed) {
				t.Errorf("executing calls %q, want %q", executed, row.executed)
			}
			if row.dormant && !slices.Contains(piece.Calls, RelationName{Name: "ib_dormant"}) {
				t.Error("the complete call inventory lost the dormant body's call")
			}
		})
	}
}

func TestFollowExecutedCallsKeepsNestedDefinitionsDormant(t *testing.T) {
	t.Parallel()
	definitions := map[string][]CreateFunction{
		"ib_outer":   {{Name: RelationName{Name: "ib_outer"}, Language: "plpgsql", Body: "begin create function ib_wrapper() returns int language sql return ib_dormant(); perform ib_live(); end"}},
		"ib_dormant": {{Name: RelationName{Name: "ib_dormant"}, Language: "sql", Body: "truncate ib_hidden"}},
		"ib_live":    {{Name: RelationName{Name: "ib_live"}, Language: "sql", Body: "truncate ib_visible"}},
	}
	define := func(call RelationName) []CreateFunction { return definitions[call.Name] }
	var bodies FunctionBodies
	followed, err := bodies.FollowExecutedCalls([]RelationName{{Name: "ib_outer"}}, define)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	declared := false
	for _, next := range followed {
		switch s := next.Statement.(type) {
		case CreateFunction:
			declared = s.Name.Name == "ib_wrapper"
		case Truncate:
			tables = append(tables, s.Table.Name)
		}
	}
	if !declared || len(followed) != 3 || !slices.Equal(tables, []string{"ib_visible"}) {
		t.Errorf("executed traversal declares wrapper=%t, has %d statements and truncates %q, want true, 3 and [ib_visible]", declared, len(followed), tables)
	}
	all, err := bodies.FollowCalls([]RelationName{{Name: "ib_outer"}}, define)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(all, func(next FollowedStatement) bool {
		s, ok := next.Statement.(Truncate)
		return ok && s.Table.Name == "ib_hidden"
	}) {
		t.Error("the complete traversal lost the dormant definition's call")
	}
}

func TestReadPiecesRetainsTriggerCallsWithoutExecutingThem(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{
		"create trigger ib_trigger before insert on things for each row execute function ib_future()",
		"create constraint trigger ib_trigger after insert on things deferrable for each row execute procedure public.ib_future()",
		"do $$ begin create trigger ib_trigger before insert on things for each row execute function ib_future(); end $$",
	} {
		reading, err := ReadPieces(sql)
		if err != nil || len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil {
			t.Fatalf("ReadPieces(%q) = %+v, %v", sql, reading, err)
		}
		piece, call := reading.Pieces[0], (RelationName{Name: "ib_future"})
		if !slices.Contains(piece.Calls, call) || !slices.Contains(piece.RetainedCalls, call) || slices.Contains(piece.ExecutedCalls, call) {
			t.Errorf("%q: all=%v retained=%v executed=%v", sql, piece.Calls, piece.RetainedCalls, piece.ExecutedCalls)
		}
	}
}

func TestFollowExecutedCallsResolvesExecutingNestedDefinitions(t *testing.T) {
	t.Parallel()
	for _, callInner := range []bool{false, true} {
		body := "begin create function ib_inner() returns void language sql as $i$ truncate ib_changed $i$;"
		if callInner {
			body += " perform ib_inner();"
		}
		body += " end"
		outer := CreateFunction{Name: RelationName{Name: "ib_outer"}, Language: "plpgsql", Body: body}
		var bodies FunctionBodies
		followed, err := bodies.FollowExecutedCalls([]RelationName{{Name: "ib_outer"}, {Name: "ib_unknown_external"}}, func(call RelationName) []CreateFunction {
			if call.Name == "ib_outer" {
				return []CreateFunction{outer}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		changed := slices.ContainsFunc(followed, func(f FollowedStatement) bool {
			s, ok := f.Statement.(Truncate)
			return ok && s.Table.Name == "ib_changed" && !f.Retained
		})
		if changed != callInner {
			t.Errorf("callInner=%t: truncate followed=%t, statements=%+v", callInner, changed, followed)
		}
	}
}

func TestReadPiecesMarksRoleSelectingSetConfig(t *testing.T) {
	t.Parallel()
	for _, setting := range []string{"role", "session_authorization", "ROLE"} {
		placed := placedOf(t, "select set_config('"+setting+"', 'pg_database_owner', true)")
		if !slices.ContainsFunc(placed, func(p Placed) bool {
			st, ok := p.Statement.(NoTable)
			return ok && st.Head == "set_config" && st.ChangesRole
		}) {
			t.Errorf("set_config(%q) has no role-changing statement: %+v", setting, placed)
		}
	}
}

// The reader fills CreateTable.PartitionOf and Inherits, and DML.Writes and Conflicts, of insert …
// select, insert … on conflict, update, create table … as and select … into, as libpg_query's
// tree reads them, a body's and a template's on conflict included.
func TestReadStatementsReadsWritesAndParents(t *testing.T) {
	t.Parallel()
	name := func(n string) RelationName { return RelationName{Name: n} }
	for _, row := range []struct {
		sql  string
		want []Statement
	}{
		{"create table c partition of p for values in (1)", []Statement{CreateTable{Table: name("c"), PartitionOf: name("p")}}},
		{"create table c partition of p default partition by list (x)", []Statement{CreateTable{Table: name("c"), PartitionOf: name("p"), Partitioned: true}}},
		{"create table c (x int) inherits (p, public.q)", []Statement{CreateTable{Table: name("c"), Inherits: []RelationName{name("p"), name("q")}}}},
		{"create table t2 as select * from big join small using (id)", []Statement{CreateTable{Table: name("t2")}}},
		{"create table t2 as select * from big with no data", []Statement{CreateTable{Table: name("t2")}}},
		{"select * into t2 from big", []Statement{CreateTable{Table: name("t2")}}},
		{"insert into t values (1)", []Statement{DML{Writes: []RelationName{name("t")}}}},
		{"insert into t select * from a, (select * from b) x where exists (select from c)", []Statement{DML{Writes: []RelationName{name("t")}}}},
		{"insert into t (a) with recursive w(n) as (select 1 union all select n + 1 from w) select n from w, big", []Statement{
			DML{Writes: []RelationName{name("t")}}}},
		{"with d as (delete from big returning *) insert into t select * from d", []Statement{
			DML{Writes: []RelationName{name("big"), name("t")}}}},
		{"update t set c = u.c from u where u.id = t.id", []Statement{DML{Writes: []RelationName{name("t")}}}},
		{"delete from t using u where u.id = t.id", []Statement{DML{Writes: []RelationName{name("t")}}}},
		{"insert into t select * from generate_series(1, 10) g", []Statement{DML{Writes: []RelationName{name("t")}}}},
		{"select * from big", []Statement{DML{}}},
		{"insert into t select * from f() with ordinality as g(a, n) on conflict (k) do nothing", []Statement{
			DML{Writes: []RelationName{name("t")}, Conflicts: []Conflict{{Table: name("t"), Target: "(k)"}}}}},
		{"insert into t values (1) on conflict do nothing", []Statement{
			DML{Writes: []RelationName{name("t")}, Conflicts: []Conflict{{Table: name("t")}}}}},
		{"insert into public.t as x values (1) on conflict on constraint t_k do update set c = 1", []Statement{
			DML{Writes: []RelationName{name("t")}, Conflicts: []Conflict{{Table: name("t"), Target: "on constraint t_k"}}}}},
		{"insert into t values (1) on conflict (lower(k), \"K\") where k is not null do nothing", []Statement{
			DML{Writes: []RelationName{name("t")}, Conflicts: []Conflict{{Table: name("t"), Target: "(lower(k), \"K\") where k is not null"}}}}},
		{"with w as (insert into u values (1) on conflict (k) do nothing returning *) insert into t select * from w on conflict (j) do nothing", []Statement{
			DML{Writes: []RelationName{name("u"), name("t")}, Conflicts: []Conflict{{Table: name("u"), Target: "(k)"}, {Table: name("t"), Target: "(j)"}}}}},
		{"do E'begin insert into t values (1) on conflict (k) do nothing; end'", []Statement{
			DML{Writes: []RelationName{name("t")}, Conflicts: []Conflict{{Table: name("t"), Target: "(k)"}}}}},
		{"do $$ begin execute format(E'insert into t values (1) on conflict (k) do nothing'); end $$", []Statement{
			DML{Writes: []RelationName{name("t")}, Conflicts: []Conflict{{Table: name("t"), Target: "(k)"}}}}},
		{"do $$ begin execute format('insert into %I values (1) on conflict (%I) do nothing', 't', 'k'); end $$", []Statement{
			DML{Writes: []RelationName{{Placeholder: "%I"}}, Conflicts: []Conflict{{Table: RelationName{Placeholder: "%I"}, Target: "(" + templatePlaceholder("%I") + ")"}}}}},
		{"create function f() returns trigger language plpgsql as $f$ begin insert into t values (new.k) on conflict (k) do nothing; return new; end $f$", []Statement{
			CreateFunction{Name: name("f"), Language: "plpgsql", Body: " begin insert into t values (new.k) on conflict (k) do nothing; return new; end ", trigger: true},
			DML{Writes: []RelationName{name("t")}, Conflicts: []Conflict{{Table: name("t"), Target: "(k)"}}}}},
	} {
		t.Run(row.sql, func(t *testing.T) {
			requireStatements(t, row.sql, readsAsLibpgQueryDoes(t, row.sql), row.want)
		})
	}
}

// ReadInPart says the reader read a statement only in part where a token of it stands in no part
// of its form, and "" where it consumed the form whole, a column's definition and its default
// among them: a parenthesised default before an inline key keeps the key, and a default's every
// call is among DefaultCalls.
func TestReadInPartReadsEachFormWholeOrSaysWhy(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		sql     string
		partial bool
		check   func(Statement) bool
	}{
		{sql: "alter table t add column x integer default (nullif(1, 1)) unique", check: func(st Statement) bool { return st.(AddColumn).Column.Unique }},
		{sql: "alter table t add column x integer default (0) primary key", check: func(st Statement) bool { return st.(AddColumn).Column.PrimaryKey }},
		{sql: "alter table t add column y boolean default 0.5 is not distinct from random()", check: func(st Statement) bool {
			return slices.Equal(st.(AddColumn).Column.DefaultCalls, []RelationName{{Name: "random"}})
		}},
		{sql: "alter table t add column z int default 1 + storage()", check: func(st Statement) bool {
			return slices.Equal(st.(AddColumn).Column.DefaultCalls, []RelationName{{Name: "storage"}})
		}},
		{sql: "alter table t add column v text default varchar(5) 'x' collate \"C\" not null", check: func(st Statement) bool {
			return len(st.(AddColumn).Column.DefaultCalls) == 0
		}},
		{sql: "alter table t add column c int constraint k references u (id) on delete set null (c) deferrable initially deferred check (c > 0) no inherit"},
		{sql: "alter table t alter column c type text collate \"C\" using c::text"},
		{sql: "alter table t attach partition p default"},
		{sql: "alter table t attach partition p for values from (minvalue) to (10)"},
		{sql: "alter table t add foreign key (a) references u (b) on delete cascade not valid"},
		{sql: "alter table t alter column c set default 1 + 2"},
		{sql: "create index concurrently if not exists x on only t using btree (c) include (d) nulls not distinct with (fillfactor = 90) tablespace pg_default where c > 0"},
		{sql: "create table c partition of p for values from (1) to (2) partition by list (x)"},
		{sql: "alter table t add column c int default 1 frobnicate", partial: true},
		{sql: "alter table t add column c int generated always as identity frobnicate", partial: true},
		{sql: "alter table t alter column c type int frobnicate", partial: true},
		{sql: "alter table t attach partition p for values in (1) frobnicate", partial: true},
		{sql: "alter table t add check (c > 0) frobnicate", partial: true},
		{sql: "alter table t validate constraint k frobnicate", partial: true},
		{sql: "alter table t drop column c frobnicate", partial: true},
		{sql: "create index concurrently x on t (c) frobnicate", partial: true},
		{sql: "create table t2 as execute p", partial: true},
	} {
		t.Run(row.sql, func(t *testing.T) {
			statements, err := ReadStatements(row.sql)
			if err != nil || len(statements) != 1 {
				t.Fatalf("ReadStatements(%q) = %#v, %v; want one statement", row.sql, statements, err)
			}
			st := statements[0]
			if why := ReadInPart(st); (why != "") != row.partial {
				t.Fatalf("ReadInPart(%#v) = %q; want it read in part: %v", st, why, row.partial)
			}
			if row.check != nil && !row.check(st) {
				t.Fatalf("%q reads as %#v", row.sql, st)
			}
		})
	}
}

// Each form the guard admits on a table above the bound, in generated variants, reads as
// libpg_query's tree reads it, its key flags, its volatile calls and its writes and reads included,
// and none of them, all of which PostgreSQL reads, is read only in part.
func TestReadStatementsReadsEachAdmittedVariantAsLibpgQueryDoes(t *testing.T) {
	t.Parallel()
	types := []string{"int", "bigint", "text", "varchar(20)", "character varying(20)", "timestamp with time zone",
		"numeric(10, 2)", "uuid", "jsonb", "text[]", "pg_catalog.text", "double precision", "boolean"}
	defaults := []string{"0", "'x'", "(nullif(1, 1))", "(0)", "now()", "gen_random_uuid()", "0.5 is not distinct from random()",
		"1 + storage()", "-1", "'x'::text", "array[]::text[]", "current_timestamp", "coalesce(random(), 0)",
		"(cast(null as integer))", "extract(epoch from now())", "nextval('s'::regclass)", "interval '1 day'",
		"case when random() > 0.5 then 1 else 0 end", "'{}'::jsonb || jsonb_build_object('a', 1)", "1 is distinct from 2",
		"varchar(5) 'x'", "localtimestamp(3)", "(now() at time zone 'utc')", "pg_catalog.now()", "x.y", "(select max(c) from u)"}
	constraints := []string{"", "not null", "null", "unique", "primary key", "check (c > 0)", "references u (id)",
		"references u on delete cascade on update set null", `collate "C"`, "constraint k unique", "generated always as identity",
		"generated by default as identity (start with 1)", "generated always as (a + 1) stored", "unique nulls not distinct",
		"unique deferrable initially deferred", "unique with (fillfactor = 90)", "primary key using index tablespace pg_default",
		"constraint k check (c <> 0) not null"}
	var variants []string
	for d, def := range defaults {
		for c, constraint := range constraints {
			typ := types[(d+c)%len(types)]
			variants = append(variants,
				fmt.Sprintf("alter table t add column c %s default %s %s", typ, def, constraint),
				fmt.Sprintf("alter table t add column if not exists c %s %s default %s", typ, constraint, def))
		}
	}
	for _, typ := range types {
		for _, tail := range []string{"", ` collate "C"`, " using c::text", ` collate "C" using (c)`} {
			variants = append(variants, "alter table t alter column c type "+typ+tail, "alter table t alter c set data type "+typ+tail)
		}
	}
	for _, bound := range []string{"for values in (1, 2)", "for values from (minvalue) to (10)", "for values with (modulus 2, remainder 0)", "default"} {
		variants = append(variants, "alter table p attach partition c "+bound, "create table c partition of p "+bound)
	}
	variants = append(variants,
		"alter table t drop column c", "alter table t drop column if exists c cascade",
		"alter table t alter column c set default now()", "alter table t alter column c drop default",
		"alter table t alter column c set not null", "alter table t alter column c drop not null",
		"alter table t add constraint k check (c > 0) not valid", "alter table t add check (c > 0) no inherit",
		"alter table t add constraint k foreign key (a) references u (b) match full on delete set null not valid",
		"alter table t validate constraint k", "alter table t alter column c set statistics 100",
		"alter table t alter column c set storage external", "alter table t alter column c set compression lz4",
		"alter table t set (fillfactor = 90)", "alter table t reset (fillfactor)",
		"alter table t enable trigger g", "alter table t enable always trigger g", "alter table t disable trigger all",
		"alter table t enable row level security", "alter table t force row level security",
		"alter table t owner to current_user", "alter table t replica identity full",
		"alter table t replica identity using index k", "alter table p detach partition c concurrently",
		"alter table t alter column c add generated always as identity (start with 10)",
		"alter table t alter column c set generated by default", "alter table t alter column c restart with 5",
		"alter table t alter column c drop identity if exists", "alter table t alter column c drop expression",
		"alter table t add constraint k unique using index x", "alter table t add primary key using index x deferrable",
		"create index concurrently if not exists x on t (c)", "create unique index concurrently if not exists x on t using gin (c jsonb_path_ops)",
		"create index x on only p (c)", "create index concurrently if not exists x on t (lower(c)) include (d) where c is not null",
		"create table t (c int primary key, d text unique)", "create table if not exists t (like u including all)",
		"create unlogged table t (c int) with (fillfactor = 70)", "create table t (c int) partition by range (c)",
		"create table t2 as select a, b from big where c > 0", "create table t2 as table big", "create table t2 as values (1)",
		"select a into t2 from big", "select a into temporary table t2 from big",
		"insert into t select * from big on conflict (k) do update set c = excluded.c returning *",
		"insert into t (a, b) select x.a, y.b from x join y on x.id = y.id, lateral jsonb_each(y.j) e",
		"with c as (select * from big), d as (select * from c) insert into t select * from d",
		"with recursive r as (select 1 as n union all select n + 1 from r where n < 3) insert into t select n from r",
		"update t set c = (select max(c) from u) where id in (select id from v)",
		"update only t as x set c = 1 from u, w where u.id = x.id", "update t * set c = 1",
		"delete from only t using u where u.id = t.id returning t.id",
		"merge into t using u on t.id = u.id when matched then update set c = u.c when not matched then insert (id) values (u.id)",
		"merge into t using (select * from u) s on t.id = s.id when matched then delete",
		"insert into t select * from big tablesample bernoulli (10) repeatable (1)",
		"insert into t select * from rows from (generate_series(1, 2), unnest(array[1])) with ordinality as g(a, b, n)",
		"insert into t select * from (a natural full outer join b) cross join c",
	)
	partial := 0
	for _, sql := range variants {
		got := readsAsLibpgQueryDoes(t, sql)
		for _, st := range got {
			if why := ReadInPart(st); why != "" {
				partial++
				t.Errorf("%q: read only in part: %s", sql, why)
			}
		}
	}
	t.Logf("read %d variants, %d of them in part", len(variants), partial)
}

func TestFollowRetainedCallsKeepsFutureEffectsDistinct(t *testing.T) {
	t.Parallel()
	trigger := CreateFunction{Name: RelationName{Name: "ib_trigger"}, Language: "plpgsql", Body: "begin truncate ib_future; return new; end"}
	define := func(call RelationName) []CreateFunction {
		if call.Name == trigger.Name.Name {
			return []CreateFunction{trigger}
		}
		return nil
	}
	var bodies FunctionBodies
	future, err := bodies.FollowRetainedCalls([]RelationName{trigger.Name}, define)
	if err != nil || len(future) == 0 {
		t.Fatalf("follow retained call: %v, %v", future, err)
	}
	for _, statement := range future {
		if !statement.Retained {
			t.Errorf("retained call reported immediate execution: %+v", statement)
		}
	}
	outer := CreateFunction{Name: RelationName{Name: "ib_outer"}, Language: "plpgsql",
		Body: "begin create trigger ib_hook before insert on ib_driver for each row execute function ib_trigger(); end"}
	followed, err := bodies.FollowExecutedCalls([]RelationName{outer.Name}, func(call RelationName) []CreateFunction {
		if call == outer.Name {
			return []CreateFunction{outer}
		}
		return define(call)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(followed, func(f FollowedStatement) bool {
		truncate, ok := f.Statement.(Truncate)
		return ok && truncate.Table.Name == "ib_future" && f.Retained
	}) {
		t.Errorf("nested trigger registration lost its future effect: %+v", followed)
	}
}

func TestFollowExecutedCallsUnionsEntryAndEveryExecutableCandidate(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"executed", "retained"} {
		t.Run(mode, func(t *testing.T) {
			outer := CreateFunction{Name: RelationName{Name: "ib_outer"}, Language: "plpgsql", Body: `begin
				perform ib_target();
				if false then
					create or replace function ib_target() returns void language sql as $a$ truncate ib_branch_a $a$;
				else
					create or replace function ib_target() returns void language sql as $b$ truncate ib_branch_b $b$;
				end if;
				create function ib_dormant() returns void language plpgsql as $d$
					begin create or replace function ib_target() returns void language sql as $hidden$ truncate ib_hidden $hidden$; end
				$d$;
			end`}
			entry := CreateFunction{Name: RelationName{Name: "ib_target"}, Language: "sql", Body: "truncate ib_entry"}
			define := func(call RelationName) []CreateFunction {
				switch call.Name {
				case "ib_outer":
					return []CreateFunction{outer}
				case "ib_target":
					return []CreateFunction{entry}
				}
				return nil
			}
			var bodies FunctionBodies
			follow := bodies.FollowExecutedCalls
			if mode == "retained" {
				follow = bodies.FollowRetainedCalls
			}
			followed, err := follow([]RelationName{outer.Name}, define)
			if err != nil {
				t.Fatal(err)
			}
			var tables []string
			for _, next := range followed {
				if truncated, ok := next.Statement.(Truncate); ok {
					tables = append(tables, truncated.Table.Name)
					if next.Retained != (mode == "retained") {
						t.Errorf("wrong execution status: %+v", next)
					}
				}
			}
			slices.Sort(tables)
			if !slices.Equal(tables, []string{"ib_branch_a", "ib_branch_b", "ib_entry"}) {
				t.Fatalf("possible truncations = %v, want entry and both executable branches, not the dormant declaration", tables)
			}
		})
	}
}

func TestFollowExecutedCallsRevisitsCallsAfterDiscoveringDefinitions(t *testing.T) {
	t.Parallel()
	target := CreateFunction{Name: RelationName{Name: "ib_target"}, Language: "sql", Body: "truncate ib_entry"}
	maker := CreateFunction{Name: RelationName{Name: "ib_maker"}, Language: "plpgsql",
		Body: "begin create or replace function ib_target() returns void language sql as $f$ truncate ib_later $f$; end"}
	var bodies FunctionBodies
	followed, err := bodies.FollowExecutedCalls([]RelationName{target.Name, maker.Name}, func(call RelationName) []CreateFunction {
		switch call.Name {
		case "ib_target":
			return []CreateFunction{target}
		case "ib_maker":
			return []CreateFunction{maker}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for _, next := range followed {
		if truncated, ok := next.Statement.(Truncate); ok {
			tables = append(tables, truncated.Table.Name)
		}
	}
	slices.Sort(tables)
	if !slices.Equal(tables, []string{"ib_entry", "ib_later"}) {
		t.Fatalf("possible truncations = %v, want both definitions", tables)
	}
}

func TestFollowedRetainedCallsKeepsExecutableTriggerRoots(t *testing.T) {
	t.Parallel()
	outer := CreateFunction{Name: RelationName{Name: "ib_outer"}, Language: "plpgsql", Body: `begin
		create trigger ib_hook before insert on ib_driver for each row execute function ib_future();
		create function ib_dormant() returns void language plpgsql as $d$
			begin create trigger ib_hidden_hook before insert on ib_driver for each row execute function ib_hidden(); end
		$d$;
	end`}
	future := CreateFunction{Name: RelationName{Name: "ib_future"}, Language: "plpgsql",
		Body: "begin create trigger ib_nested_hook before insert on ib_driver for each row execute function ib_nested(); return new; end"}
	define := func(call RelationName) []CreateFunction {
		switch call.Name {
		case "ib_outer":
			return []CreateFunction{outer}
		case "ib_future":
			return []CreateFunction{future}
		}
		return nil
	}
	var bodies FunctionBodies
	roots, err := bodies.FollowedRetainedCalls([]RelationName{outer.Name}, define)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(roots, []RelationName{{Name: "ib_future"}, {Name: "ib_nested"}}) {
		t.Fatalf("trigger roots = %v, want executable and transitively retained roots only", roots)
	}
}

func TestReadPiecesRetainsTriggerCallsWithinEachTokenScope(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{
		"do $$ begin create trigger ib_hook before insert on ib_driver for each row execute function ib_future(); perform ib_live(); end $$",
		"do $$ begin do $d$ begin create trigger ib_hook before insert on ib_driver for each row execute function ib_future(); end $d$; perform ib_live(); end $$",
		"do $$ begin create trigger ib_hook before insert on ib_driver for each row execute function ib_future(); execute format('select ib_live()'); end $$",
	} {
		t.Run(sql, func(t *testing.T) {
			reading, err := ReadPieces(sql)
			if err != nil || len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil {
				t.Fatalf("ReadPieces = %+v, %v", reading, err)
			}
			piece := reading.Pieces[0]
			if !slices.Equal(piece.RetainedCalls, []RelationName{{Name: "ib_future"}}) {
				t.Errorf("retained calls = %v, want only ib_future", piece.RetainedCalls)
			}
			if !slices.Contains(piece.ExecutedCalls, RelationName{Name: "ib_live"}) || slices.Contains(piece.ExecutedCalls, RelationName{Name: "ib_future"}) {
				t.Errorf("executed calls = %v, want ib_live but not ib_future", piece.ExecutedCalls)
			}
		})
	}
}
