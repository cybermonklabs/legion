package pgmigrate

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestReadStatementsExcisesPLpgSQLIntoAroundAndInsideOnConflict(t *testing.T) {
	t.Parallel()
	table := RelationName{Name: "ib_pl"}
	withConflict := func(target string) DML {
		return DML{Writes: []RelationName{table}, Conflicts: []Conflict{{Table: table, Target: target}}}
	}
	other := RelationName{Schema: "ib_other", Name: "ib_t"}
	searchPath := NoTable{Head: "set_config"}

	for _, row := range []struct {
		name     string
		decl     string
		stmt     string
		runs     string
		want     Statement
		settings []Statement
		refused  bool
		calls    []RelationName
	}{
		{
			name: "into_splits_on_and_conflict",
			decl: "declare v int;",
			stmt: "insert into public.ib_pl values (1) on into v conflict (id) do nothing returning id",
			want: withConflict("(id)"),
		},
		{
			name: "into_strict_splits_on_and_conflict",
			decl: "declare v int;",
			stmt: "insert into public.ib_pl values (1) on into strict v conflict (id) do nothing returning id",
			want: withConflict("(id)"),
		},
		{
			name: "into_between_conflict_and_target",
			decl: "declare v int;",
			stmt: "insert into public.ib_pl values (1) on conflict into v (id) do nothing returning id",
			want: withConflict("(id)"),
		},
		{
			name: "into_between_target_and_do",
			decl: "declare v int;",
			stmt: "insert into public.ib_pl values (1) on conflict (id) into v do nothing returning id",
			want: withConflict("(id)"),
		},
		{
			name: "into_after_conflict_where_before_do",
			decl: "declare v int;",
			stmt: "insert into public.ib_pl values (1) on conflict (id) where id > 0 into v do nothing returning id",
			want: withConflict("(id) where id > 0"),
		},
		{
			name: "into_strictly_inside_conflict_target",
			decl: "declare v int;",
			stmt: "insert into public.ib_pl values (1) on conflict (id) into v where id > 0 do nothing returning id",
			want: withConflict("(id) where id > 0"),
		},
		{
			name: "into_inside_conflict_target_before_spaced_literal",
			decl: "declare v int;",
			stmt: "insert into public.ib_pl values (1) on conflict (id) into v where note = 'a  b' do nothing returning id",
			want: withConflict("(id) where note = 'a  b'"),
		},
		{
			name: "into_splits_targetless_on_conflict",
			decl: "declare v int;",
			stmt: "insert into public.ib_pl values (1) on into v conflict do nothing returning id",
			want: withConflict(""),
		},
		{
			name: "multi_target_and_record_field_into",
			decl: "declare a int; b int; rec record;",
			stmt: "insert into public.ib_pl values (1) on into a, b, rec.c conflict (id) do nothing returning id, 2, 3",
			want: withConflict("(id)"),
		},
		{
			name: "into_inside_modifying_cte_on_conflict",
			decl: "declare v int;",
			stmt: "with d as (insert into public.ib_pl values (1) on into v conflict (id) do nothing returning id) select id from d",
			want: withConflict("(id)"),
		},
		{
			name: "returning_into_control",
			decl: "declare v int;",
			stmt: "insert into public.ib_pl values (1) on conflict (id) do nothing returning id into v",
			want: withConflict("(id)"),
		},
		{
			name: "select_into_control",
			decl: "declare v int;",
			stmt: "select a into v from public.ib_pl",
			want: DML{},
		},
		{
			name: "insert_into_control",
			stmt: "insert into public.ib_pl values (1)",
			want: DML{Writes: []RelationName{table}},
		},
		{
			name: "merge_into_control",
			stmt: "merge into public.ib_pl t using (select 1 as id) s on t.id = s.id when matched then do nothing",
			want: DML{Writes: []RelationName{table}},
		},
		{
			name:    "retained_sql_into_after_insert_column",
			stmt:    "select insert into temp created from public.ib_source",
			want:    CreateTable{Table: RelationName{Name: "created"}, Temporary: true},
			refused: true,
		},
		{
			name:    "retained_sql_into_after_merge_column",
			stmt:    "select merge into public.created from public.ib_source",
			want:    CreateTable{Table: RelationName{Name: "created"}},
			refused: true,
		},
		{
			name: "select_insert_expression_procedural_into_control",
			decl: "declare v int;",
			stmt: "select insert + 0 into v from public.ib_source",
			want: DML{},
		},
		{
			name: "select_merge_expression_procedural_into_strict_control",
			decl: "declare v int;",
			stmt: "select merge + 0 into strict v from public.ib_source",
			want: DML{},
		},
		{
			name:  "function_call_split_by_procedural_into",
			decl:  "declare v int;",
			stmt:  "select public.ib_f into v (1)",
			want:  DML{},
			calls: []RelationName{{Name: "ib_f"}},
		},
		{
			name:    "retained_sql_into_after_merge_field_of_composite",
			stmt:    "select (s).merge into ib_other.hidden_merge from public.ib_source s",
			want:    CreateTable{Table: RelationName{Schema: "ib_other", Name: "hidden_merge"}},
			refused: true,
		},
		{
			name:    "retained_sql_into_after_insert_field_of_composite",
			stmt:    "select (s).insert into ib_other.hidden_insert from public.ib_source s",
			want:    CreateTable{Table: RelationName{Schema: "ib_other", Name: "hidden_insert"}},
			refused: true,
		},
		{
			name: "qualified_merge_column_procedural_into_control",
			decl: "declare v int;",
			stmt: "select s.merge into v from public.ib_source s",
			want: DML{},
		},
		{
			name: "quoted_merge_field_procedural_into_control",
			decl: "declare v int;",
			stmt: `select (s)."merge" into v from public.ib_source s`,
			want: DML{},
		},
		{
			name: "declared_insert_second_token_procedural_into",
			decl: "declare insert int; v int;",
			stmt: "select insert into v from public.ib_source",
			want: DML{},
		},
		{
			name: "declared_merge_second_token_procedural_into",
			decl: "declare merge int; v int;",
			stmt: "select merge into v from public.ib_source",
			want: DML{},
		},
		{
			name:    "declared_insert_later_token_retains_sql_into",
			decl:    "declare insert int;",
			stmt:    "select 1, insert into created from public.ib_source",
			want:    CreateTable{Table: RelationName{Name: "created"}},
			refused: true,
		},
		{
			name:    "declared_merge_later_token_retains_sql_into",
			decl:    "declare merge int;",
			stmt:    "select 1, merge into created from public.ib_source",
			want:    CreateTable{Table: RelationName{Name: "created"}},
			refused: true,
		},
		{
			name: "declared_insert_statement_head_control",
			decl: "declare insert int;",
			stmt: "insert into public.ib_pl values (1)",
			want: DML{Writes: []RelationName{table}},
		},
		{
			name: "declared_merge_statement_head_control",
			decl: "declare merge int;",
			stmt: "merge into public.ib_pl t using (select 1 as id) s on t.id = s.id when matched then do nothing",
			want: DML{Writes: []RelationName{table}},
		},
		{
			name: "unquoted_into_after_dot_ends_the_relation_name",
			decl: "declare as int;",
			stmt: "insert into public. into as ib_t values (30) on conflict (id) do nothing returning id",
			want: DML{Writes: []RelationName{{Name: "ib_t"}}, Conflicts: []Conflict{{Table: RelationName{Name: "ib_t"}, Target: "(id)"}}},
		},
		{
			name: "quoted_into_after_dot_names_the_relation_control",
			stmt: `insert into public."into" values (30)`,
			want: DML{Writes: []RelationName{{Name: "into"}}},
		},
		{
			name:     "three_name_datum_then_qualified_set_config",
			decl:     "<<blk>> declare r public.ib_source%rowtype;",
			stmt:     "select pg_catalog into blk.r.path .set_config('search_path', 'pg_catalog', true)",
			want:     DML{},
			settings: []Statement{searchPath},
			refused:  true,
			calls:    []RelationName{{Schema: "pg_catalog", Name: "set_config"}},
		},
		{
			name:     "strict_three_name_datum_then_qualified_set_config",
			decl:     "<<blk>> declare r public.ib_source%rowtype;",
			stmt:     "select pg_catalog into strict blk.r.path .set_config('search_path', 'pg_catalog', true)",
			want:     DML{},
			settings: []Statement{searchPath},
			refused:  true,
			calls:    []RelationName{{Schema: "pg_catalog", Name: "set_config"}},
		},
		{
			name:  "three_name_datum_then_qualified_function",
			decl:  "<<blk>> declare r public.ib_source%rowtype;",
			stmt:  "select public into blk.r.path .ib_f(1)",
			want:  DML{},
			calls: []RelationName{{Name: "ib_f"}},
		},
		{
			name:    "three_name_datum_then_qualified_relation",
			decl:    "<<blk>> declare r public.ib_source%rowtype;",
			stmt:    "insert into ib_other into blk.r.id .ib_t values (2) on conflict (id) do nothing returning id",
			want:    DML{Writes: []RelationName{other}, Conflicts: []Conflict{{Table: other, Target: "(id)"}}},
			refused: true,
		},
		{
			name: "three_name_datum_into_target_control",
			decl: "<<blk>> declare r public.ib_source%rowtype;",
			stmt: "insert into public.ib_pl values (1) on into blk.r.id conflict (id) do nothing returning id",
			want: withConflict("(id)"),
		},
		{
			name: "quoted_into_target_control",
			decl: `declare "V" int;`,
			stmt: `insert into public.ib_pl values (1) on into "V" conflict (id) do nothing returning id`,
			want: withConflict("(id)"),
		},
		{
			name: "block_qualified_into_target_control",
			decl: "<<blk>> declare v int;",
			stmt: "insert into public.ib_pl values (1) on into blk.v conflict (id) do nothing returning id",
			want: withConflict("(id)"),
		},
		{
			name: "scalar_list_into_control",
			decl: "declare a int; b int;",
			stmt: "select 1, 2 into a, b",
			want: DML{},
		},
		{
			name: "whole_record_into_strict_control",
			decl: "declare r record;",
			stmt: "select * into strict r from public.ib_source",
			want: DML{},
		},
		{
			name: "set_config_literal_after_procedural_into",
			decl: "declare outname text;",
			stmt: "select set_config( into outname 'application_name', 'ib', true)",
			want: DML{},
		},
		{
			name:     "set_config_guarded_literal_after_procedural_into",
			decl:     "declare outname text;",
			stmt:     "select set_config( into outname 'search_path', 'pg_catalog', true)",
			want:     DML{},
			settings: []Statement{searchPath},
			refused:  true,
		},
		{
			name:  "call_statement_control",
			stmt:  "call public.ib_p(1)",
			want:  DML{},
			calls: []RelationName{{Name: "ib_p"}},
		},
		{
			name: "nested_do_statement_control",
			stmt: "do $i$ declare v int; begin insert into public.ib_pl values (1) on into v conflict (id) do nothing returning id; end $i$",
			runs: "insert into public.ib_pl values (1) on into v conflict (id) do nothing returning id",
			want: withConflict("(id)"),
		},
		{
			name:    "unicode_prefix_leaves_merge_standalone",
			decl:    "declare ib_other record;",
			stmt:    `select U&"s".merge into ib_other.hidden_merge from public.ib_source s`,
			want:    CreateTable{Table: RelationName{Schema: "ib_other", Name: "hidden_merge"}},
			refused: true,
		},
		{
			name:    "unicode_custom_escape_prefix_leaves_merge_standalone",
			decl:    "declare ib_other record;",
			stmt:    `select U&"!0073" uescape '!'.merge into ib_other.hidden_merge from public.ib_source s`,
			want:    CreateTable{Table: RelationName{Schema: "ib_other", Name: "hidden_merge"}},
			refused: true,
		},
		{
			name: "ordinary_quoted_prefix_keeps_merge_compound",
			decl: "declare v int;",
			stmt: `select "s".merge into v from public.ib_source s`,
			want: DML{},
		},
		{
			name: "unicode_quoted_suffix_is_not_merge_keyword",
			decl: "declare v int;",
			stmt: `select s.U&"merge" into v from public.ib_source s`,
			want: DML{},
		},
		{
			name:    "unicode_suffix_survives_record_target_excision",
			decl:    "declare r record;",
			stmt:    `insert into ib_other into r.U&"ib_t" values (37) on conflict (id) do nothing returning id`,
			want:    DML{Writes: []RelationName{other}, Conflicts: []Conflict{{Table: other, Target: "(id)"}}},
			refused: true,
		},
		{
			name: "unicode_suffix_survives_public_target_excision",
			decl: "declare r record;",
			stmt: `insert into public into r.U&"ib_t" values (38) on conflict (id) do nothing returning id`,
			want: DML{Writes: []RelationName{{Name: "ib_t"}}, Conflicts: []Conflict{{Table: RelationName{Name: "ib_t"}, Target: "(id)"}}},
		},
		{
			name:     "unicode_call_suffix_survives_record_target_excision",
			decl:     "declare r record;",
			stmt:     `select pg_catalog into r.U&"set_config"('search_path', 'pg_catalog', true)`,
			want:     DML{},
			settings: []Statement{searchPath},
			refused:  true,
			calls:    []RelationName{{Schema: "pg_catalog", Name: "set_config"}},
		},
		{
			name:     "standalone_uescape_joins_unicode_call_after_excision",
			decl:     "declare v text;",
			stmt:     `select (U&"set!005fconfig" into v uescape '!' ('search_path', 'pg_catalog', true))`,
			want:     DML{},
			settings: []Statement{searchPath},
			refused:  true,
			calls:    []RelationName{{Name: "set_config"}},
		},
		{
			name:  "standalone_uescape_joins_safe_call_after_excision",
			decl:  "declare v text;",
			stmt:  `select (U&"ib!005ff" into v uescape '!' (1))`,
			want:  DML{},
			calls: []RelationName{{Name: "ib_f"}},
		},
		{
			name: "ordinary_uescape_column_survives_excision",
			decl: "declare v int;",
			stmt: "select uescape into v from public.ib_source",
			want: DML{},
		},
		{
			name:     "four_name_suffix_survives_three_name_target",
			decl:     "<<blk>> declare r public.ib_source%rowtype;",
			stmt:     "select pg_catalog into blk.r.path.set_config('search_path', 'pg_catalog', true)",
			want:     DML{},
			settings: []Statement{searchPath},
			refused:  true,
			calls:    []RelationName{{Schema: "pg_catalog", Name: "set_config"}},
		},
		{
			name:     "four_name_quoted_suffix_survives_three_name_target",
			decl:     `<<"Blk">> declare "R" public.ib_source%rowtype;`,
			stmt:     `select pg_catalog into "Blk"."R"."Path"."set_config"('search_path', 'pg_catalog', true)`,
			want:     DML{},
			settings: []Statement{searchPath},
			refused:  true,
			calls:    []RelationName{{Schema: "pg_catalog", Name: "set_config"}},
		},
		{
			name: "three_name_quoted_target_is_fully_excised",
			decl: `<<"Blk">> declare "R" public.ib_source%rowtype;`,
			stmt: `select 1 into "Blk"."R"."Path"`,
			want: DML{},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			body := " begin " + row.stmt + "; end "
			if row.decl != "" {
				body = " " + row.decl + body
			}
			runs := row.stmt
			if row.runs != "" {
				runs = row.runs
			}
			function := RelationName{Name: "ib_pl_fn"}
			facts := []Placed{{Statement: row.want, At: strings.Index(body, runs)}}
			refusals := []bool{row.refused && len(row.settings) == 0}
			followed := []FollowedStatement{{Function: function, Statement: row.want}}
			for _, setting := range row.settings {
				facts = append(facts, Placed{Statement: setting, At: -1})
				refusals = append(refusals, true)
				followed = append(followed, FollowedStatement{Function: function, Statement: setting})
			}
			if slices.ContainsFunc(row.calls, plCallee.Name.Same) {
				followed = append(followed, FollowedStatement{Function: plCallee.Name, Statement: DML{}})
			}
			requirePLBody(t, function.Name, body, plBodyWant{facts: facts, refused: row.refused, refusals: refusals, calls: row.calls, followed: followed})
		})
	}

	for _, row := range []struct {
		name  string
		decl  string
		stmt  string
		valid bool
	}{
		{
			name: "duplicate_procedural_into",
			decl: "declare a int; b int;",
			stmt: "insert into public.ib_pl values (1) into a on into b conflict (id) do nothing returning id",
		},
		{
			name: "empty_into_at_statement_end",
			decl: "declare v int;",
			stmt: "insert into public.ib_pl values (1) on conflict (id) do nothing returning id into",
		},
		{
			name: "empty_into_strict_at_statement_end",
			decl: "declare v int;",
			stmt: "insert into public.ib_pl values (1) on conflict (id) do nothing returning id into strict",
		},
		{
			name: "numeric_into_target",
			decl: "declare v int;",
			stmt: "insert into public.ib_pl values (1) on into 123 conflict (id) do nothing returning id",
		},
		{
			name: "trailing_comma_in_into_targets",
			decl: "declare a int;",
			stmt: "insert into public.ib_pl values (1) on conflict (id) do nothing returning id into a,",
		},
		{
			name: "record_first_in_into_target_list",
			decl: "declare r record; v int;",
			stmt: "select 1, 2 into r, v",
		},
		{
			name: "record_later_in_into_target_list",
			decl: "declare r record; v int;",
			stmt: "select 1, 2 into v, r",
		},
		{
			name:  "import_foreign_schema_into_control",
			stmt:  "import foreign schema ib_remote from server ib_server into public",
			valid: true,
		},
		{
			name: "do_new_has_no_trigger_context",
			stmt: "select 1 into new.written_version",
		},
		{
			name: "do_old_has_no_trigger_context",
			stmt: "select 1 into old.written_version",
		},
		{
			name: "do_quoted_new_has_no_trigger_context",
			stmt: `select 1 into "new"."WrittenVersion"`,
		},
		{
			name: "do_quoted_old_has_no_trigger_context",
			stmt: `select 1 into "old"."WrittenVersion"`,
		},
	} {
		t.Run("refuses_"+row.name, func(t *testing.T) {
			t.Parallel()
			body := " " + row.decl + " begin " + row.stmt + "; end "
			requirePLBodyRejected(t, "ib_pl_bad", body, row.stmt, row.valid)
		})
	}
}

func TestReadStatementsReadsRoutineParametersAsPLpgSQLIntoTargets(t *testing.T) {
	t.Parallel()
	function := RelationName{Name: "ib_pl_fn"}
	for _, row := range []struct {
		name, signature, stmt string
		want                  Statement
	}{
		{name: "named_in_parameter", signature: "(v int) returns void", stmt: "select 1 into v", want: DML{}},
		{name: "named_inout_parameter", signature: "(inout v int)", stmt: "select 1 into v", want: DML{}},
		{name: "named_out_parameter", signature: "(out v int)", stmt: "select 1 into v", want: DML{}},
		{name: "two_word_in_out_parameter", signature: "(in out v int)", stmt: "select 1 into v", want: DML{}},
		{name: "two_word_in_out_positional_parameter", signature: "(in out v int)", stmt: "select 1 into $1", want: DML{}},
		{name: "two_word_in_out_text_target", signature: "(in out v text)", stmt: "select 'ok' into v", want: DML{}},
		{name: "qualified_type_target", signature: `(v public."int") returns void`, stmt: "select 1 into v", want: DML{}},
		{name: "quoted_type_target", signature: `(v "int") returns void`, stmt: "select 1 into v", want: DML{}},
		{name: "modified_type_target", signature: "(v varchar(8)) returns void", stmt: "select 'ok' into v", want: DML{}},
		{name: "copied_type_target", signature: "(v public.ib_source.id%type) returns void", stmt: "select 1 into v", want: DML{}},
		{name: "positional_parameter", signature: "(int) returns void", stmt: "select 1 into $1", want: DML{}},
		{name: "positional_name_of_named_parameter", signature: "(v int) returns void", stmt: "select 1 into $1", want: DML{}},
		{name: "function_qualified_parameter", signature: "(v int) returns void", stmt: "select 1 into ib_pl_fn.v", want: DML{}},
		{name: "quoted_parameter", signature: `("V" int) returns void`, stmt: `select 1 into "V"`, want: DML{}},
		{name: "quoted_qualified_parameter", signature: `("V" int) returns void`, stmt: `select 1 into "ib_pl_fn"."V"`, want: DML{}},
		{name: "variadic_parameter", signature: "(variadic rest int[]) returns void", stmt: "select array[1] into rest", want: DML{}},
		{name: "strict_scalar_parameter_list", signature: "(a int, b int) returns void", stmt: "select 1, 2 into strict a, $2", want: DML{}},
		{name: "whole_record_parameter", signature: "(r record) returns void", stmt: "select 1 as id into r", want: DML{}},
		{name: "whole_row_parameter", signature: "(r public.ib_source) returns void", stmt: "select * into strict r from public.ib_source", want: DML{}},
		{name: "row_parameter_field_in_scalar_list", signature: "(r public.ib_source, v int) returns void", stmt: "select 1, 2 into v, r.id", want: DML{}},
		{name: "function_qualified_row_parameter_field", signature: "(r public.ib_source) returns void", stmt: "select 1 into ib_pl_fn.r.id", want: DML{}},
		{name: "record_parameter_first_in_list", signature: "(r record, v int) returns void", stmt: "select 1, 2 into r, v"},
		{name: "record_parameter_later_in_list", signature: "(r record, v int) returns void", stmt: "select 1, 2 into v, r"},
		{name: "positional_row_parameter_in_list", signature: "(r public.ib_source, v int) returns void", stmt: "select 1, 2 into v, $1"},
		{name: "undeclared_target_beside_parameter", signature: "(v int) returns void", stmt: "select 1 into w"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			body := " begin " + row.stmt + "; end "
			requireTarget := func(t *testing.T, reader string, statements []Statement) {
				t.Helper()
				if row.want == nil {
					requireOutputClassificationRefusal(t, reader, statements)
				} else {
					requireRoleFacts(t, reader, statements, []Statement{row.want})
				}
			}

			t.Run("without_parameters", func(t *testing.T) {
				requirePLBodyRejected(t, function.Name, body, row.stmt, false)
			})

			t.Run("with_parameters", func(t *testing.T) {
				text := "create function public." + function.Name + row.signature + " language plpgsql as $$" + body + "$$"
				after := unsafeFollowingAlter()
				sql := " \n\t" + text + ";\n\t" + after.text + ";"
				reading := requireRoleRejection(t, sql, text, after, func(reader string, statements []Statement) {
					t.Helper()
					if len(statements) == 0 {
						t.Errorf("%s = %#v, want %s's definition first", reader, statements, function.Name)
						return
					}
					definition, ok := statements[0].(CreateFunction)
					if !ok || definition.Name != function || definition.Language != "plpgsql" || definition.Body != body {
						t.Errorf("%s first statement = %#v, want %s's PL/pgSQL definition of %q", reader, statements[0], function.Name, body)
						return
					}
					if why, _ := AnySizeRefusal(Placed{Statement: definition}); why != "" {
						t.Errorf("%s refuses %s's definition: %s", reader, function.Name, why)
					}
					requireTarget(t, reader, statements[1:])
				}, Placed{}, Placed{InBody: true, Function: true, At: -1})
				if len(reading.Pieces[0].Placed) == 0 {
					return
				}
				definition, ok := reading.Pieces[0].Placed[0].Statement.(CreateFunction)
				if !ok {
					return
				}
				got, _, err := ReadFunctionBody(definition)
				if err != nil {
					t.Fatalf("ReadFunctionBody: %v", err)
				}
				requireTarget(t, "ReadFunctionBody", got)
			})
		})
	}
}

var plCallee = CreateFunction{Name: RelationName{Name: "ib_f"}, Args: "int4", Language: "sql", Body: "select 1"}

type plBodyPiece struct {
	name, text, sql string
	after           rolePieceWant
	definition      *CreateFunction
}

func plBodyPieces(function, body string) []plBodyPiece {
	after := unsafeFollowingAlter()
	definition := CreateFunction{Name: RelationName{Name: function}, Language: "plpgsql", Body: body}
	pieces := []plBodyPiece{
		{name: "do_block", text: "do $$" + body + "$$"},
		{name: "dormant_function", text: "create function public." + function + "() returns void language plpgsql as $$" + body + "$$", definition: &definition},
	}
	for i := range pieces {
		pieces[i].after = after
		pieces[i].sql = " \n\t" + pieces[i].text + ";\n\t" + after.text + ";"
	}
	return pieces
}

func (p plBodyPiece) placed(facts []Placed) []Placed {
	var placed []Placed
	if p.definition != nil {
		placed = append(placed, Placed{Statement: *p.definition})
	}
	for _, fact := range facts {
		fact.InBody, fact.Function = true, p.definition != nil
		if p.definition != nil || fact.At < 0 {
			fact.At = -1
		} else {
			fact.At += len("do $$")
		}
		placed = append(placed, fact)
	}
	return placed
}

type plBodyWant struct {
	facts         []Placed
	refused       bool
	refusals      []bool
	classes       []string
	calls         []RelationName
	followed      []FollowedStatement
	withoutOracle bool
}

func requirePLBody(t *testing.T, function, body string, want plBodyWant) {
	t.Helper()
	var facts []Statement
	for _, fact := range want.facts {
		facts = append(facts, fact.Statement)
	}
	refusals := want.refusals
	if refusals == nil {
		refusals = make([]bool, len(want.facts))
		if len(refusals) == 1 {
			refusals[0] = want.refused
		}
	}
	if len(refusals) != len(want.facts) {
		t.Fatalf("fixture has %d refusal outcomes for %d facts", len(refusals), len(want.facts))
	}
	check := func(t *testing.T, reader string, placed []Placed) {
		t.Helper()
		if len(placed) < len(want.facts) {
			t.Errorf("%s has %d facts, want at least %d", reader, len(placed), len(want.facts))
			return
		}
		for i := range want.facts {
			requireRoleRefusal(t, reader, placed[i], refusals[i])
			class := ""
			if i < len(want.classes) {
				class = want.classes[i]
			}
			if class == "" {
				if _, dynamic := want.facts[i].Statement.(DynamicSQL); dynamic {
					class = "template"
				}
			}
			if class != "" {
				requireTemplateRefusal(t, reader, placed[i], class)
			}
		}
	}
	for _, piece := range plBodyPieces(function, body) {
		t.Run(piece.name, func(t *testing.T) {
			pieces := []rolePieceWant{{text: piece.text, placed: piece.placed(want.facts), refused: want.refused}, piece.after}
			var reading Reading
			if want.withoutOracle {
				reading = requireRolePiecesFacts(t, piece.sql, pieces)
			} else {
				reading = requireRolePieces(t, piece.sql, pieces)
			}
			placed := reading.Pieces[0].Placed
			if piece.definition != nil && len(placed) > 0 {
				requireRoleRefusal(t, "ReadPieces definition", placed[0], false)
				placed = placed[1:]
			}
			check(t, "ReadPieces", placed)
			if want.calls != nil {
				_, calls, err := ReadStatementsAndCalls(piece.sql)
				if err != nil {
					t.Fatalf("ReadStatementsAndCalls: %v", err)
				}
				if !slices.Equal(calls, want.calls) {
					t.Errorf("ReadStatementsAndCalls calls = %#v, want %#v without an INTO-target call", calls, want.calls)
				}
				if !slices.Equal(reading.Pieces[0].Calls, want.calls) {
					t.Errorf("ReadPieces calls = %#v, want %#v without an INTO-target call", reading.Pieces[0].Calls, want.calls)
				}
			}
			if piece.definition == nil {
				return
			}

			gotBody, bodyCalls, err := ReadFunctionBody(*piece.definition)
			if err != nil {
				t.Fatalf("ReadFunctionBody: %v", err)
			}
			requireRoleFacts(t, "ReadFunctionBody", gotBody, facts)
			bodyPlaced := make([]Placed, len(gotBody))
			for i, statement := range gotBody {
				bodyPlaced[i] = Placed{Statement: statement, InBody: true, Function: true}
			}
			check(t, "ReadFunctionBody", bodyPlaced)
			if want.calls != nil && !slices.Equal(bodyCalls, want.calls) {
				t.Errorf("ReadFunctionBody calls = %#v, want %#v without an INTO-target call", bodyCalls, want.calls)
			}
			if want.followed == nil {
				return
			}

			followed, err := FollowCalls([]RelationName{piece.definition.Name}, func(call RelationName) []CreateFunction {
				switch {
				case call.Same(piece.definition.Name):
					return []CreateFunction{*piece.definition}
				case call.Same(plCallee.Name):
					return []CreateFunction{plCallee}
				}
				return nil
			})
			if err != nil {
				t.Fatalf("FollowCalls: %v", err)
			}
			parsed := func(followed, expected []FollowedStatement) []FollowedStatement {
				compared := slices.Clone(followed)
				for i := range compared {
					if i < len(expected) {
						compared[i].Statement = roleComparableFact(t, compared[i].Statement, expected[i].Statement)
					} else {
						compared[i].Statement = roleComparableFact(t, compared[i].Statement)
					}
				}
				return compared
			}
			if !reflect.DeepEqual(parsed(followed, want.followed), parsed(want.followed, nil)) {
				t.Errorf("FollowCalls = %#v, want %#v", followed, want.followed)
			}
			followedPlaced := make([]Placed, len(followed))
			for i, fact := range followed {
				followedPlaced[i] = Placed{Statement: fact.Statement, InBody: true, Function: true, Template: fact.Template}
			}
			check(t, "FollowCalls", followedPlaced)
		})
	}
}

func requirePLBodyRejected(t *testing.T, function, body, stmt string, valid bool) {
	t.Helper()
	for _, piece := range plBodyPieces(function, body) {
		t.Run(piece.name, func(t *testing.T) {
			if _, err := libpgQueryRead(piece.sql); (err == nil) != valid {
				t.Fatalf("libpg_query's reading of the PL/pgSQL fixture: %v; want it valid=%t", err, valid)
			}
			requireRoleRejection(t, piece.sql, piece.text, piece.after, func(reader string, statements []Statement) {
				t.Helper()
				if piece.definition != nil {
					if len(statements) == 0 || !reflect.DeepEqual(roleComparableFact(t, statements[0]), roleComparableFact(t, *piece.definition)) {
						t.Errorf("%s = %#v, want %#v first", reader, statements, *piece.definition)
						return
					}
					statements = statements[1:]
				}
				requireOutputClassificationRefusal(t, reader, statements)
			}, piece.placed([]Placed{{At: strings.Index(body, stmt)}})...)
			if piece.definition == nil {
				return
			}
			gotBody, _, err := ReadFunctionBody(*piece.definition)
			if err != nil {
				t.Fatalf("ReadFunctionBody: %v", err)
			}
			requireOutputClassificationRefusal(t, "ReadFunctionBody", gotBody)
		})
	}
}

func TestReadStatementsRefusesFormatPlaceholderInDMLKeywordSlot(t *testing.T) {
	t.Parallel()
	sink := RelationName{Name: "ib_sink"}
	placeholderTable := RelationName{Placeholder: "%I"}

	for _, row := range []struct {
		name            string
		execute         string
		want            Statement
		refused         bool
		placeholderCall bool
		class           string
	}{
		{
			name:    "literal_table_on_placeholder",
			execute: "execute format('insert into ib_sink values (1) on %I do nothing', 'conflict')",
			want:    DynamicSQL{},
			refused: true,
			class:   "keyword",
		},
		{
			name:    "placeholder_table_on_placeholder",
			execute: "execute format('insert into %I values (1) on %I do nothing', 'ib_sink', 'conflict')",
			want:    DynamicSQL{},
			refused: true,
			class:   "keyword",
		},
		{
			name:            "placeholder_table_on_placeholder_with_target",
			execute:         "execute format('insert into %I values (1) on %I (id) do nothing', 'ib_sink', 'conflict')",
			want:            DynamicSQL{},
			refused:         true,
			placeholderCall: true,
			class:           "keyword",
		},
		{
			name:    "legal_table_placeholder_control",
			execute: "execute format('insert into %I (id) values (1)', 'ib_sink')",
			want:    DML{Writes: []RelationName{placeholderTable}},
		},
		{
			name:    "legal_join_on_placeholder_control",
			execute: "execute format('insert into ib_sink (id) select a.id from ib_a a join ib_b b on %I = b.id', 'a.id')",
			want:    DML{Writes: []RelationName{sink}},
		},
		{
			name:    "literal_on_conflict_target_placeholder_control",
			execute: "execute format('insert into ib_sink values (1) on conflict (%I) do nothing', 'id')",
			want:    DML{Writes: []RelationName{sink}, Conflicts: []Conflict{{Table: sink, Target: "(%I)"}}},
			refused: true,
			class:   "conflict",
		},
		{
			name:    "placeholder_table_literal_on_conflict_control",
			execute: "execute format('insert into %I values (1) on conflict (id) do nothing', 'ib_sink')",
			want:    DML{Writes: []RelationName{placeholderTable}, Conflicts: []Conflict{{Table: placeholderTable, Target: "(id)"}}},
			refused: true,
			class:   "conflict",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			body := " begin " + row.execute + "; end "
			fact := Placed{Statement: row.want, Template: true, NameTemplate: true, ValueArgs: true, At: strings.Index(body, row.execute)}
			want := plBodyWant{facts: []Placed{fact}, refused: row.refused, classes: []string{row.class}}
			if !row.placeholderCall {
				want.followed = []FollowedStatement{{Function: RelationName{Name: "ib_tpl"}, Statement: row.want, Template: true}}
			}
			requirePLBody(t, "ib_tpl", body, want)
		})
	}
}

func TestReadStatementsSeparatesInsertSourceFromConflictTailAndDoBoundary(t *testing.T) {
	t.Parallel()
	table := RelationName{Name: "ib_t"}

	for _, row := range []struct {
		name      string
		sql       string
		writes    []RelationName
		conflicts []Conflict
	}{
		{
			name:      "join_on_conflict_before_real_conflict",
			sql:       "insert into public.ib_t (a, b) select p.a, p.b from public.ib_a p join public.ib_b q on conflict where p.a > 0 on conflict (a, b) do nothing",
			conflicts: []Conflict{{Table: table, Target: "(a, b)"}},
		},
		{
			name: "join_on_conflict_without_real_conflict",
			sql:  "insert into public.ib_t (a, b) select p.a, p.b from public.ib_a p join public.ib_b q on conflict",
		},
		{
			name:      "conflict_where_qualified_do",
			sql:       "insert into public.ib_t (a, b) values (1, 2) on conflict (a, b) where probe.do > 0 do nothing",
			conflicts: []Conflict{{Table: table, Target: "(a, b) where probe.do > 0"}},
		},
		{
			name:      "conflict_where_parenthesized_qualified_do",
			sql:       "insert into public.ib_t (a, b) values (1, 2) on conflict (a, b) where (ib_t.do > 0) do update set b = excluded.b",
			conflicts: []Conflict{{Table: table, Target: "(a, b) where (ib_t.do > 0)"}},
		},
		{
			name:      "conflict_where_parenthesized_unqualified_do",
			sql:       "insert into public.ib_t (a, b) values (1, 2) on conflict (a, b) where (xmlelement(name do) is not null) do nothing",
			conflicts: []Conflict{{Table: table, Target: "(a, b) where (xmlelement(name do) is not null)"}},
		},
		{
			name:      "conflict_index_expression_unqualified_do",
			sql:       "insert into public.ib_t (a, b) values (1, 2) on conflict ((xmlelement(name do)::text)) do nothing",
			conflicts: []Conflict{{Table: table, Target: "((xmlelement(name do)::text))"}},
		},
		{
			name:   "nested_conflict_where_parenthesized_unqualified_do",
			sql:    "with d as (insert into public.ib_t (a, b) values (1, 2) on conflict (a, b) where (xmlelement(name do) is not null) do nothing returning a) insert into public.ib_t (a, b) select a, a from d on conflict (a, b) do nothing",
			writes: []RelationName{table, table},
			conflicts: []Conflict{
				{Table: table, Target: "(a, b) where (xmlelement(name do) is not null)"},
				{Table: table, Target: "(a, b)"},
			},
		},
		{
			name: "parenthesized_join_rhs_without_real_conflict",
			sql:  "insert into public.ib_t (id) select p.id from public.ib_a p join (public.ib_b q cross join public.ib_c r) on conflict",
		},
		{
			name:      "parenthesized_join_rhs_before_real_conflict",
			sql:       "insert into public.ib_t (id) select p.id from public.ib_a p join (public.ib_b q cross join public.ib_c r) on conflict on conflict (id) do nothing",
			conflicts: []Conflict{{Table: table, Target: "(id)"}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			writes := row.writes
			if writes == nil {
				writes = []RelationName{table}
			}
			want := DML{Writes: writes, Conflicts: row.conflicts}
			after := unsafeFollowingAlter()
			sql := " \n\t" + row.sql + ";\n\t" + after.text + ";"
			requireRolePieces(t, sql, []rolePieceWant{{text: row.sql, placed: []Placed{{Statement: want}}}, after})
		})
	}
}

func TestReadStatementsDistinguishesRawPLIdentifierSuffixes(t *testing.T) {
	t.Parallel()
	for _, name := range []struct {
		name, spelling string
		call           RelationName
	}{
		{name: "ordinary", spelling: "ib_f", call: RelationName{Name: "public"}},
		{name: "quoted", spelling: `"ib_f"`, call: RelationName{Name: "public"}},
		{name: "unicode", spelling: `U&"ib_f"`, call: RelationName{Name: "ib_f"}},
		{name: "unicode_default_escape", spelling: `U&"ib\005ff"`, call: RelationName{Name: "ib_f"}},
		{name: "unicode_custom_escape", spelling: `U&"ib!005ff" uescape '!'`, call: RelationName{Name: "ib_f"}},
	} {
		t.Run(name.name, func(t *testing.T) {
			for _, target := range []struct{ name, declaration, spelling string }{
				{name: "record", declaration: "declare r record;", spelling: "r"},
				{name: "block_record", declaration: "<<blk>> declare r record;", spelling: "blk.r"},
				{name: "quoted_record", declaration: `declare "R" record;`, spelling: `"R"`},
			} {
				t.Run(target.name, func(t *testing.T) {
					for _, strict := range []string{"", "strict "} {
						t.Run(strings.TrimSpace("into "+strict), func(t *testing.T) {
							stmt := "select public into " + strict + target.spelling + "." + name.spelling + "(1)"
							body := " " + target.declaration + " begin " + stmt + "; end "
							function := RelationName{Name: "ib_raw"}
							followed := []FollowedStatement{{Function: function, Statement: DML{}}}
							if name.call == plCallee.Name {
								followed = append(followed, FollowedStatement{Function: plCallee.Name, Statement: DML{}})
							}
							requirePLBody(t, function.Name, body, plBodyWant{
								facts:    []Placed{{Statement: DML{}, At: strings.Index(body, stmt)}},
								calls:    []RelationName{name.call},
								followed: followed,
							})
						})
					}
				})
			}
		})
	}
}

func TestReadStatementsKeepsUnicodeCallsInPLExpressionFragments(t *testing.T) {
	t.Parallel()
	for _, name := range []struct {
		name, spelling string
		call           RelationName
	}{
		{name: "ordinary", spelling: "set_config", call: RelationName{Name: "set_config"}},
		{name: "quoted", spelling: `"set_config"`, call: RelationName{Name: "set_config"}},
		{name: "unicode_default_escape", spelling: `U&"set\005fconfig"`, call: RelationName{Name: "set_config"}},
		{name: "unicode_custom_escape", spelling: `U&"set!005fconfig" uescape '!'`, call: RelationName{Name: "set_config"}},
		{name: "qualified_unicode", spelling: `pg_catalog.U&"set!005fconfig" uescape '!'`, call: RelationName{Schema: "pg_catalog", Name: "set_config"}},
	} {
		t.Run(name.name, func(t *testing.T) {
			for _, setting := range []string{"search_path", "application_name"} {
				t.Run(setting, func(t *testing.T) {
					call := name.spelling + "('" + setting + "', 'pg_catalog', true)"
					for _, fragment := range []struct{ name, body string }{
						{name: "declaration", body: " declare n text := " + call + "; begin perform 1; end "},
						{name: "assignment", body: " declare n text; begin n := " + call + "; perform 1; end "},
						{name: "if_condition", body: " begin if " + call + " = 'pg_catalog' then perform 1; end if; end "},
						{name: "while_condition", body: " begin while " + call + " = 'pg_catalog' loop perform 1; exit; end loop; end "},
						{name: "raise_argument", body: " begin raise notice '%', " + call + "; perform 1; end "},
					} {
						t.Run(fragment.name, func(t *testing.T) {
							function := RelationName{Name: "ib_expr"}
							facts := []Placed{{Statement: DML{}, At: strings.Index(fragment.body, "perform 1")}}
							followed := []FollowedStatement{{Function: function, Statement: DML{}}}
							refusals := []bool{false}
							if setting == "search_path" {
								fact := NoTable{Head: "set_config"}
								facts = append(facts, Placed{Statement: fact, At: -1})
								followed = append(followed, FollowedStatement{Function: function, Statement: fact})
								refusals = append(refusals, true)
							}
							requirePLBody(t, function.Name, fragment.body, plBodyWant{facts: facts, refused: setting == "search_path", refusals: refusals, calls: []RelationName{name.call}, followed: followed})
						})
					}
				})
			}
		})
	}
}

func TestReadStatementsGivesCursorForLoopsRecordTargets(t *testing.T) {
	t.Parallel()
	for _, cursor := range []struct{ name, declaration, use string }{
		{name: "plain", declaration: "c cursor for select 1 as id;", use: "c"},
		{name: "parameterized", declaration: "c cursor (k int) for select k as id;", use: "c(1)"},
	} {
		t.Run(cursor.name, func(t *testing.T) {
			for _, row := range []struct {
				name, stmt string
				valid      bool
			}{
				{name: "record_field", stmt: "select 2 into r.id", valid: true},
				{name: "quoted_record_field", stmt: `select 2 into "r"."id"`, valid: true},
				{name: "strict_record_field", stmt: "select 2 into strict r.id", valid: true},
				{name: "field_in_scalar_list", stmt: "select 2, 3 into v, r.id", valid: true},
				{name: "whole_record", stmt: "select 2 as id into r", valid: true},
				{name: "whole_record_first_in_scalar_list", stmt: "select 2, 3 into r, v"},
				{name: "whole_record_last_in_scalar_list", stmt: "select 2, 3 into v, r"},
			} {
				t.Run(row.name, func(t *testing.T) {
					body := " declare v integer; " + cursor.declaration + " begin for r in " + cursor.use + " loop " + row.stmt + "; end loop; end "
					if !row.valid {
						requirePLBodyRejected(t, "ib_cursor", body, row.stmt, false)
						return
					}
					requirePLBody(t, "ib_cursor", body, plBodyWant{
						facts:    []Placed{{Statement: DML{}, At: strings.Index(body, row.stmt)}},
						followed: []FollowedStatement{{Function: RelationName{Name: "ib_cursor"}, Statement: DML{}}},
					})
				})
			}
		})
	}
}
