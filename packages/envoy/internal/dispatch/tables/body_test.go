package tables_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables/catalogstore"
)

func TestTheCatalogReaderReadsEachCapturedShape(t *testing.T) {
	builtins := []string{"pg_notify", "pg_advisory_xact_lock", "to_jsonb", "string_agg", "concat_ws", "jsonb_array_elements", "jsonb_array_elements_text", "jsonb_typeof"}
	cases := []struct {
		name                    string
		language                string
		calls, writes, notifies []string
	}{
		{"ask_search_suffix", "sql", []string{"concat_ws", "jsonb_array_elements", "jsonb_array_elements_text", "jsonb_typeof", "string_agg"}, nil, nil},
		{"delivery_change_log", "plpgsql", []string{"pg_advisory_xact_lock", "pg_notify"}, []string{"delivery_changes"}, []string{"delivery_changes"}},
		{"delivery_pull_requests_changed", "plpgsql", []string{"delivery_change_log", "to_jsonb"}, []string{"delivery_changes"}, []string{"delivery_changes"}},
		{"events_session_title", "plpgsql", nil, []string{"session_titles"}, nil},
		{"issues_open_notify", "plpgsql", []string{"pg_notify"}, nil, []string{"dispatch_issue_open_changed"}},
	}
	definitions := make([]catalogstore.Definition, 0, len(cases))
	for i, tc := range cases {
		sql := readCatalogFixture(t, "functions/"+tc.name+".sql")
		definitions = append(definitions, definition(uint32(i+1), tc.name, tc.language, string(sql)))
	}
	results := catalogstore.AnalyzeFunctions(definitions, builtins)
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			checkEffects(t, results[definitions[i].OID], tc.calls, tc.writes, tc.notifies)
		})
	}
	t.Run("dynamic execute", func(t *testing.T) {
		result := catalogstore.AnalyzeFunctions([]catalogstore.Definition{plantedDynamic(t)}, nil)[1]
		if result.Err == nil || !strings.Contains(result.Err.Error(), "unreadable body") || !strings.Contains(result.Err.Error(), "non-constant") {
			t.Fatalf("dynamic EXECUTE: %+v", result)
		}
	})
	t.Run("unresolved call", func(t *testing.T) {
		defs := []catalogstore.Definition{
			definition(1, "trigger_fn", "sql", `create function trigger_fn() returns void language sql as $$ select public.helper() $$`),
			definition(2, "helper", "sql", `create function helper() returns void language sql as $$ select not_public.pg_notify('channel', '') $$`),
		}
		result := catalogstore.AnalyzeFunctions(defs, builtins)[1]
		if result.Err == nil || !strings.Contains(result.Err.Error(), "unreadable body of helper: unresolved function not_public.pg_notify") {
			t.Fatalf("unresolved call: %+v", result)
		}
	})
	t.Run("all write statements", func(t *testing.T) {
		const sql = `create function all_writes() returns void language sql as $$
			insert into inserted values (1);
			update updated set a = 1;
			delete from deleted;
			merge into merged using src on true when matched then delete;
			truncate truncated, public.also_truncated;
			copy imported from stdin;
			copy exported to stdout;
			with change as (delete from cte returning *) select * from change;
			notify "Channel";
		$$`
		result := catalogstore.AnalyzeFunctions([]catalogstore.Definition{definition(1, "all_writes", "sql", sql)}, nil)[1]
		checkEffects(t, result, nil, []string{"also_truncated", "cte", "deleted", "imported", "inserted", "merged", "truncated", "updated"}, []string{"Channel"})
	})
	t.Run("truncate cascade is unreadable", func(t *testing.T) {
		const sql = `create function truncate_entries() returns void language sql as $$ truncate entries cascade; $$`
		result := catalogstore.AnalyzeFunctions([]catalogstore.Definition{definition(1, "truncate_entries", "sql", sql)}, nil)[1]
		wantError(t, result.Err, "unreadable body of truncate_entries: TRUNCATE CASCADE")
	})
	t.Run("SQL SELECT INTO creates a table", func(t *testing.T) {
		const sql = `create function scratch() returns void language sql as $$ select 1 into scratch; $$`
		result := catalogstore.AnalyzeFunctions([]catalogstore.Definition{definition(1, "scratch", "sql", sql)}, nil)[1]
		wantError(t, result.Err, "SELECT INTO has no rule in a stored body")
	})
	t.Run("PLpgSQL SELECT INTO assigns a variable", func(t *testing.T) {
		const sql = `create function scratch() returns int language plpgsql as $$
			declare value int;
			begin select 1 into value; return value; end $$`
		result := catalogstore.AnalyzeFunctions([]catalogstore.Definition{definition(1, "scratch", "plpgsql", sql)}, nil)[1]
		checkEffects(t, result, nil, nil, nil)
	})
	for _, tc := range []struct{ name, statement, kind string }{
		{"procedure call in a stored body", `call p()`, "CallStmt"},
		{"DDL in a stored body", `create index scratch on entries (id)`, "IndexStmt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sql := `create function scratch() returns void language plpgsql as $$ begin ` + tc.statement + `; end $$`
			result := catalogstore.AnalyzeFunctions([]catalogstore.Definition{definition(1, "scratch", "plpgsql", sql)}, nil)[1]
			wantError(t, result.Err, "statement kind "+tc.kind+" has no rule in a stored body")
		})
	}
	t.Run("embedded expressions and constant execute", func(t *testing.T) {
		const sql = `create function embedded() returns void language plpgsql as $$
		declare x int[] := array[default_value()];
		begin
			x[case when subscript_condition() then 1 else 2 end] := assigned_value();
			if (select condition()) then
				execute 'insert into embedded_writes ' || 'values ($1)' using used_value();
			end if;
		end $$`
		calls := []string{"assigned_value", "condition", "default_value", "subscript_condition", "used_value"}
		result := catalogstore.AnalyzeFunctions([]catalogstore.Definition{definition(1, "embedded", "plpgsql", sql)}, calls)[1]
		checkEffects(t, result, calls, []string{"embedded_writes"}, nil)
	})
	t.Run("recursive calls", func(t *testing.T) {
		defs := []catalogstore.Definition{
			definition(1, "outer_fn", "sql", `create function outer_fn() returns void language sql as $$ select inner_fn(); notify outside; $$`),
			definition(2, "inner_fn", "sql", `create function inner_fn() returns void language sql as $$ select outer_fn(); delete from inside; $$`),
		}
		result := catalogstore.AnalyzeFunctions(defs, nil)[1]
		checkEffects(t, result, []string{"inner_fn"}, []string{"inside"}, []string{"outside"})
		if want := []string{"inner_fn", "outer_fn"}; !slices.Equal(result.Reachable, want) {
			t.Errorf("reachable: got %v, want %v", result.Reachable, want)
		}
	})
}

func checkEffects(t *testing.T, got catalogstore.Effects, calls, writes, notifies []string) {
	t.Helper()
	if got.Err != nil {
		t.Fatal(got.Err)
	}
	for _, comparison := range []struct {
		field     string
		got, want []string
	}{
		{"calls", got.Calls, calls}, {"writes", got.Writes, writes}, {"notifies", got.Notifies, notifies},
	} {
		if !slices.Equal(comparison.got, comparison.want) {
			t.Errorf("%s: got %v, want %v", comparison.field, comparison.got, comparison.want)
		}
	}
}

func plantedDynamic(t *testing.T) catalogstore.Definition {
	t.Helper()
	sql, err := os.ReadFile("testdata/planted/dynamic_execute.sql")
	if err != nil {
		t.Fatal(err)
	}
	return definition(1, "planted_dynamic_execute", "plpgsql", string(sql))
}

func definition(oid uint32, name, language, sql string) catalogstore.Definition {
	return catalogstore.Definition{Function: catalogstore.Function{OID: oid, Name: name, Language: language}, SQL: sql}
}
