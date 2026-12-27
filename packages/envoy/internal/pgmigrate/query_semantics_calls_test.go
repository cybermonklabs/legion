package pgmigrate

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg"
)

func requireQuerySemanticsProjectionCall(t *testing.T, sql string) {
	t.Helper()
	want := RelationName{Name: "hidden"}
	_, calls, err := ReadStatementsAndCalls(sql)
	if err != nil {
		t.Fatalf("ReadStatementsAndCalls: %v", err)
	}
	reading, err := ReadPieces(sql)
	if err != nil || len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil {
		t.Fatalf("ReadPieces = %#v, %v", reading, err)
	}
	piece := reading.Pieces[0]
	for _, row := range []struct {
		name  string
		calls []RelationName
	}{
		{"ReadStatementsAndCalls", calls},
		{"ReadPieces.Calls", piece.Calls},
		{"ReadPieces.ExecutedCalls", piece.ExecutedCalls},
	} {
		if !slices.Contains(row.calls, want) {
			t.Errorf("%s = %#v, want the possible unqualified hidden(composite-row) call", row.name, row.calls)
		}
		for _, call := range row.calls {
			if call.Name == "hidden" && call.Schema != "" {
				t.Errorf("%s treats a field receiver as a function schema: %#v", row.name, call)
			}
		}
		followed, err := FollowCalls(row.calls, func(call RelationName) []CreateFunction {
			if call == want {
				return []CreateFunction{{Name: want, Args: "ib_source", Language: "sql", Body: "insert into public.ib_sink values (1) on conflict (id) do nothing returning id"}}
			}
			return nil
		})
		if err != nil {
			t.Errorf("%s FollowCalls: %v", row.name, err)
			continue
		}
		var effects []Statement
		for _, effect := range followed {
			if effect.Function != want || effect.Template || effect.Retained {
				t.Errorf("%s followed projection = %#v, want hidden's immediate literal body", row.name, effect)
			}
			effects = append(effects, effect.Statement)
		}
		sink := RelationName{Name: "ib_sink"}
		requireRoleFacts(t, row.name+" followed effects", effects, []Statement{DML{Writes: []RelationName{sink}, Conflicts: []Conflict{{Table: sink, Target: "(id)"}}}})
	}
}

func TestQuerySemanticsFieldProjectionKeepsPossibleCalls(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, sql string }{
		{"select", "select s.hidden from public.ib_source s"},
		{"qualified_relation", "select public.ib_source.hidden from public.ib_source"},
		{"parenthesized_row", "select (s).hidden from public.ib_source s"},
		{"where", "select 1 from public.ib_source s where s.hidden > 0"},
		{"join_on", "select 1 from public.ib_source s join public.ib_other o on s.hidden = 1"},
		{"order_by", "select 1 from public.ib_source s order by s.hidden"},
		{"group_by", "select 1 from public.ib_source s group by s.hidden"},
		{"having", "select count(*) from public.ib_source s having count(s.hidden) > 0"},
		{"update_value", "update public.ib_sink set id = s.hidden from public.ib_source s"},
		{"returning", "update public.ib_source s set id = 1 returning s.hidden"},
		{"conflict_assignment", "insert into public.ib_source as s values (1) on conflict (id) do update set id = s.hidden"},
		{"nested_subquery", "select (select s.hidden from public.ib_source s)"},
		{"cte", "with source as (select s.hidden from public.ib_source s) select * from source"},
		{"cast", "select s.hidden::integer from public.ib_source s"},
		{"quoted_field", `select s."hidden" from public.ib_source s`},
		{"policy_using", "create policy ib_projection_policy on public.ib_source using (ib_source.hidden > 0)"},
		{"policy_with_check", "alter policy ib_projection_policy on public.ib_source with check (ib_source.hidden > 0)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := parseTree(row.sql); err != nil {
				t.Fatalf("PostgreSQL refuses the expression fixture: %v", err)
			}
			requireQuerySemanticsProjectionCall(t, row.sql)
		})
	}
	t.Run("trigger_when", func(t *testing.T) {
		const sql = "create trigger ib_projection_trigger before update on public.ib_source for each row when (new.hidden > 0) execute function public.ib_trigger_function()"
		if _, err := parseTree(sql); err != nil {
			t.Fatalf("PostgreSQL refuses the trigger WHEN fixture: %v", err)
		}
		want := RelationName{Name: "hidden"}
		_, calls, err := ReadStatementsAndCalls(sql)
		if err != nil {
			t.Fatalf("ReadStatementsAndCalls: %v", err)
		}
		reading, err := ReadPieces(sql)
		if err != nil || len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil {
			t.Fatalf("ReadPieces = %#v, %v", reading, err)
		}
		piece := reading.Pieces[0]
		for _, row := range []struct {
			name  string
			calls []RelationName
		}{
			{"ReadStatementsAndCalls", calls},
			{"ReadPieces.Calls", piece.Calls},
			{"ReadPieces.RetainedCalls", piece.RetainedCalls},
		} {
			if !slices.Contains(row.calls, want) {
				t.Errorf("%s = %#v, want the possible unqualified hidden(composite-row) call", row.name, row.calls)
			}
			for _, call := range row.calls {
				if call.Name == "hidden" && call.Schema != "" {
					t.Errorf("%s treats a field receiver as a function schema: %#v", row.name, call)
				}
			}
		}
		if slices.Contains(piece.ExecutedCalls, want) {
			t.Errorf("ReadPieces.ExecutedCalls = %#v, want trigger WHEN projections retained rather than executed", piece.ExecutedCalls)
		}
	})
}

func TestQuerySemanticsFieldProjectionSurvivesTemplateClauses(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, template, literal string }{
		{"select", "select s.hidden, %L from public.ib_source s", "select s.hidden, '1' from public.ib_source s"},
		{"where", "select %L from public.ib_source s where s.hidden > 0", "select '1' from public.ib_source s where s.hidden > 0"},
		{"returning", "update public.ib_source s set id = %L returning s.hidden", "update public.ib_source s set id = '1' returning s.hidden"},
		{"conflict", "insert into public.ib_source as s values (%L) on conflict (id) do update set id = s.hidden", "insert into public.ib_source as s values ('1') on conflict (id) do update set id = s.hidden"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := parseTree(row.literal); err != nil {
				t.Fatalf("PostgreSQL refuses the independent rendering: %v", err)
			}
			requireQuerySemanticsProjectionCall(t, "do $body$ begin execute format('"+row.template+"', '1'); end $body$")
		})
	}
}

func TestQuerySemanticsProvenFieldsAndColumnOnlyNamesAreNotCalls(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, sql string }{
		{"bare_column", "select hidden from public.ib_source"},
		{"insert_columns", "insert into public.ib_source (hidden) values (1)"},
		{"assignment_target", "update public.ib_source set hidden = 1"},
		{"conflict_target", "insert into public.ib_source (hidden) values (1) on conflict (hidden) do nothing"},
		{"using_column", "select 1 from public.ib_source a join public.ib_other b using (hidden)"},
		{"alias", "select 1 as hidden"},
		{"type_name", "select 1::public.hidden"},
		{"cast_type_after_as", "select cast(1 as public.hidden)"},
		{"first_from_relation", "select 1 from public.hidden"},
		{"comma_from_relation", "select 1 from public.ib_source, public.hidden"},
		{"delete_using_relation", "delete from public.ib_source using public.hidden"},
		{"index_target_relation", "create index ib_projection_control on public.hidden (id)"},
		{"qualified_declaration_type", "do $body$ declare r public.hidden; begin perform 1; end $body$"},
		{"quoted_declaration_type", `do $body$ declare r public."hidden"; begin perform 1; end $body$`},
		{"qualified_routine_parameter_type", "create function ib_projection_type(r public.hidden) returns integer language sql as $body$ select 1 $body$"},
		{"whole_row", "select s.* from public.ib_source s"},
		{"record_field", "do $body$ declare r record; n integer; begin select 1 as hidden into r; n := r.hidden; perform r.hidden; end $body$"},
		{"record_assignment_target", "do $body$ declare r record; begin select 1 as hidden into r; r.hidden := 2; end $body$"},
		{"row_field", "do $body$ declare r public.ib_source%rowtype; n integer; begin n := r.hidden; end $body$"},
		{"qualified_parameter", "create function ib_projection_parameter(hidden integer) returns integer language plpgsql as $body$ begin return ib_projection_parameter.hidden; end $body$"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := parseTree(row.sql); err != nil {
				t.Fatalf("PostgreSQL refuses the control fixture: %v", err)
			}
			_, calls, err := ReadStatementsAndCalls(row.sql)
			if err != nil {
				t.Fatal(err)
			}
			reading, err := ReadPieces(row.sql)
			if err != nil || len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil {
				t.Fatalf("ReadPieces = %#v, %v", reading, err)
			}
			for _, got := range [][]RelationName{calls, reading.Pieces[0].Calls, reading.Pieces[0].ExecutedCalls} {
				if slices.ContainsFunc(got, func(call RelationName) bool { return call.Name == "hidden" }) {
					t.Errorf("proven field or column-only name became a hidden call: %#v", got)
				}
			}
		})
	}
}

func TestQuerySemanticsProjectionUsesFunctionOnlyWithoutAColumn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	const definition = "create function public.hidden(public.ib_source) returns integer language sql as $function$ insert into public.ib_sink values (1) on conflict (id) do update set hits = ib_sink.hits + 1 returning hits $function$"
	if _, err := conn.Exec(ctx, "create table public.ib_source (id integer, hidden integer); insert into public.ib_source values (1, 41); create table public.ib_sink (id integer primary key, hits integer default 1); "+definition); err != nil {
		t.Fatal(err)
	}
	const query = "select s.hidden from public.ib_source s"
	var value, writes int
	if err := conn.QueryRow(ctx, query).Scan(&value); err != nil || value != 41 {
		t.Fatalf("real-column projection = %d, %v; want 41", value, err)
	}
	if err := conn.QueryRow(ctx, "select count(*) from public.ib_sink").Scan(&writes); err != nil || writes != 0 {
		t.Fatalf("column/function collision wrote %d rows, %v; want no function call", writes, err)
	}
	requireQuerySemanticsProjectionCall(t, query)
	if _, err := conn.Exec(ctx, "alter table public.ib_source drop column hidden"); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, query).Scan(&value); err != nil || value != 1 {
		t.Fatalf("missing-column projection = %d, %v; want hidden(row)'s first upsert", value, err)
	}
	if err := conn.QueryRow(ctx, query).Scan(&value); err != nil || value != 2 {
		t.Fatalf("missing-column projection = %d, %v; want hidden(row)'s conflict update", value, err)
	}
	if err := conn.QueryRow(ctx, "select hits from public.ib_sink where id = 1").Scan(&writes); err != nil || writes != 2 {
		t.Fatalf("hidden(row) upsert hits = %d, %v; want 2", writes, err)
	}
	requireQuerySemanticsProjectionCall(t, query)
	define := DefinedBelow([]Migration{{Version: 1, SQL: definition}}, 2)
	followed, err := FollowCalls(callsOf(t, query), define)
	if err != nil {
		t.Fatal(err)
	}
	var effects []Statement
	for _, effect := range followed {
		effects = append(effects, effect.Statement)
	}
	sink := RelationName{Name: "ib_sink"}
	requireRoleFacts(t, "catalog-backed projection witness", effects, []Statement{DML{Writes: []RelationName{sink}, Conflicts: []Conflict{{Table: sink, Target: "(id)"}}}})
	if _, err := conn.Exec(ctx, "select s.missing_field from public.ib_source s"); err == nil {
		t.Fatal("PostgreSQL accepts a missing field with no corresponding function")
	}
}
