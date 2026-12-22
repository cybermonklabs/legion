package eventidtest

import (
	"strings"
	"testing"
)

func TestAnalyzeReadsNestedDynamicSQL(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sql string
		want      Finding
	}{
		{"constant execute is read", `do $$ begin execute 'select nextval(''events_id_seq'')'; end $$`, Finding{Kind: SequenceCall, Name: "nextval"}},
		{"constant execute without a draw is allowed", `do $$ begin execute 'select 1'; end $$`, Finding{}},
		{"for execute is dynamic", `do $$ declare query text := 'select 1'; record record; begin for record in execute query loop end loop; end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"open execute is dynamic", `do $$ declare query text := 'select 1'; cursor refcursor; begin open cursor for execute query; end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"return query execute is dynamic", `create function f() returns setof integer language plpgsql as $$ declare query text := 'select 1'; begin return query execute query; end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a static return query is no dynamic SQL", `create function f() returns setof integer language plpgsql as $$ begin return query select 1; end $$`, Finding{}},
		{"a static open is no dynamic SQL", `do $$ declare cursor refcursor; begin open cursor for select 1; end $$`, Finding{}},
		{"a static return query is still read", `create function f() returns setof bigint language plpgsql as $$ begin return query select nextval('events_id_seq'); end $$`, Finding{Kind: SequenceCall, Name: "nextval"}},
		{"a format of integer bounds is read", `do $$
declare h integer;
begin
  select (regexp_match(pg_get_constraintdef(c.oid), 'version < (\d+)'))[1]::integer into h
    from pg_constraint c
   where c.conrelid = 'public.text_trees_legacy'::regclass and c.conname = 'text_trees_legacy_versions' and c.convalidated;
  if h is null then raise exception 'text_trees_legacy_versions is missing or not validated'; end if;
  execute format('alter table public.text_trees attach partition public.text_trees_legacy for values from (minvalue) to (%s)', h);
end $$`, Finding{}},
		{"a format of a text bound is dynamic", `do $$ declare h text := '1'; begin execute format('alter table public.text_trees attach partition public.text_trees_legacy for values from (minvalue) to (%s)', h); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format of integer bounds is still read for a draw", `do $$ declare n bigint := 1; begin execute format('select nextval(''events_id_seq'') + %s', n); end $$`, Finding{Kind: SequenceCall, Name: "nextval"}},
		{"a format with an identifier specifier is dynamic", `do $$ declare n integer := 1; begin execute format('select %s from %I', n, n); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format of the session's role and database names is read", `do $$
begin
	execute format('alter role %I in database %I set statement_timeout = %L', current_user, current_database(), '30s');
end
$$`, Finding{}},
		{"a format of the session's other names is read", `do $$ begin execute format('alter role %I in database %I set statement_timeout = %L', current_role, pg_catalog.current_database(), '30s'); end $$`, Finding{}},
		{"a format of the session's database for its own default is read", `do $$ begin execute format('alter database %I set statement_timeout = %L', current_catalog, '30s'); end $$`, Finding{}},
		{"a format of the session's names is still read for a draw", `do $$ begin execute format('alter role %I set statement_timeout = %L ; select nextval(''events_id_seq'')', session_user, '30s'); end $$`, Finding{Kind: SequenceCall, Name: "nextval"}},
		{"a format of a literal is still read for a draw", `do $$ begin execute format('select nextval(%L)', 'events_id_seq'); end $$`, Finding{Kind: SequenceCall, Name: "nextval"}},
		{"a format of a literal is read as format writes it", `do $$ begin execute format('select %L', 'it''s'); end $$`, Finding{}},
		{"a format of a literal as a name is dynamic", `do $$ begin execute format('alter sequence %I restart with 1', 'events_id_seq'); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format of a literal spliced in is dynamic", `do $$ begin execute format('select %s', 'nextval(1)'); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format of a text variable as a name is dynamic", `do $$ declare n text := 'x'; begin execute format('alter role %I set statement_timeout = ''30s''', n); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format of a column as a name is dynamic", `do $$ declare r record; begin for r in select rolname from pg_roles loop execute format('alter role %I set statement_timeout = ''30s''', r.rolname); end loop; end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format of a session name as a literal is dynamic", `do $$ begin execute format('select nextval(%L)', current_user); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format of a session name spliced in is dynamic", `do $$ begin execute format('alter role %s set statement_timeout = %L', current_user, '30s'); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format of the session's role still reads a text-reading setting", `do $$ begin execute format('alter role %I in database %I set standard_conforming_strings = %L', current_user, current_database(), 'off'); end $$`, Finding{Kind: TextReadingSetting, Name: "standard_conforming_strings in a AlterRoleSetStmt"}},
		{"a format of the session's database still reads a reset of every setting", `do $$ begin execute format('alter database %I reset all', current_database()); end $$`, Finding{Kind: TextReadingSetting, Name: "RESET ALL, which resets every setting, in a AlterDatabaseSetStmt"}},
		{"a format of a session name as a function is dynamic", `do $$ begin execute format('select %I (1)', current_user); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format of a session name as a schema is dynamic", `do $$ begin execute format('select %I .now()', current_user); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format of a session name as a sequence is dynamic", `do $$ begin execute format('alter sequence %I restart with 1', current_database()); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format of a session name as a table is dynamic", `do $$ begin execute format('insert into %I (id) values (1)', current_user); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format of a session name as a table to copy is dynamic", `do $$ begin execute format('create table side (like %I including defaults)', current_user); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format of a session name as a setting is dynamic", `do $$ begin execute format('set %I = %L', current_user, 'off'); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format of a session name as an operator's function is dynamic", `do $$ begin execute format('create operator public.@@@ (rightarg = regclass, function = %I)', current_user); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format of a session name inside a literal is dynamic", `do $$ begin execute format('alter role %I set application_name = %L', current_user, 'eventidtest_session_name'); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format with fewer session arguments than specifiers is dynamic", `do $$ begin execute format('alter role %I set statement_timeout = %L', current_user); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format of a literal with a backslash is dynamic", `do $$ begin execute format('select %L', 'a\b'); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format specifier inside a quoted name is dynamic", `do $$ declare n integer := 1; begin execute format('select nextval(''events_id_seq%s'')', n); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format specifier joined to a name is dynamic", `do $$ declare n integer := 1; begin execute format('select nextval%s(''events_id_seq'')', n); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format of an int4 bound is dynamic", `do $$ declare h int4 := 1; begin execute format('select %s', h); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format of an upper-case INTEGER bound is read", `do $$ declare n INTEGER := 1; begin execute format('select nextval(''events_id_seq'') + %s', n); end $$`, Finding{Kind: SequenceCall, Name: "nextval"}},
		{"a format of a bound typed with a dotted capital I is dynamic", "do $$ declare h \u0130nt := '1'; begin execute format('select %s', h); end $$", Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format of a bound typed with a no-break space is dynamic", "do $$ declare h int\u00a0 := '1'; begin execute format('select %s', h); end $$", Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format of a bound typed as a quoted integer is dynamic", `do $$ declare h "integer" := '1'; begin execute format('select %s', h); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format of a bound declared as an integer's %TYPE is dynamic", `do $$ declare base integer := 1; n base%TYPE := base; begin execute format('select nextval(''events_id_seq'') + %s', n); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format of a bound declared as a text domain's %TYPE is dynamic", `create domain public."Int" as text; do $$ declare base public."Int" := '1'; n base%TYPE := base; begin execute format('select nextval(''events_id_seq'') + %s', n); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format of a bound declared as an integer parameter's %TYPE is dynamic", `create function f(p integer) returns void language plpgsql as $$ declare n p%TYPE := p; begin execute format('select nextval(''events_id_seq'') + %s', n); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format of a bound declared as a text column's %TYPE is dynamic", `create table t (c text); do $$ declare n t.c%TYPE := '1'; begin execute format('select nextval(''events_id_seq'') + %s', n); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format of a bound declared as the %TYPE of an integer's %TYPE is dynamic", `do $$ declare base integer := 1; m base%TYPE := base; n m%TYPE := m; begin execute format('select nextval(''events_id_seq'') + %s', n); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format specifier after a vertical tab is read", "do $$ declare n integer := 1; begin execute format('select nextval(''events_id_seq'') +\v%s', n); end $$", Finding{Kind: SequenceCall, Name: "nextval"}},
		{"a format of an int bound is read", `do $$ declare n int := 1; begin execute format('select nextval(''events_id_seq'') + %s', n); end $$`, Finding{Kind: SequenceCall, Name: "nextval"}},
		{"a format of an integer literal is read", `do $$ begin execute format('select nextval(''events_id_seq'') + %s', 1); end $$`, Finding{Kind: SequenceCall, Name: "nextval"}},
		{"a format of an integer bound as a literal is read", `do $$ declare n integer := 1; begin execute format('select nextval(''events_id_seq'') + %L', n); end $$`, Finding{Kind: SequenceCall, Name: "nextval"}},
		{"a pg_catalog format of integer bounds is read", `do $$ declare n integer := 1; begin execute pg_catalog.format('select nextval(''events_id_seq'') + %s', n); end $$`, Finding{Kind: SequenceCall, Name: "nextval"}},
		{"a format with a variadic argument is dynamic", `do $$ declare n integer := 1; begin execute format('select %s', variadic n); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format with fewer arguments than specifiers is dynamic", `do $$ declare n integer := 1; begin execute format('select %s, %s', n); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format template with a dollar sign is dynamic", `do $$ declare n integer := 1; begin execute format('select $1 + %s', n); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format template with a backslash is dynamic", `do $$ declare n integer := 1; begin execute format('select %s, ''a\b''', n); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format template with a line comment is dynamic", `do $$ declare n integer := 1; begin execute format('select %s -- x', n); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format template with a block comment is dynamic", `do $$ declare n integer := 1; begin execute format('select %s /* x */', n); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format template with an unclosed quote is dynamic", `do $$ declare n integer := 1; begin execute format('select %s ''', n); end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format of a name one block declares as text is dynamic", `do $$ declare n integer := 1; begin declare n text := 'x'; begin execute format('select %s', n); end; end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format in a routine that declares an alias is dynamic", `do $$ declare h integer := 1; x text := 'x'; begin declare h alias for x; begin execute format('select %s', h); end; end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format a for loop executes is dynamic", `do $$ declare n integer := 1; r record; begin for r in execute format('select %s', n) loop end loop; end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a format of integer bounds with a where clause is dynamic", `do $$ declare h integer := 1; begin execute format('select %s', h) where nextval('public.planted_seq') is not null; end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a constant execute with a where clause is dynamic", `do $$ begin execute 'select 1' where nextval('public.planted_seq') is not null; end $$`, Finding{Kind: DynamicSQL, Name: "execute"}},
		{"a function created under the name format is refused", `create function public.format(text, integer) returns text language sql as $$ select 'select 1' $$`, Finding{Kind: DynamicSQL, Name: "format as the name of a routine, which a bare format() call can run, in a CreateFunctionStmt"}},
		{"a function renamed to format is refused", `alter function public.shape(text, integer) rename to format`, Finding{Kind: DynamicSQL, Name: "format as the name of a routine, which a bare format() call can run, in a RenameStmt"}},
		{"an aggregate created under the name format is refused", `create aggregate public.format(integer) (sfunc = int4pl, stype = integer)`, Finding{Kind: DynamicSQL, Name: "format as the name of a routine, which a bare format() call can run, in a DefineStmt"}},
		{"a restart of the sequence", `alter sequence events_id_seq restart with 1`, Finding{Kind: SequenceAlter, Name: "an ALTER, rename or move of events_id_seq"}},
		{"a negative increment of the qualified sequence", `alter sequence public.events_id_seq increment by -1`, Finding{Kind: SequenceAlter, Name: "an ALTER, rename or move of events_id_seq"}},
		{"a restart inside a do block", `do $$ begin alter sequence events_id_seq restart; end $$`, Finding{Kind: SequenceAlter, Name: "an ALTER, rename or move of events_id_seq"}},
		{"a rename of the sequence", `alter sequence events_id_seq rename to spare_seq`, Finding{Kind: SequenceAlter, Name: "an ALTER, rename or move of events_id_seq"}},
		{"a move of the sequence", `alter sequence events_id_seq set schema spare`, Finding{Kind: SequenceAlter, Name: "an ALTER, rename or move of events_id_seq"}},
		{"an owner change of the sequence", `alter sequence events_id_seq owner to someone`, Finding{Kind: SequenceAlter, Name: "an ALTER, rename or move of events_id_seq"}},
		{"a new default for events.id", `alter table events alter column id set default 0`, Finding{Kind: SequenceAlter, Name: "a new default or identity of events.id"}},
		{"another sequence's restart", `alter sequence issues_n_seq restart`, Finding{}},
		{"ts_stat runs its constant query", `select ts_stat('select nextval(''events_id_seq'')::text::tsvector')`, Finding{Kind: SequenceCall, Name: "nextval"}},
		{"ts_stat of a built query is dynamic", `select * from ts_stat(format($2::text, $1::text))`, Finding{Kind: DynamicSQL, Name: "ts_stat"}},
		{"ts_stat of a harmless constant", `select * from ts_stat('select to_tsvector(''a'')')`, Finding{}},
		{"ts_rewrite runs its select", `select ts_rewrite('a'::tsquery, 'select nextval(''events_id_seq'')::text::tsquery, ''b''::tsquery')`, Finding{Kind: SequenceCall, Name: "nextval"}},
		{"ts_rewrite of three tsqueries runs nothing", `select ts_rewrite('a'::tsquery, 'a'::tsquery, 'b'::tsquery)`, Finding{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			analysis, err := Analyze(row.sql)
			if err != nil {
				t.Fatal(err)
			}
			if row.want == (Finding{}) {
				if len(analysis.Findings) != 0 {
					t.Fatalf("findings = %#v, want none", analysis.Findings)
				}
				return
			}
			for _, found := range analysis.Findings {
				if found.Kind == row.want.Kind && found.Name == row.want.Name {
					return
				}
			}
			t.Fatalf("findings = %#v, want %#v", analysis.Findings, row.want)
		})
	}
}

func TestAnalyzeSeparatesTheSafeCurrvalCall(t *testing.T) {
	t.Parallel()
	analysis, err := Analyze(`select pg_catalog.currval(pg_catalog.pg_get_serial_sequence('events', 'id')); select currval('other_seq')`)
	if err != nil {
		t.Fatal(err)
	}
	var safe, unsafe bool
	for _, finding := range analysis.Findings {
		if finding.Kind == SequenceCall && finding.Name == "currval" {
			if finding.Safe {
				safe = true
			} else {
				unsafe = true
			}
		}
	}
	if !safe || !unsafe {
		t.Fatalf("currval findings = %#v, want one safe and one unsafe call", analysis.Findings)
	}
}

// TestAnalyzeReadsWhichSequenceACallDraws: a nextval or setval of one plain literal naming
// another sequence draws no event id, and every other spelling of the sequence is unsafe.
func TestAnalyzeReadsWhichSequenceACallDraws(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		sql  string
		safe bool
	}{
		{`select nextval('other_seq')`, true},
		{`select pg_catalog.nextval(' "public" . "other_seq" ')`, true},
		{`select setval('other_seq', 1, false)`, true},
		{`select nextval('Issues_N_Seq')`, true},
		{"select nextval('public\v.\vother_seq\v')", true},
		{"select nextval('\"other\vseq\"')", true},
		{`select nextval('events_id_seq')`, false},
		{`select nextval('EVENTS_ID_SEQ')`, false},
		{`select nextval('"events_id_seq"')`, false},
		{`select nextval('public.events_id_seq')`, false},
		{`select setval(' public . "events_id_seq" ', 1)`, false},
		{"select nextval('\vpublic\v.\vevents_id_seq\v')", false},
		{`select nextval('16402')`, false},
		{`select nextval(E'events\137id\137seq')`, false},
		{`select nextval('events\137id\137seq')`, false},
		{`select nextval('other_seq'::regclass)`, false},
		{`select nextval(16402)`, false},
		{`select nextval($1)`, false},
		{`select util.nextval('other_seq')`, false},
		{`select "PG_CATALOG".nextval('other_seq')`, false},
		{`select nextval('other' || '_seq')`, false},
		{`select nextval('a.b.other_seq')`, false},
	} {
		analysis, err := Analyze(row.sql)
		if err != nil {
			t.Errorf("%s: %v", row.sql, err)
			continue
		}
		var calls []Finding
		for _, finding := range analysis.Findings {
			if finding.Kind == SequenceCall {
				calls = append(calls, finding)
			}
		}
		if len(calls) != 1 || calls[0].Safe != row.safe {
			t.Errorf("%s: sequence calls %#v, want one with Safe %t", row.sql, calls, row.safe)
		}
	}
}

// TestAnalyzeNamesTheStatementThatHoldsANestedFinding: a finding in a routine body is named by the
// statement that defines the routine, with its offset, never by the body's own text or by the
// guard's wrapping of an expression; a call in a statement's own text is placed at the call.
func TestAnalyzeNamesTheStatementThatHoldsANestedFinding(t *testing.T) {
	t.Parallel()
	const sql = "select 1;\n\ncreate function f() returns bigint language plpgsql as $$ begin return nextval('events_id_seq'); end $$;\nselect\n  nextval('events_id_seq')"
	analysis, err := Analyze(sql)
	if err != nil {
		t.Fatal(err)
	}
	if len(analysis.Findings) != 2 {
		t.Fatalf("findings = %#v, want the routine's and the select's", analysis.Findings)
	}
	routine, call := analysis.Findings[0], analysis.Findings[1]
	if !strings.HasPrefix(routine.Statement, "create function f()") || routine.Location != strings.Index(sql, "create function") {
		t.Errorf("the routine's finding is %#v, want the create function statement at %d", routine, strings.Index(sql, "create function"))
	}
	if call.Location != strings.LastIndex(sql, "nextval") {
		t.Errorf("the select's finding is at %d, want its call at %d", call.Location, strings.LastIndex(sql, "nextval"))
	}
}

func TestAnalyzeReadsDerivedForeignEventTable(t *testing.T) {
	t.Parallel()
	analysis, err := Analyze(`create foreign table event_children () inherits (events) server foreign_server`)
	if err != nil {
		t.Fatal(err)
	}
	for _, finding := range analysis.Findings {
		if finding.Kind == DerivedEventTable {
			return
		}
	}
	t.Fatalf("findings = %#v, want a derived event table", analysis.Findings)
}

// SQL-standard bodies have a parsed sql_body tree and no AS string. The routine wrapper must
// not reject a harmless tree, and every nested call remains part of the ordinary SQL walk.
func TestAnalyzeReadsSQLStandardRoutineBodies(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sql string
		kind      FindingKind
		called    string
	}{
		{"harmless begin atomic", `create function f() returns integer language sql begin atomic select 1; end`, "", ""},
		{"drawing begin atomic", `create function f() returns bigint language sql begin atomic select 1; select nextval('events_id_seq'); end`, SequenceCall, "nextval"},
		{"harmless return", `create function f() returns integer language sql return 1`, "", ""},
		{"drawing return", `create function f() returns bigint language sql return nextval('events_id_seq')`, SequenceCall, "nextval"},
		{"implicit SQL begin atomic", `create function f() returns integer begin atomic select 1; end`, "", ""},
		{"implicit SQL begin atomic draws", `create function f() returns bigint begin atomic select setval('events_id_seq', 1); end`, SequenceCall, "setval"},
		{"implicit SQL harmless return", `create function f() returns integer return 1`, "", ""},
		{"implicit SQL return draws", `create function f() returns bigint return nextval('events_id_seq')`, SequenceCall, "nextval"},
		{"a body-less SQL routine is still refused", `create function f() returns integer language sql`, DynamicSQL, "unreadable routine"},
		{"a non-SQL language is still refused", `create function f() returns integer language plpgsql return 1`, DynamicSQL, "unreadable plpgsql routine"},
		{"a nested dynamic statement is still refused", `create function f() returns void language sql begin atomic do $$ declare q text := 'select 1'; begin execute q; end $$; end`, DynamicSQL, "execute"},
		{"a return that runs SQL text is still refused", `create function f(q text) returns xml return query_to_xml(q, false, false, '')`, DynamicSQL, "query_to_xml, which runs SQL text, in a CreateFunctionStmt"},
	} {
		t.Run(row.name, func(t *testing.T) {
			analysis, err := Analyze(row.sql)
			if err != nil {
				t.Fatal(err)
			}
			if row.kind == "" {
				if len(analysis.Findings) != 0 {
					t.Fatalf("harmless SQL-standard routine has findings %#v", analysis.Findings)
				}
				return
			}
			if len(analysis.Findings) != 1 || analysis.Findings[0].Kind != row.kind ||
				analysis.Findings[0].Name != row.called || analysis.Findings[0].Safe {
				t.Fatalf("SQL-standard routine findings = %#v, want one unsafe %s named %s",
					analysis.Findings, row.kind, row.called)
			}
		})
	}
}
