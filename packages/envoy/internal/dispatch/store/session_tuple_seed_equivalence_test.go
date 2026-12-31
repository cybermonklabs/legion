package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestLargeSessionTupleSeedIsEquivalentAcrossTheFill(t *testing.T) {
	old := openTestStore(t)
	projectCreatedAt := databaseNow(t, old.Pool)
	classes := graphPropagationClasses()
	installPropagation(t, old, classes, graphRowSecurityTables...)
	prepareSessionTuplesStore(t, old, classes, &projectCreatedAt)
	copied := openTemplateCopy(t, adminDatabaseURL(t), largeSessionTupleTemplate(t, &projectCreatedAt))
	fillAt := databaseNow(t, old.Pool)
	const markFilled = `insert into key_fills(table_name, started_at, done_at) values ('graph_tuples', $1::timestamptz, $1::timestamptz)`
	changeRow(t, old, markFilled, fillAt)
	sessionTupleSeed(t, old, "crowded", 14000, 0, 0)
	changeRow(t, copied, markFilled, fillAt)

	read := func(database *Store, sql string) []string {
		t.Helper()
		rows, err := database.Pool.Query(t.Context(), sql)
		if err != nil {
			t.Fatal(err)
		}
		values, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return values
	}
	const tuples = `select to_jsonb(t)::text from public.graph_tuples t where to_kind = 'session' and to_id = 'crowded' order by 1`
	want := read(old, tuples)
	got := read(copied, tuples)
	omitted := read(copied, tuples+` limit 13999`)
	if len(want) != 14000 || len(got) != 14000 || len(omitted) != 13999 || slices.Equal(want, omitted) {
		t.Fatalf("the omitted-tuple control needs 14000 seeded rows per fixture and 13999 after omission, got %d, %d and %d", len(want), len(got), len(omitted))
	}
	const projects = `select to_jsonb(p)::text from public.projects p order by 1`
	const shiftedProjects = `select (to_jsonb(p) || jsonb_build_object('created_at', p.created_at + interval '1 microsecond'))::text from public.projects p order by 1`
	exact, shifted := read(old, projects), read(copied, shiftedProjects)
	if len(exact) != 2 || len(shifted) != 2 || slices.Equal(exact, shifted) {
		t.Fatal("the comparison must detect a changed project creation timestamp")
	}
	const inventory = `select format('%I.%I', schemaname, tablename) from pg_tables where schemaname = 'public' order by 1`
	tables := read(old, inventory)
	if len(tables) == 0 || !slices.Equal(tables, read(copied, inventory)) {
		t.Fatal("the fixture databases must have identical non-empty table inventories")
	}
	for _, table := range tables {
		query := `select to_jsonb(t)::text from ` + table + ` t order by 1`
		before, after := read(old, query), read(copied, query)
		if !slices.Equal(before, after) {
			t.Errorf("fixture rows differ for %s, counts %d and %d", table, len(before), len(after))
		}
	}
	if schemaDump(t, old.Pool.Config().ConnString()) != schemaDump(t, copied.Pool.Config().ConnString()) {
		t.Error("the copied fixture has a different schema")
	}
	t.Logf("compared schema and all rows in %d public tables, including %d graph tuples", len(tables), len(want))
}
