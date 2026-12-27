package pgmigrate

import (
	"slices"
	"strings"
	"testing"
)

func requireQuerySemanticsTemplate(t *testing.T, source string, want []Statement, refused bool) Piece {
	t.Helper()
	statements, err := ReadStatements(source)
	if err != nil {
		t.Fatalf("ReadStatements: %v", err)
	}
	requireRoleFacts(t, "ReadStatements", statements, want)
	statements, _, err = ReadStatementsAndCalls(source)
	if err != nil {
		t.Fatalf("ReadStatementsAndCalls: %v", err)
	}
	requireRoleFacts(t, "ReadStatementsAndCalls", statements, want)
	reading, err := ReadPieces(source)
	if err != nil || len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil {
		t.Fatalf("ReadPieces = %#v, %v; want one complete template owner", reading, err)
	}
	piece := reading.Pieces[0]
	statements = nil
	anyRefused := false
	for _, placed := range piece.Placed {
		statements = append(statements, placed.Statement)
		if !placed.InBody || !placed.Template || placed.Function {
			t.Errorf("template placement = %#v, want an executed DO template", placed)
		}
		why, fix := AnySizeRefusal(placed)
		if (why == "") != (fix == "") {
			t.Errorf("refusal has no matching reason or fix: %q; %q", why, fix)
		}
		anyRefused = anyRefused || why != ""
	}
	requireRoleFacts(t, "ReadPieces", statements, want)
	if anyRefused != refused {
		t.Errorf("template refused=%t, want %t: %#v", anyRefused, refused, piece.Placed)
	}
	return piece
}

func TestQuerySemanticsTemplateKeepsNestedWrites(t *testing.T) {
	t.Parallel()
	changed := RelationName{Name: "ib_changed"}
	sink := RelationName{Name: "ib_sink"}
	for _, row := range []struct {
		name, template, literal string
		want                    []Statement
	}{
		{
			name:     "cte_upsert_into_creation",
			template: "with changed as (insert into public.ib_changed values (%s) on conflict (id) do nothing returning id) select id into public.ib_created from changed",
			literal:  "with changed as (insert into public.ib_changed values (1) on conflict (id) do nothing returning id) select id into public.ib_created from changed",
			want:     []Statement{DML{Writes: []RelationName{changed}, Conflicts: []Conflict{{Table: changed, Target: "(id)"}}}, CreateTable{Table: RelationName{Name: "ib_created"}}},
		},
		{
			name:     "complete_parenthesized_creation",
			template: "((with changed as (update public.ib_changed set id = %s returning id) select id into public.ib_created from changed))",
			literal:  "((with changed as (update public.ib_changed set id = 1 returning id) select id into public.ib_created from changed))",
			want:     []Statement{DML{Writes: []RelationName{changed}}, CreateTable{Table: RelationName{Name: "ib_created"}}},
		},
		{
			name:     "parenthesized_cte_outer_upsert",
			template: "with changed as (delete from public.ib_changed where id = %L returning id) insert into public.ib_sink (select id from changed) on conflict (id) do nothing returning id",
			literal:  "with changed as (delete from public.ib_changed where id = '1' returning id) insert into public.ib_sink (select id from changed) on conflict (id) do nothing returning id",
			want:     []Statement{DML{Writes: []RelationName{changed, sink}, Conflicts: []Conflict{{Table: sink, Target: "(id)"}}}},
		},
		{
			name:     "subquery_keeps_inner_cte_write",
			template: "select source.id from (with changed as (update public.ib_changed set id = %L returning id) select id from changed) source",
			literal:  "select source.id from (with changed as (update public.ib_changed set id = '1' returning id) select id from changed) source",
			want:     []Statement{DML{Writes: []RelationName{changed}}},
		},
		{
			name:     "scalar_subquery_keeps_inner_cte_write",
			template: "select (with changed as (delete from public.ib_changed where id = %L returning id) select id from changed)",
			literal:  "select (with changed as (delete from public.ib_changed where id = '1' returning id) select id from changed)",
			want:     []Statement{DML{Writes: []RelationName{changed}}},
		},
		{
			name:     "returning_subquery_keeps_inner_cte_write",
			template: "insert into public.ib_sink values (%L) on conflict (id) do nothing returning (with changed as (update public.ib_changed set id = 2 returning id) select id from changed)",
			literal:  "insert into public.ib_sink values ('1') on conflict (id) do nothing returning (with changed as (update public.ib_changed set id = 2 returning id) select id from changed)",
			want:     []Statement{DML{Writes: []RelationName{sink, changed}, Conflicts: []Conflict{{Table: sink, Target: "(id)"}}}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			requireRoleFacts(t, "independent literal", readsAsLibpgQueryDoes(t, row.literal), row.want)
			source := "do $body$ begin execute format('" + row.template + "', '1'); end $body$"
			if strings.Contains(row.template, "%s") {
				source = "do $body$ declare value integer := 1; begin execute format('" + row.template + "', value); end $body$"
			}
			refused := slices.ContainsFunc(row.want, func(statement Statement) bool {
				_, creation := statement.(CreateTable)
				return creation
			})
			requireQuerySemanticsTemplate(t, source, row.want, refused)
		})
	}
}

func TestQuerySemanticsTemplateKeepsCompleteClauseTails(t *testing.T) {
	t.Parallel()
	sink := RelationName{Name: "ib_sink"}
	for _, row := range []struct {
		name, template, literal, arguments string
	}{
		{
			name:      "read_only",
			template:  "insert into public.ib_sink select %L for read only on conflict (id) do nothing returning id",
			literal:   "insert into public.ib_sink select '1' for read only on conflict (id) do nothing returning id",
			arguments: "'1'",
		},
		{
			name:      "parenthesized_read_only",
			template:  "insert into public.ib_sink (select %L for read only) on conflict (id) do nothing returning id",
			literal:   "insert into public.ib_sink (select '1' for read only) on conflict (id) do nothing returning id",
			arguments: "'1'",
		},
		{
			name:      "tablesample_repeatable",
			template:  "insert into public.ib_sink select %L from public.ib_source tablesample system (10) repeatable (7) on conflict (id) do nothing returning id",
			literal:   "insert into public.ib_sink select '1' from public.ib_source tablesample system (10) repeatable (7) on conflict (id) do nothing returning id",
			arguments: "'1'",
		},
		{
			name:      "tablesample_join_using",
			template:  "insert into public.ib_sink select %L from public.ib_source a tablesample bernoulli (10) join public.ib_other b using (%I) on conflict (id) do nothing returning id",
			literal:   "insert into public.ib_sink select '1' from public.ib_source a tablesample bernoulli (10) join public.ib_other b using (id) on conflict (id) do nothing returning id",
			arguments: "'1', 'id'",
		},
		{
			name:      "overriding_system",
			template:  "insert into public.ib_sink (id) overriding system value values (%L) on conflict (id) do nothing returning id",
			literal:   "insert into public.ib_sink (id) overriding system value values ('1') on conflict (id) do nothing returning id",
			arguments: "'1'",
		},
		{
			name:      "overriding_user_tablesample",
			template:  "insert into public.ib_sink overriding user value select %L from public.ib_source tablesample system (10) on conflict (id) do nothing returning id",
			literal:   "insert into public.ib_sink overriding user value select '1' from public.ib_source tablesample system (10) on conflict (id) do nothing returning id",
			arguments: "'1'",
		},
		{
			name:      "typed_function_using_column_only",
			template:  "insert into public.ib_sink select %L from public.ib_source a join lateral json_to_record(a.payload) as x(id integer) using (%I) on conflict (id) do nothing returning id",
			literal:   "insert into public.ib_sink select '1' from public.ib_source a join lateral json_to_record(a.payload) as x(id integer) using (id) on conflict (id) do nothing returning id",
			arguments: "'1', 'id'",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, target := range []string{"(id)", "(independent_id)"} {
				t.Run(target, func(t *testing.T) {
					literal := strings.Replace(row.literal, "on conflict (id)", "on conflict "+target, 1)
					template := strings.Replace(row.template, "on conflict (id)", "on conflict "+target, 1)
					want := []Statement{DML{Writes: []RelationName{sink}, Conflicts: []Conflict{{Table: sink, Target: target}}}}
					requireRoleFacts(t, "independent literal", readsAsLibpgQueryDoes(t, literal), want)
					source := "do $body$ begin execute format('" + template + "', " + row.arguments + "); end $body$"
					piece := requireQuerySemanticsTemplate(t, source, want, false)
					for _, call := range piece.Calls {
						if call.Placeholder != "" {
							t.Errorf("column-only USING identifier became an unknown call: %#v", call)
						}
					}
				})
			}
		})
	}
}

func TestQuerySemanticsTemplateWithdrawsIncompleteFacts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, template, literal string
	}{
		{"cte_returning", "with changed as (insert into public.ib_changed values (%L) returning) select 1", "with changed as (insert into public.ib_changed values ('1') returning) select 1"},
		{"cte_body", "with changed as (update public.ib_changed set id = %L returning id select 1", "with changed as (update public.ib_changed set id = '1' returning id select 1"},
		{"outer_into", "((select %L into public.))", "((select '1' into public.))"},
		{"join_condition", "insert into public.ib_sink select %L from public.ib_source a join public.ib_other b on on conflict (id) do nothing", "insert into public.ib_sink select '1' from public.ib_source a join public.ib_other b on on conflict (id) do nothing"},
		{"cte_before_incomplete_limit", "with changed as (delete from public.ib_changed where id = %L returning id) select id from changed limit", "with changed as (delete from public.ib_changed where id = '1' returning id) select id from changed limit"},
		{"overriding_kind", "insert into public.ib_sink overriding value values (%L) on conflict (id) do nothing", "insert into public.ib_sink overriding value values ('1') on conflict (id) do nothing"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := parseTree(row.literal); err == nil {
				t.Fatalf("PostgreSQL accepts the independently incomplete fixture %q", row.literal)
			}
			source := "do $body$ begin execute format('" + row.template + "', '1'); end $body$"
			for _, reader := range []struct {
				name string
				read func(string) ([]Statement, error)
			}{
				{"ReadStatements", ReadStatements},
				{"ReadStatementsAndCalls", func(sql string) ([]Statement, error) {
					statements, _, err := ReadStatementsAndCalls(sql)
					return statements, err
				}},
			} {
				statements, err := reader.read(source)
				if err != nil || len(statements) == 0 {
					t.Errorf("%s = %#v, %v; want a semantic refusal", reader.name, statements, err)
					continue
				}
				for _, statement := range statements {
					if why, fix := AnySizeRefusal(Placed{Statement: statement, InBody: true, Template: true}); why == "" || fix == "" {
						t.Errorf("%s trusts incomplete mandatory facts: %#v", reader.name, statement)
					}
				}
			}
			reading, err := ReadPieces(source)
			if err != nil || len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil || len(reading.Pieces[0].Placed) == 0 {
				t.Fatalf("ReadPieces = %#v, %v; want a semantic refusal", reading, err)
			}
			for _, placed := range reading.Pieces[0].Placed {
				if !placed.Template || !placed.InBody {
					t.Errorf("incomplete template lost its owner: %#v", placed)
				}
				if why, fix := AnySizeRefusal(placed); why == "" || fix == "" {
					t.Errorf("ReadPieces trusts incomplete mandatory facts: %#v", placed)
				}
			}
		})
	}
}
