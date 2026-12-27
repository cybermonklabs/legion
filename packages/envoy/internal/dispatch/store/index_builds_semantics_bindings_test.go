package store

import "testing"

func TestGuardCursorAliasesKeepRecordAndIntegerBindingsSeparate(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	for _, cursor := range []struct{ name, declaration, source string }{
		{name: "alias", declaration: "c cursor for select 7 as id; a alias for c;", source: "a"},
		{name: "query_keyword_alias", declaration: "c cursor for select 7 as id; values alias for c;", source: "values"},
		{name: "quoted_cursor", declaration: `"Cursor" cursor for select 7 as id;`, source: `"Cursor"`},
		{name: "block_qualified_cursor", declaration: "c cursor for select 7 as id;", source: "blk.c"},
		{name: "quoted_qualified_alias", declaration: `"Cursor" cursor for select 7 as id; "Alias" alias for blk."Cursor";`, source: `blk."Alias"`},
		{name: "parameterized_alias", declaration: "c cursor (n integer) for select n as id; a alias for c;", source: "a(7)"},
	} {
		for _, use := range []struct {
			name, body, holds string
			refused           bool
		}{
			{name: "whole_record_is_not_integer", body: "execute format('insert into public.ib_sink values (%s)', r);", refused: true,
				holds: "not exists (select from public.ib_sink)"},
			{name: "record_field_into", body: "select 9 into r.id; insert into public.ib_sink values (r.id);",
				holds: "(select count(*) = 1 and sum(v) = 9 from public.ib_sink)"},
		} {
			t.Run(cursor.name+"/"+use.name, func(t *testing.T) {
				sql := "do $$ <<blk>> declare r integer := 41; " + cursor.declaration +
					" begin for r in " + cursor.source + " loop " + use.body + " end loop; end $$"
				input := guardRow{direct: []string{"create table public.ib_sink (v integer)"},
					pending: []string{"create table marker_cursor_alias (v integer)", sql}}
				if use.refused {
					input.refused = []string{}
				}
				runGuardRoleRow(t, rig, input, "marker_cursor_alias", use.holds)
			})
		}
	}
}

func TestGuardCursorAliasShadowingAndCopiedScalarTargetsRemainSupported(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	for _, row := range []struct{ name, sql, holds string }{
		{name: "inner_alias_shadows_an_outer_integer", sql: `do $$ declare a integer := 41; begin
			declare c cursor for select 7 as id; a alias for c; begin
				for r in a loop select 9 into r.id; insert into public.ib_sink values (r.id); end loop;
			end;
			execute format('insert into public.ib_sink values (%s)', a);
		end $$`, holds: "(select count(*) = 2 and sum(v) = 50 from public.ib_sink)"},
		{name: "inner_scalar_and_outer_scalar_survive_the_private_record", sql: `do $$ declare r integer := 41;
			c cursor for select 7 as id; a alias for c; begin
			for r in a loop
				declare r integer := 9; begin execute format('insert into public.ib_sink values (%s)', r); end;
			end loop;
			execute format('insert into public.ib_sink values (%s)', r);
		end $$`, holds: "(select count(*) = 2 and sum(v) = 50 from public.ib_sink)"},
		{name: "copied_local_integer_in_scalar_target_list", sql: `do $$ declare n integer; copied n%type; begin
			select 2, 3 into n, copied; insert into public.ib_sink values (n + copied);
		end $$`, holds: "(select count(*) = 1 and sum(v) = 5 from public.ib_sink)"},
		{name: "ordinary_query_record_loop", sql: `do $$ declare r record; begin
			for r in select 7 as id loop select 9 into r.id; insert into public.ib_sink values (r.id); end loop;
		end $$`, holds: "(select count(*) = 1 and sum(v) = 9 from public.ib_sink)"},
		{name: "ordinary_integer_range_loop", sql: `do $$ begin
			for n in 2..3 loop insert into public.ib_sink values (n); end loop;
		end $$`, holds: "(select count(*) = 2 and sum(v) = 5 from public.ib_sink)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := guardRow{direct: []string{"create table public.ib_sink (v integer)"},
				pending: []string{"create table marker_cursor_scalar (v integer)", row.sql}}
			runGuardRoleRow(t, rig, input, "marker_cursor_scalar", row.holds)
		})
	}
	for _, copied := range []string{"n%type", "public.ib_sink.v%type"} {
		t.Run("copied_integer_does_not_authorize_percent_s/"+copied, func(t *testing.T) {
			input := guardRow{direct: []string{"create table public.ib_sink (v integer)"}, refused: []string{},
				pending: []string{"create table marker_cursor_scalar (v integer)",
					"do $$ declare n integer; copied " + copied + " := 7; begin execute format('insert into public.ib_sink values (%s)', copied); end $$"}}
			runGuardRoleRow(t, rig, input, "marker_cursor_scalar", "not exists (select from public.ib_sink)")
		})
	}
}

func TestGuardSQLValueFunctionKeywordsAreNotDeclaredIntegers(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	for _, keyword := range []string{
		"current_catalog", "current_date", "current_role", "current_schema", "current_time", "current_timestamp",
		"current_user", "localtime", "localtimestamp", "session_user", "system_user", "user",
	} {
		t.Run(keyword, func(t *testing.T) {
			input := guardRow{direct: []string{"create table public.ib_sink (v integer)"}, refused: []string{},
				pending: []string{"create table marker_value_keyword (v integer)",
					"do $$ declare " + keyword + " integer := 4; begin execute format('insert into public.ib_sink values (%s)', " + keyword + "); end $$"}}
			runGuardRoleRow(t, rig, input, "marker_value_keyword", "not exists (select from public.ib_sink)")
		})
	}
	t.Run("ordinary_declared_integer_control", func(t *testing.T) {
		input := guardRow{direct: []string{"create table public.ib_sink (v integer)"},
			pending: []string{"create table marker_value_keyword (v integer)",
				"do $$ declare current_value integer := 4; begin execute format('insert into public.ib_sink values (%s)', current_value); end $$"}}
		runGuardRoleRow(t, rig, input, "marker_value_keyword", "(select count(*) = 1 and sum(v) = 4 from public.ib_sink)")
	})
}
