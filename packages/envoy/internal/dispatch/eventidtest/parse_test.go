package eventidtest

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func requireWalk(t *testing.T, sql, called, unresolved string) {
	t.Helper()
	var calls, reasons []string
	if err := Walk(sql, Visitor{
		SQLNode: func(kind string, body json.RawMessage, _ string, _ int) error {
			if kind == "FuncCall" {
				fields, _ := objectFields(body)
				name := functionName(fields["funcname"])
				calls = append(calls, name)
			}
			return nil
		},
		DynamicSQL: func(event DynamicEvent) error {
			reasons = append(reasons, event.Reason)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	if called != "" && !slices.Contains(calls, called) {
		t.Errorf("visited the calls %q, want %s among them", calls, called)
	}
	if got := strings.Join(reasons, "; "); got != unresolved {
		t.Errorf("reported as unresolved %q, want %q", got, unresolved)
	}
}

func TestWalkReadsNestedDynamicSQL(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sql, called, unresolved string
	}{
		{"constant execute is read", `do $$ begin execute 'select nextval(''events_id_seq'')'; end $$`, "nextval", ""},
		{"constant execute without a draw is allowed", `do $$ begin execute 'select 1'; end $$`, "", ""},
		{"for execute is dynamic", `do $$ declare query text := 'select 1'; record record; begin for record in execute query loop end loop; end $$`, "", "a PL/pgSQL record variable's default; execute"},
		{"open execute is dynamic", `do $$ declare query text := 'select 1'; cursor refcursor; begin open cursor for execute query; end $$`, "", "execute"},
		{"return query execute is dynamic", `create function f() returns setof integer language plpgsql as $$ declare query text := 'select 1'; begin return query execute query; end $$`, "", "execute"},
		{"a static return query is no dynamic SQL", `create function f() returns setof integer language plpgsql as $$ begin return query select 1; end $$`, "", ""},
		{"a static open is no dynamic SQL", `do $$ declare cursor refcursor; begin open cursor for select 1; end $$`, "", ""},
		{"a static return query is still read", `create function f() returns setof bigint language plpgsql as $$ begin return query select nextval('events_id_seq'); end $$`, "nextval", ""},
		{"a format of integer bounds is read", `do $$
declare h integer;
begin
  select (regexp_match(pg_get_constraintdef(c.oid), 'version < (\d+)'))[1]::integer into h
    from pg_constraint c
   where c.conrelid = 'public.text_trees_legacy'::regclass and c.conname = 'text_trees_legacy_versions' and c.convalidated;
  if h is null then raise exception 'text_trees_legacy_versions is missing or not validated'; end if;
  execute format('alter table public.text_trees attach partition public.text_trees_legacy for values from (minvalue) to (%s)', h);
end $$`, "", ""},
		{"a format of a text bound is dynamic", `do $$ declare h text := '1'; begin execute format('alter table public.text_trees attach partition public.text_trees_legacy for values from (minvalue) to (%s)', h); end $$`, "", "execute"},
		{"a format of integer bounds is still read for a draw", `do $$ declare n bigint := 1; begin execute format('select nextval(''events_id_seq'') + %s', n); end $$`, "nextval", ""},
		{"a format of a cast template is dynamic", `do $$ declare n integer := 1; begin execute format('select %s'::text, n); end $$`, "", "execute"},
		{"a format with an identifier specifier is dynamic", `do $$ declare n integer := 1; begin execute format('select %s from %I', n, n); end $$`, "", "execute"},
		{"a format of the session's role and database names is read", `do $$
begin
	execute format('alter role %I in database %I set statement_timeout = %L', current_user, current_database(), '30s');
end
$$`, "", ""},
		{"a format of the session's other names is read", `do $$ begin execute format('alter role %I in database %I set statement_timeout = %L', current_role, pg_catalog.current_database(), '30s'); end $$`, "", ""},
		{"a format of the session's database for its own default is read", `do $$ begin execute format('alter database %I set statement_timeout = %L', current_catalog, '30s'); end $$`, "", ""},
		{"a format of the session's names is still read for a draw", `do $$ begin execute format('alter role %I set statement_timeout = %L ; select nextval(''events_id_seq'')', session_user, '30s'); end $$`, "nextval", ""},
		{"a format of a literal is still read for a draw", `do $$ begin execute format('select nextval(%L)', 'events_id_seq'); end $$`, "nextval", ""},
		{"a format of a literal is read as format writes it", `do $$ begin execute format('select %L', 'it''s'); end $$`, "", ""},
		{"a format of a literal as a name is dynamic", `do $$ begin execute format('alter sequence %I restart with 1', 'events_id_seq'); end $$`, "", "execute"},
		{"a format of a literal spliced in is dynamic", `do $$ begin execute format('select %s', 'nextval(1)'); end $$`, "", "execute"},
		{"a format of a text variable as a name is dynamic", `do $$ declare n text := 'x'; begin execute format('alter role %I set statement_timeout = ''30s''', n); end $$`, "", "execute"},
		{"a format of a column as a name is dynamic", `do $$ declare r record; begin for r in select rolname from pg_roles loop execute format('alter role %I set statement_timeout = ''30s''', r.rolname); end loop; end $$`, "", "execute"},
		{"a format of a session name as a literal is dynamic", `do $$ begin execute format('select nextval(%L)', current_user); end $$`, "", "execute"},
		{"a format of a session name spliced in is dynamic", `do $$ begin execute format('alter role %s set statement_timeout = %L', current_user, '30s'); end $$`, "", "execute"},
		{"a format of a session name as a function is dynamic", `do $$ begin execute format('select %I (1)', current_user); end $$`, "", "execute"},
		{"a format of a session name as a schema is dynamic", `do $$ begin execute format('select %I .now()', current_user); end $$`, "", "execute"},
		{"a format of a session name as a sequence is dynamic", `do $$ begin execute format('alter sequence %I restart with 1', current_database()); end $$`, "", "execute"},
		{"a format of a session name as a table is dynamic", `do $$ begin execute format('insert into %I (id) values (1)', current_user); end $$`, "", "execute"},
		{"a format of a session name as a table to copy is dynamic", `do $$ begin execute format('create table side (like %I including defaults)', current_user); end $$`, "", "execute"},
		{"a format of a session name as a setting is dynamic", `do $$ begin execute format('set %I = %L', current_user, 'off'); end $$`, "", "execute"},
		{"a format of a session name as an operator's function is dynamic", `do $$ begin execute format('create operator public.@@@ (rightarg = regclass, function = %I)', current_user); end $$`, "", "execute"},
		{"a format of a session name inside a literal is dynamic", `do $$ begin execute format('alter role %I set application_name = %L', current_user, 'eventidtest_session_name'); end $$`, "", "execute"},
		{"a format with fewer session arguments than specifiers is dynamic", `do $$ begin execute format('alter role %I set statement_timeout = %L', current_user); end $$`, "", "execute"},
		{"a format of a literal with a backslash is dynamic", `do $$ begin execute format('select %L', 'a\b'); end $$`, "", "execute"},
		{"a format specifier inside a quoted name is dynamic", `do $$ declare n integer := 1; begin execute format('select nextval(''events_id_seq%s'')', n); end $$`, "", "execute"},
		{"a format specifier joined to a name is dynamic", `do $$ declare n integer := 1; begin execute format('select nextval%s(''events_id_seq'')', n); end $$`, "", "execute"},
		{"a format of an int4 bound is dynamic", `do $$ declare h int4 := 1; begin execute format('select %s', h); end $$`, "", "execute"},
		{"a format of an upper-case INTEGER bound is read", `do $$ declare n INTEGER := 1; begin execute format('select nextval(''events_id_seq'') + %s', n); end $$`, "nextval", ""},
		{"a format of a bound typed with a dotted capital I is dynamic", "do $$ declare h \u0130nt := '1'; begin execute format('select %s', h); end $$", "", "execute"},
		{"a format of a bound typed with a no-break space is dynamic", "do $$ declare h int\u00a0 := '1'; begin execute format('select %s', h); end $$", "", "execute"},
		{"a format of a bound typed as a quoted integer is dynamic", `do $$ declare h "integer" := '1'; begin execute format('select %s', h); end $$`, "", "execute"},
		{"a format of a bound declared as an integer's %TYPE is dynamic", `do $$ declare base integer := 1; n base%TYPE := base; begin execute format('select nextval(''events_id_seq'') + %s', n); end $$`, "", "execute"},
		{"a format of a bound declared as a text domain's %TYPE is dynamic", `create domain public."Int" as text; do $$ declare base public."Int" := '1'; n base%TYPE := base; begin execute format('select nextval(''events_id_seq'') + %s', n); end $$`, "", "execute"},
		{"a format of a bound declared as an integer parameter's %TYPE is dynamic", `create function f(p integer) returns void language plpgsql as $$ declare n p%TYPE := p; begin execute format('select nextval(''events_id_seq'') + %s', n); end $$`, "", "execute"},
		{"a format of a bound declared as a text column's %TYPE is dynamic", `create table t (c text); do $$ declare n t.c%TYPE := '1'; begin execute format('select nextval(''events_id_seq'') + %s', n); end $$`, "", "execute"},
		{"a format of a bound declared as the %TYPE of an integer's %TYPE is dynamic", `do $$ declare base integer := 1; m base%TYPE := base; n m%TYPE := m; begin execute format('select nextval(''events_id_seq'') + %s', n); end $$`, "", "execute"},
		{"a format specifier after a vertical tab is read", "do $$ declare n integer := 1; begin execute format('select nextval(''events_id_seq'') +\v%s', n); end $$", "nextval", ""},
		{"a format of an int bound is read", `do $$ declare n int := 1; begin execute format('select nextval(''events_id_seq'') + %s', n); end $$`, "nextval", ""},
		{"a format of an integer literal is read", `do $$ begin execute format('select nextval(''events_id_seq'') + %s', 1); end $$`, "nextval", ""},
		{"a format of an integer bound as a literal is read", `do $$ declare n integer := 1; begin execute format('select nextval(''events_id_seq'') + %L', n); end $$`, "nextval", ""},
		{"a format of another schema is dynamic", `do $$ declare n integer := 1; begin execute util.format('select %s', n); end $$`, "", "execute"},
		{"a format of a quoted upper-case PG_CATALOG is dynamic", `do $$ declare n integer := 1; begin execute "PG_CATALOG".format('select %s', n); end $$`, "", "execute"},
		{"a pg_catalog format of integer bounds is read", `do $$ declare n integer := 1; begin execute pg_catalog.format('select nextval(''events_id_seq'') + %s', n); end $$`, "nextval", ""},
		{"a format with a variadic argument is dynamic", `do $$ declare n integer := 1; begin execute format('select %s', variadic n); end $$`, "", "execute"},
		{"a format with fewer arguments than specifiers is dynamic", `do $$ declare n integer := 1; begin execute format('select %s, %s', n); end $$`, "", "execute"},
		{"a format template with a dollar sign is dynamic", `do $$ declare n integer := 1; begin execute format('select $1 + %s', n); end $$`, "", "execute"},
		{"a format template with a backslash is dynamic", `do $$ declare n integer := 1; begin execute format('select %s, ''a\b''', n); end $$`, "", "execute"},
		{"a format template with a line comment is dynamic", `do $$ declare n integer := 1; begin execute format('select %s -- x', n); end $$`, "", "execute"},
		{"a format template with a block comment is dynamic", `do $$ declare n integer := 1; begin execute format('select %s /* x */', n); end $$`, "", "execute"},
		{"a format template with an unclosed quote is dynamic", `do $$ declare n integer := 1; begin execute format('select %s ''', n); end $$`, "", "execute"},
		{"a format of a name one block declares as text is dynamic", `do $$ declare n integer := 1; begin declare n text := 'x'; begin execute format('select %s', n); end; end $$`, "", "execute"},
		{"a format in a routine that declares an alias is dynamic", `do $$ declare h integer := 1; x text := 'x'; begin declare h alias for x; begin execute format('select %s', h); end; end $$`, "", "execute"},
		{"a format a for loop executes is dynamic", `do $$ declare n integer := 1; r record; begin for r in execute format('select %s', n) loop end loop; end $$`, "", "a PL/pgSQL record variable's default; execute"},
		{"a format of integer bounds with a where clause is dynamic", `do $$ declare h integer := 1; begin execute format('select %s', h) where nextval('public.planted_seq') is not null; end $$`, "", "execute"},
		{"a constant execute with a where clause is dynamic", `do $$ begin execute 'select 1' where nextval('public.planted_seq') is not null; end $$`, "", "execute"},
		{"a PL/pgSQL return is read for a draw", `create function f() returns bigint language plpgsql as $$ begin return nextval('events_id_seq'); end $$`, "nextval", ""},
		{"a field of a row argument is read for a draw", `create function f(new events, old events, tg_op text) returns events language plpgsql as $$ begin new.seq := nextval('events_id_seq'); return new; end $$`, "nextval", ""},
		{"a field of a row argument is no dynamic SQL", `create function f(new events, old events, tg_op text) returns events language plpgsql as $$ begin new.seq := old.seq; return new; end $$`, "", ""},
		{"an execute beside a field of a row argument is dynamic", `create function f(new events, old events, tg_op text) returns events language plpgsql as $$ begin new.seq := 1; execute tg_op; return new; end $$`, "", "execute"},
		{"a format of a text argument beside a field of a row argument is dynamic", `create function f(new events, n text) returns events language plpgsql as $$ begin new.seq := 1; declare n integer := 1; begin perform n; end; execute format('select %s', n); return new; end $$`, "", "execute"},
		{"a field of a row argument with another name is still refused", `create function f(held events) returns events language plpgsql as $$ begin held.seq := 1; return held; end $$`, "", "unreadable PL/pgSQL routine"},
		{"ts_stat runs its constant query", `select ts_stat('select nextval(''events_id_seq'')::text::tsvector')`, "nextval", ""},
		{"ts_stat of a built query is dynamic", `select * from ts_stat(format($2::text, $1::text))`, "", "ts_stat"},
		{"a dblink call with a schema is dynamic", `select public.dblink_exec('a', 'b')`, "", "dblink_exec"},
		{"ts_stat of a harmless constant", `select * from ts_stat('select to_tsvector(''a'')')`, "", ""},
		{"ts_rewrite runs its select", `select ts_rewrite('a'::tsquery, 'select nextval(''events_id_seq'')::text::tsquery, ''b''::tsquery')`, "nextval", ""},
		{"ts_rewrite of three tsqueries runs nothing", `select ts_rewrite('a'::tsquery, 'a'::tsquery, 'b'::tsquery)`, "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			requireWalk(t, row.sql, row.called, row.unresolved)
		})
	}
}

// SQL-standard bodies have a parsed sql_body tree and no AS string. The routine wrapper must
// not report a readable tree, and every nested call remains part of the ordinary SQL walk.
func TestWalkReadsSQLStandardRoutineBodies(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sql, called, unresolved string
	}{
		{"harmless begin atomic", `create function f() returns integer language sql begin atomic select 1; end`, "", ""},
		{"drawing begin atomic", `create function f() returns bigint language sql begin atomic select 1; select nextval('events_id_seq'); end`, "nextval", ""},
		{"harmless return", `create function f() returns integer language sql return 1`, "", ""},
		{"drawing return", `create function f() returns bigint language sql return nextval('events_id_seq')`, "nextval", ""},
		{"implicit SQL begin atomic", `create function f() returns integer begin atomic select 1; end`, "", ""},
		{"implicit SQL begin atomic draws", `create function f() returns bigint begin atomic select setval('events_id_seq', 1); end`, "setval", ""},
		{"implicit SQL harmless return", `create function f() returns integer return 1`, "", ""},
		{"implicit SQL return draws", `create function f() returns bigint return nextval('events_id_seq')`, "nextval", ""},
		{"a body-less SQL routine is still refused", `create function f() returns integer language sql`, "", "unreadable routine"},
		{"a non-SQL language is still refused", `create function f() returns integer language plpgsql return 1`, "", "unreadable plpgsql routine"},
		{"a nested dynamic statement is still refused", `create function f() returns void language sql begin atomic do $$ declare q text := 'select 1'; begin execute q; end $$; end`, "", "execute"},
		{"a return that runs SQL text is still refused", `create function f(q text) returns xml return query_to_xml(q, false, false, '')`, "", "query_to_xml"},
	} {
		t.Run(row.name, func(t *testing.T) {
			requireWalk(t, row.sql, row.called, row.unresolved)
		})
	}
}
