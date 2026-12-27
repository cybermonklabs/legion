package pgmigrate

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg"
)

func TestReadStatementsKeepsConflictTargetsAfterOutputExpressions(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sql, table, target string
	}{
		{name: "within_group", sql: "insert into public.ib_t (a, b) select mode() within group (order by 1), 2 case on conflict (a, b) do nothing returning a end", table: "ib_t", target: "(a, b)"},
		{name: "is_not_distinct_from", sql: "insert into public.ib_tb (a, b) select 1 is not distinct from 1, 2 case on conflict (a, b) do nothing returning b end", table: "ib_tb", target: "(a, b)"},
		{name: "zone_column", sql: "insert into public.ib_t (a, b) select zone case, 2 from public.ib_z on conflict (a, b) do nothing returning a end", table: "ib_t", target: "(a, b)"},
		{name: "timestamp_with_time_zone", sql: "insert into public.ib_tz (a, b) select '2026-01-01'::timestamp with time zone case, 2 on conflict (a, b) do nothing returning b end", table: "ib_tz", target: "(a, b)"},
		{name: "bare_label_without_later_end", sql: "insert into public.ib_t (a, b) select 1 is distinct from 2, 2 case on conflict (b, a) do nothing", table: "ib_t", target: "(b, a)"},
		{name: "distinct_from_nested_case_operand", sql: "insert into public.ib_t (a, b) select 1 is not distinct from case when true then case when false then 2 else 1 end else 3 end case, 2 on conflict (b, a) do nothing returning a end", table: "ib_t", target: "(b, a)"},
		{name: "real_at_time_zone", sql: "insert into public.ib_tz (a, b) select timestamp '2026-01-01' at time zone case when true then 'UTC' else 'Europe/Paris' end case, 2 on conflict (a, b) do nothing returning b end", table: "ib_tz", target: "(a, b)"},
		{name: "explicit_labels", sql: "insert into public.ib_t (a, b) select mode() within group (order by 1) as case, 2 as end on conflict (b, a) do nothing returning a as end", table: "ib_t", target: "(b, a)"},
		{name: "quoted_labels", sql: `insert into public.ib_t (a, b) select 1 is distinct from 2 "case", 2 "end" on conflict (a, b) do nothing returning a "end"`, table: "ib_t", target: "(a, b)"},
		{name: "no_conflict", sql: "insert into public.ib_t (a, b) select mode() within group (order by 1), 2 case returning a end", table: "ib_t"},
		{name: "case_subquery_join_on_conflict_column", sql: "insert into public.ib_t (a, b) select case when (select l.conflict from (select true as conflict) l join (select 1) r on conflict) then 1 else 2 end case, 2 on conflict (a, b) do nothing returning a end", table: "ib_t", target: "(a, b)"},
		{name: "case_keyword_identifiers", sql: "insert into public.ib_t (a, b) select case when q.on then q.into else q.returning end case, 2 from (select true as on, 1 as into, 2 as returning) q on conflict (b, a) do nothing returning a end", table: "ib_t", target: "(b, a)"},
		{name: "bare_collate_label", sql: "insert into public.ib_t (a, b) select 1 collate, 2 on conflict (a, b) do nothing returning a collate", table: "ib_t", target: "(a, b)"},
		{name: "explicit_collate_label", sql: "insert into public.ib_t (a, b) select 1 as collate, 2 on conflict (a, b) do nothing returning a as collate", table: "ib_t", target: "(a, b)"},
		{name: "real_collation", sql: `insert into public.ib_t (a, b) select 'a' collate "C" case, 2 on conflict (b, a) do nothing returning a end`, table: "ib_t", target: "(b, a)"},
		{name: "bare_like_label", sql: "insert into public.ib_t (a, b) select 1 like, 2 on conflict (a, b) do nothing returning a like", table: "ib_t", target: "(a, b)"},
		{name: "real_like", sql: "insert into public.ib_t (a, b) select 'a' like 'b' case, 2 on conflict (b, a) do nothing returning a end", table: "ib_t", target: "(b, a)"},
		{name: "bare_ilike_label", sql: "insert into public.ib_t (a, b) select 1 ilike, 2 on conflict (a, b) do nothing returning a ilike", table: "ib_t", target: "(a, b)"},
		{name: "real_ilike", sql: "insert into public.ib_t (a, b) select 'a' ilike 'b' case, 2 on conflict (b, a) do nothing returning a end", table: "ib_t", target: "(b, a)"},
		{name: "bare_and_label", sql: "insert into public.ib_t (a, b) select 1 and, 2 on conflict (a, b) do nothing returning a and", table: "ib_t", target: "(a, b)"},
		{name: "real_and", sql: "insert into public.ib_t (a, b) select true and false case, 2 on conflict (b, a) do nothing returning a end", table: "ib_t", target: "(b, a)"},
		{name: "bare_or_label", sql: "insert into public.ib_t (a, b) select 1 or, 2 on conflict (a, b) do nothing returning a or", table: "ib_t", target: "(a, b)"},
		{name: "real_or", sql: "insert into public.ib_t (a, b) select true or false case, 2 on conflict (b, a) do nothing returning a end", table: "ib_t", target: "(b, a)"},
		{name: "bare_is_label", sql: "insert into public.ib_t (a, b) select 1 is, 2 on conflict (a, b) do nothing returning a is", table: "ib_t", target: "(a, b)"},
		{name: "real_is_predicate", sql: "insert into public.ib_t (a, b) select 1 is null case, 2 on conflict (b, a) do nothing returning a end", table: "ib_t", target: "(b, a)"},
		{name: "bare_in_label", sql: "insert into public.ib_t (a, b) select 1 in, 2 on conflict (a, b) do nothing returning a in", table: "ib_t", target: "(a, b)"},
		{name: "real_in", sql: "insert into public.ib_t (a, b) select 1 in (1, 2) case, 2 on conflict (b, a) do nothing returning a end", table: "ib_t", target: "(b, a)"},
		{name: "bare_between_label", sql: "insert into public.ib_t (a, b) select 1 between, 2 on conflict (a, b) do nothing returning a between", table: "ib_t", target: "(a, b)"},
		{name: "real_between", sql: "insert into public.ib_t (a, b) select 1 between 0 and 2 case, 2 on conflict (b, a) do nothing returning a end", table: "ib_t", target: "(b, a)"},
		{name: "is_null_cast", sql: "insert into public.ib_t (a, b) select 1 is null::int case, 2 on conflict (a, b) do nothing returning a end", table: "ib_t", target: "(a, b)"},
		{name: "parenthesized_is_null_cast", sql: "insert into public.ib_t (a, b) select (1 is null)::int case, 2 on conflict (a, b) do nothing returning a end", table: "ib_t", target: "(a, b)"},
		{name: "at_local_cast", sql: "insert into public.ib_tz (a, b) select timestamp '2026-01-01' at local::date case, 2 on conflict (a, b) do nothing returning b end", table: "ib_tz", target: "(a, b)"},
		{name: "parenthesized_at_local_cast", sql: "insert into public.ib_tz (a, b) select (timestamp '2026-01-01' at local)::date case, 2 on conflict (a, b) do nothing returning b end", table: "ib_tz", target: "(a, b)"},
		{name: "any_cast", sql: "insert into public.ib_t (a, b) select 1 = any(array[2])::int case, 2 on conflict (a, b) do nothing returning a end", table: "ib_t", target: "(a, b)"},
		{name: "parenthesized_any_cast", sql: "insert into public.ib_t (a, b) select (1 = any(array[2]))::int case, 2 on conflict (a, b) do nothing returning a end", table: "ib_t", target: "(a, b)"},
		{name: "some_cast", sql: "insert into public.ib_tb (a, b) select 1 = some(array[2])::int case, 2 on conflict (b, a) do nothing returning b end", table: "ib_tb", target: "(b, a)"},
		{name: "parenthesized_some_cast", sql: "insert into public.ib_tb (a, b) select (1 = some(array[2]))::int case, 2 on conflict (b, a) do nothing returning b end", table: "ib_tb", target: "(b, a)"},
		{name: "all_cast", sql: "insert into public.ib_t (a, b) select 1 = all(array[2])::int case, 2 on conflict (a, b) do nothing returning a end", table: "ib_t", target: "(a, b)"},
		{name: "parenthesized_all_cast", sql: "insert into public.ib_t (a, b) select (1 = all(array[2]))::int case, 2 on conflict (a, b) do nothing returning a end", table: "ib_t", target: "(a, b)"},
		{name: "unicode_uescape", sql: "insert into public.ib_t (a, b) select U&'a!0062' uescape '!' case, 2 on conflict (a, b) do nothing returning a end", table: "ib_t", target: "(a, b)"},
		{name: "unicode_default_escape", sql: `insert into public.ib_t (a, b) select U&'a\0062' case, 2 on conflict (a, b) do nothing returning a end`, table: "ib_t", target: "(a, b)"},
		{name: "ordinary_string_control", sql: "insert into public.ib_t (a, b) select 'ab' case, 2 on conflict (a, b) do nothing returning a end", table: "ib_t", target: "(a, b)"},
		{name: "dollar_quoted_typed_constant", sql: "insert into public.ib_t (a, b) select date $$2000-01-01$$ case, 2 on conflict (b, a) do nothing returning a end", table: "ib_t", target: "(b, a)"},
		{name: "single_quoted_typed_constant_control", sql: "insert into public.ib_t (a, b) select date '2000-01-01' case, 2 on conflict (b, a) do nothing returning a end", table: "ib_t", target: "(b, a)"},
		{name: "national_like_column", sql: "insert into public.ib_t (a, b) select national like $$a$$ escape '!', 2 from public.probe on conflict (a, b) do nothing", table: "ib_t", target: "(a, b)"},
		{name: "national_character_typed_constant_control", sql: "insert into public.ib_t (a, b) select national character 'a' case, 2 on conflict (b, a) do nothing returning a end", table: "ib_t", target: "(b, a)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			want := DML{Writes: []RelationName{{Name: row.table}}}
			if row.target != "" {
				want.Conflicts = []Conflict{{Table: RelationName{Name: row.table}, Target: row.target}}
			}
			after := unsafeFollowingAlter()
			sql := " \n\t" + row.sql + ";\n\t" + after.text + ";"
			requireRolePieces(t, sql, []rolePieceWant{{text: row.sql, placed: []Placed{{Statement: want}}}, after})
		})
	}
}

func TestReadStatementsKeepsIntoAfterOutputExpressions(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sql, schema string
	}{
		{name: "distinct_from_label_union", sql: "select 1 is distinct from 2 case into ib_other.created union all select false end", schema: "ib_other"},
		{name: "ordinary_into_union", sql: "select true into ib_other.created union all select false", schema: "ib_other"},
		{name: "leftmost_into_nested_set_operations", sql: "select true into ib_other.created union all select false union all select true", schema: "ib_other"},
		{name: "public_timestamp_label_union", sql: "select '2026-01-01'::timestamp with time zone case into public.created union all select '2026-01-02'::timestamp with time zone end"},
		{name: "public_zone_label", sql: "select zone case into public.created from public.ib_z"},
		{name: "bare_collate_unqualified_into", sql: "select 1 collate into created"},
		{name: "explicit_collate_unqualified_into", sql: "select 1 as collate into created"},
		{name: "real_collation_unqualified_into", sql: `select 'a' collate "C" into created`},
		{name: "bare_collate_public_into", sql: "select 1 collate into public.created"},
		{name: "explicit_collate_public_into", sql: "select 1 as collate into public.created"},
		{name: "real_collation_public_into", sql: `select 'a' collate "C" into public.created`},
		{name: "bare_collate_nonpublic_into", sql: "select 1 collate into ib_other.created", schema: "ib_other"},
		{name: "explicit_collate_nonpublic_into", sql: "select 1 as collate into ib_other.created", schema: "ib_other"},
		{name: "real_collation_nonpublic_into", sql: `select 'a' collate "C" into ib_other.created`, schema: "ib_other"},
		{name: "bare_like_into", sql: "select 1 like into created"},
		{name: "bare_ilike_into", sql: "select 1 ilike into created"},
		{name: "bare_and_into", sql: "select 1 and into created"},
		{name: "bare_or_into", sql: "select 1 or into created"},
		{name: "bare_is_into", sql: "select 1 is into created"},
		{name: "bare_in_into", sql: "select 1 in into created"},
		{name: "bare_between_into", sql: "select 1 between into created"},
		{name: "is_null_cast_into", sql: "select 1 is null::int case into created"},
		{name: "at_local_cast_into", sql: "select timestamp '2026-01-01' at local::date case into public.created"},
		{name: "any_cast_into", sql: "select 1 = any(array[2])::int case into created"},
		{name: "some_cast_nonpublic_into", sql: "select 1 = some(array[2])::int case into ib_other.created", schema: "ib_other"},
		{name: "all_cast_into", sql: "select 1 = all(array[2])::int case into public.created"},
		{name: "unicode_uescape_into", sql: "select U&'a!0062' uescape '!' case into created"},
		{name: "ordinary_string_into_control", sql: "select 'ab' case into created"},
		{name: "dollar_quoted_typed_constant_into", sql: "select date $$2000-01-01$$ case into created"},
		{name: "single_quoted_typed_constant_into_control", sql: "select date '2000-01-01' case into created"},
	} {
		t.Run(row.name, func(t *testing.T) {
			after := unsafeFollowingAlter()
			want := CreateTable{Table: RelationName{Schema: row.schema, Name: "created"}}
			sql := " \n\t" + row.sql + ";\n\t" + after.text + ";"
			requireRolePieces(t, sql, []rolePieceWant{{text: row.sql, placed: []Placed{{Statement: want}}, refused: row.schema != ""}, after})
		})
	}
}

func TestReadStatementsKeepsIntoAfterNationalOperands(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, sql string }{
		{"national_like_dollar_quoted_escape", "select national like $$abc$$ escape '!' into public.was_readable from public.probe"},
		{"national_like_unicode_uescape", "select national like U&'a!0062' uescape '!' into public.was_readable from public.probe"},
		{"national_like_single_quoted_escape", "select national like 'abc' escape '!' into public.was_readable from public.probe"},
		{"national_char_typed_constant_control", "select national char 'a' into public.was_readable"},
		{"national_character_varying_typed_constant_control", "select national character varying 'a' into public.was_readable"},
		{"nchar_typed_constant_control", "select nchar 'a' into public.was_readable"},
	} {
		t.Run(row.name, func(t *testing.T) {
			after := unsafeFollowingAlter()
			want := CreateTable{Table: RelationName{Name: "was_readable"}}
			sql := " \n\t" + row.sql + ";\n\t" + after.text + ";"
			requireRolePieces(t, sql, []rolePieceWant{{text: row.sql, placed: []Placed{{Statement: want}}}, after})
		})
	}
}

func TestReadStatementsKeepsPersistenceWordIntoTargets(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sql string
		want      CreateTable
	}{
		{name: "bare_collate_label_into_local", sql: "select 1 collate into local", want: CreateTable{Table: RelationName{Name: "local"}}},
		{name: "into_local", sql: "select 1 into local", want: CreateTable{Table: RelationName{Name: "local"}}},
		{name: "into_global", sql: "select 1 into global", want: CreateTable{Table: RelationName{Name: "global"}}},
		{name: "into_temp", sql: "select 1 into temp", want: CreateTable{Table: RelationName{Name: "temp"}}},
		{name: "into_temporary", sql: "select 1 into temporary", want: CreateTable{Table: RelationName{Name: "temporary"}}},
		{name: "into_unlogged", sql: "select 1 into unlogged", want: CreateTable{Table: RelationName{Name: "unlogged"}}},
		{name: "into_temp_before_from", sql: "select 1 into temp from public.probe", want: CreateTable{Table: RelationName{Name: "temp"}}},
		{name: "into_local_schema", sql: "select 1 into local.zz", want: CreateTable{Table: RelationName{Schema: "local", Name: "zz"}}},
		{name: "into_temp_schema", sql: "select 1 into temp.zz", want: CreateTable{Table: RelationName{Schema: "temp", Name: "zz"}}},
		{name: "temp_control", sql: "select 1 into temp created", want: CreateTable{Table: RelationName{Name: "created"}, Temporary: true}},
		{name: "temporary_control", sql: "select 1 into temporary created", want: CreateTable{Table: RelationName{Name: "created"}, Temporary: true}},
		{name: "local_temp_control", sql: "select 1 into local temp created", want: CreateTable{Table: RelationName{Name: "created"}, Temporary: true}},
		{name: "unlogged_control", sql: "select 1 into unlogged created", want: CreateTable{Table: RelationName{Name: "created"}}},
		{name: "temp_table_control", sql: "select 1 into temp table created", want: CreateTable{Table: RelationName{Name: "created"}, Temporary: true}},
		{name: "local_temp_table_control", sql: "select 1 into local temp table created", want: CreateTable{Table: RelationName{Name: "created"}, Temporary: true}},
		{name: "table_control", sql: "select 1 into table created", want: CreateTable{Table: RelationName{Name: "created"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			after := unsafeFollowingAlter()
			refused := row.want.Temporary || row.want.Table.Schema != ""
			sql := " \n\t" + row.sql + ";\n\t" + after.text + ";"
			requireRolePieces(t, sql, []rolePieceWant{{text: row.sql, placed: []Placed{{Statement: row.want}}, refused: refused}, after})
		})
	}
}

// RETURNING WITH (OLD AS …, NEW AS …) is PostgreSQL 18's and libpg_query's grammar is PostgreSQL
// 17's, so these rows hold literal facts and only each control without the option meets libpg_query.
func TestReadStatementsKeepsReturningWithOutputAliases(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sql, control, target string
		writes                     []RelationName
	}{
		{
			name:    "insert_conflict_old_and_new",
			sql:     "insert into public.ib_t (a, b) values (1, 2) on conflict (b, a) do update set b = excluded.b returning with (old as o, new as n) o.a case, n.b end",
			control: "insert into public.ib_t (a, b) values (1, 2) on conflict (b, a) do update set b = excluded.b returning a case, b end",
			target:  "(b, a)",
			writes:  []RelationName{{Name: "ib_t"}},
		},
		{
			name:    "insert_new_only",
			sql:     "insert into public.ib_t (a, b) values (1, 2) on conflict (a, b) do nothing returning with (new as n) n.a collate",
			control: "insert into public.ib_t (a, b) values (1, 2) on conflict (a, b) do nothing returning a as collate",
			target:  "(a, b)",
			writes:  []RelationName{{Name: "ib_t"}},
		},
		{
			name:    "update_old_and_new",
			sql:     "update public.ib_t set b = 2 returning with (old as o, new as n) o.a case, n.b end",
			control: "update public.ib_t set b = 2 returning a case, b end",
			writes:  []RelationName{{Name: "ib_t"}},
		},
		{
			name:    "delete_old_only",
			sql:     "delete from public.ib_t where a = 1 returning with (old as o) o.a case",
			control: "delete from public.ib_t where a = 1 returning a case",
			writes:  []RelationName{{Name: "ib_t"}},
		},
		{
			name:    "modifying_with_keeps_outer_conflict",
			sql:     "with d as (update public.ib_source set b = 2 returning with (old as o, new as n) n.a case) insert into public.ib_t (a, b) select 1, 2 on conflict (a, b) do nothing returning a end",
			control: "with d as (update public.ib_source set b = 2 returning a case) insert into public.ib_t (a, b) select 1, 2 on conflict (a, b) do nothing returning a end",
			target:  "(a, b)",
			writes:  []RelationName{{Name: "ib_source"}, {Name: "ib_t"}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			want := DML{Writes: row.writes}
			if row.target != "" {
				want.Conflicts = []Conflict{{Table: RelationName{Name: "ib_t"}, Target: row.target}}
			}
			after := unsafeFollowingAlter()
			control := " \n\t" + row.control + ";\n\t" + after.text + ";"
			requireRolePieces(t, control, []rolePieceWant{{text: row.control, placed: []Placed{{Statement: want}}}, after})
			sql := " \n\t" + row.sql + ";\n\t" + after.text + ";"
			requireRolePiecesFacts(t, sql, []rolePieceWant{{text: row.sql, placed: []Placed{{Statement: want}}}, after})
		})
	}
}

func TestReadStatementsKeepsOutputExpressionsInsideAtomicBodies(t *testing.T) {
	t.Parallel()
	const insert = "insert into public.ib_t (a, b) select mode() within group (order by 1), 2 case on conflict (a, b) do nothing returning a end"
	after := unsafeFollowingAlter()
	body := insert + "; " + after.text + ";"
	definition := "create function public.ib_output() returns void language sql begin atomic " + body + " end"
	function := CreateFunction{Name: RelationName{Name: "ib_output"}, Language: "sql", Body: body}
	placed := []Placed{
		{Statement: function},
		{Statement: DML{Writes: []RelationName{{Name: "ib_t"}}, Conflicts: []Conflict{{Table: RelationName{Name: "ib_t"}, Target: "(a, b)"}}}, InBody: true, Function: true, At: -1},
		{Statement: after.placed[0].Statement, InBody: true, Function: true, At: -1},
	}
	requireRolePieces(t, " \n"+definition+";\n"+after.text+";", []rolePieceWant{{text: definition, placed: placed, refused: true}, after})
}

func TestReadStatementsRefusesCaseSwallowingOuterQueryClauses(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, sql string }{
		{"on_conflict", "insert into public.ib_t (a, b) select case when true then 1 on conflict (a, b) do nothing returning a end, 2"},
		{"returning", "insert into public.ib_t (a, b) select case when true then 1 returning a end, 2"},
		{"into", "select case when true then 1 into ib_other.created end"},
		{"into_unqualified", "select case when true then 1 into created end"},
		{"into_public", "select case when true then 1 into public.created end"},
	} {
		t.Run(row.name, func(t *testing.T) {
			after := unsafeFollowingAlter()
			sql := " \n" + row.sql + ";\n" + after.text + ";"
			if _, err := parseTree(sql); err == nil {
				t.Fatal("libpg_query accepts the fixture intended to put an outer clause inside CASE")
			}
			requireRoleRejection(t, sql, row.sql, after, func(reader string, statements []Statement) {
				requireOutputClassificationRefusal(t, reader, statements)
			})
		})
	}
}

func TestReadStatementsRefusesIncompleteOutputProductions(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, sql string }{
		{"is_not_missing_predicate", "select 1 is not into created"},
		{"is_distinct_missing_from", "select 1 is distinct into created"},
		{"is_distinct_from_missing_operand", "select 1 is distinct from into created"},
		{"not_like_missing_operand", "select 'a' not like into created"},
		{"not_ilike_missing_operand", "select 'a' not ilike into created"},
		{"not_in_missing_list", "select 1 not in into created"},
		{"between_missing_upper_bound", "select 1 between 0 and"},
		{"collate_missing_qualified_name", `select 'a' collate "C".`},
		{"at_time_zone_missing_operand", "select timestamp '2026-01-01' at time zone"},
		{"is_predicate_missing_cast_type", "select 1 is null::"},
		{"at_local_missing_cast_type", "select timestamp '2026-01-01' at local::"},
		{"any_missing_operand", "select 1 = any()"},
		{"some_missing_operand", "select 1 = some()"},
		{"all_missing_operand", "select 1 = all()"},
		{"is_predicate_missing_cast_type_before_into", "select 1 is null:: into created"},
		{"missing_cast_type_before_into", "select 1:: into created"},
		{"at_local_missing_cast_type_before_into", "select timestamp '2026-01-01' at local:: into created"},
		{"at_local_missing_cast_type_before_public_into", "select timestamp '2026-01-01' at local:: into public.created"},
		{"reserved_word_cast_type", "select 1::select"},
		{"reserved_word_cast_type_before_relation", "select 1::from public.probe"},
	} {
		t.Run(row.name, func(t *testing.T) {
			after := unsafeFollowingAlter()
			sql := " \n\t" + row.sql + ";\n\t" + after.text + ";"
			if _, err := parseTree(sql); err == nil {
				t.Fatal("libpg_query accepts the fixture intended to have an incomplete mandatory output production")
			}
			requireRoleRejection(t, sql, row.sql, after, func(reader string, statements []Statement) {
				requireOutputClassificationRefusal(t, reader, statements)
			})
		})
	}
}

func TestReadStatementsAsOnlyOutputLabelsMatchTheServersNonBareLabels(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	rows, err := conn.Query(ctx, "select word from pg_get_keywords() where not barelabel order by word")
	if err != nil {
		t.Fatal(err)
	}
	var server []string
	for rows.Next() {
		var word string
		if err := rows.Scan(&word); err != nil {
			t.Fatal(err)
		}
		server = append(server, word)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	var reader []string
	for word := range asOnlyOutputLabels {
		reader = append(reader, word)
	}
	slices.Sort(reader)
	if !slices.Equal(reader, server) {
		t.Fatalf("the reader's AS-only output labels %q, the server's labels that need AS %q", reader, server)
	}
}

func requireOutputClassificationRefusal(t *testing.T, reader string, statements []Statement) {
	t.Helper()
	if len(statements) != 1 {
		t.Errorf("%s = %#v, want one mandatory classification refusal", reader, statements)
		return
	}
	if _, ok := statements[0].(Unclassified); !ok {
		t.Errorf("%s = %#v, want Unclassified rather than an admitted incomplete reading", reader, statements[0])
		return
	}
	if why, fix := AnySizeRefusal(Placed{Statement: statements[0]}); why == "" || fix != fixUnclassified {
		t.Errorf("%s refusal = %q, fix %q; want a classification refusal and its classification remedy", reader, why, fix)
	}
}
