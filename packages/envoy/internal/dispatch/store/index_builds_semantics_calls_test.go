package store

import "testing"

const fieldNotationCallees = `create table public.ib_src (x integer, y integer);
insert into public.ib_src values (1, 2);
create table public.ib_col (x integer, y integer, ib_hidden integer);
insert into public.ib_col values (1, 2, 5);
create function public.ib_hidden(r public.ib_src) returns integer language plpgsql as $f$ begin
	insert into public.ib_t (a, b) values (r.x, r.y) on conflict (a, b) do nothing;
	return r.x;
end $f$;
create function public.ib_hidden(r public.ib_col) returns integer language plpgsql as $f$ begin
	insert into public.ib_t (a, b) values (r.x, r.y) on conflict (a, b) do nothing;
	return r.x;
end $f$`

func checkFieldNotationCall(t *testing.T, sql string, key catalogTargetKey, called bool) {
	t.Helper()
	files := []string{catalogTargetBase(key.tables, "ib_t", fieldNotationCallees), ibBuild, sql}
	database, refusals := catalogCallWitness(t, files, nil)
	var want []wantRefusal
	if key.reliance {
		want = []wantRefusal{atLine(3, 1, ibIndex)}
	}
	checkRefusals(t, refusals, len(files), want, saysArbiter)
	checkCatalogTargetBindings(t, database, "ib_t", key.held)
	rows := catalogTargetRows{}
	if called {
		rows = catalogTargetRows{targetRows: 1, targetSum: 3}
	}
	checkCatalogTargetRows(t, database, rows)
	checkWithoutOrdinaryIndex(t, database, sql, key.reliance && called)
	checkCatalogTargetRows(t, database, rows)
}

func TestAddedMigrationsFieldNotationReceiversCallTheMarkedKeyUpsert(t *testing.T) {
	t.Parallel()
	for _, statement := range []struct{ name, sql string }{
		{name: "alias_receiver", sql: "select s.ib_hidden from public.ib_src s"},
		{name: "parenthesized_receiver", sql: "select (s).ib_hidden from public.ib_src s"},
		{name: "relation_name_receiver", sql: "select ib_src.ib_hidden from public.ib_src"},
		{name: "schema_qualified_relation_receiver", sql: "select public.ib_src.ib_hidden from public.ib_src"},
		{name: "receiver_alias_spelled_public", sql: "select public.ib_hidden from public.ib_src as public"},
	} {
		for _, key := range catalogTargetKeys {
			t.Run(statement.name+"/"+key.name, func(t *testing.T) {
				checkFieldNotationCall(t, statement.sql, key, true)
			})
		}
	}
}

func TestAddedMigrationsFieldNotationCallSitesAndRealColumns(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sql string
		called    bool
	}{
		{name: "where_clause_receiver", sql: "select 1 from public.ib_src s where s.ib_hidden is not null", called: true},
		{name: "plpgsql_perform_receiver", sql: "do $$ begin perform s.ib_hidden from public.ib_src s; end $$", called: true},
		{name: "real_column_named_like_the_function", sql: "select c.ib_hidden from public.ib_col c"},
	} {
		for _, key := range catalogTargetKeys {
			t.Run(row.name+"/"+key.name, func(t *testing.T) {
				checkFieldNotationCall(t, row.sql, key, row.called)
			})
		}
	}
}
