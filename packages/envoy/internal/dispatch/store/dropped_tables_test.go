package store

import (
	"maps"
	"regexp"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

var droppedTable = regexp.MustCompile(`(?im)^\s*drop table (?:if exists )?(?:public\.)?(\w+)\s*;`)

func functionsNamingATable(t *testing.T, q Queryer, tables []string) []string {
	t.Helper()
	rows, err := q.Query(t.Context(), `
		select p.oid::regprocedure::text || ' names ' || gone.name
		from pg_proc p join unnest($1::text[]) gone (name) on coalesce(pg_get_function_sqlbody(p.oid), p.prosrc) ~ ('\m' || gone.name || '\M')
		where p.pronamespace = 'public'::regnamespace and to_regclass('public.' || gone.name) is null
		order by 1`, tables)
	if err != nil {
		t.Fatal(err)
	}
	naming, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return naming
}

// TestNoFunctionNamesATableThatAMigrationDropped: PostgreSQL drops a table that the text of a function names, and the next
// write that reaches the statement fails.
func TestNoFunctionNamesATableThatAMigrationDropped(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	dropped := map[string]bool{}
	for _, migration := range shippedMigrations(t) {
		if migration.Baseline != nil {
			continue
		}
		for _, table := range droppedTable.FindAllStringSubmatch(migration.SQL, -1) {
			dropped[table[1]] = true
		}
	}
	for _, table := range []string{"ask_followers", "going_events"} {
		if !dropped[table] {
			t.Errorf("no migration drops %s, so nothing looks for it", table)
		}
	}
	tables := slices.Sorted(maps.Keys(dropped))
	for _, naming := range functionsNamingATable(t, database.Pool, tables) {
		t.Errorf("the function %s, which a migration dropped", naming)
	}

	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if _, err := tx.Exec(t.Context(), `create function public.probe_follows() returns trigger language plpgsql as $$
		begin delete from public.ask_followers where ask_id = old.id; return old; end $$`); err != nil {
		t.Fatal(err)
	}
	if naming := functionsNamingATable(t, tx, tables); !slices.Equal(naming, []string{"probe_follows() names ask_followers"}) {
		t.Errorf("control: with a function that names ask_followers the test finds %q, want that one", naming)
	}
}
