//go:build testhooks

package store

import (
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// storedForKeysAlone are columns that a table has for its row rule and for nothing else.
var storedForKeysAlone = []string{"target_project_keys", "copied_project_keys", "parties", "writer_recorded"}

// TestATableWithStoredKeysHasEachColumnOfItsRule: some tables have their columns before their rule is installed, so no
// migration shows when a change of the registry gives one of them a key that it has no column for. The rule that comes later
// would then stop each write. A table that stores the projects of what it is about, and no project of its own, is not asked:
// the registry gives those tables both.
func TestATableWithStoredKeysHasEachColumnOfItsRule(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	asked := 0
	lacking := func(q pgx.Tx) map[string][]string {
		t.Helper()
		held := map[string][]string{}
		var name string
		var columns []string
		rows, err := q.Query(t.Context(), `select c.relname::text, array_agg(a.attname::text) from pg_class c
			join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
			where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') group by c.relname`)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pgx.ForEachRow(rows, []any{&name, &columns}, func() error {
			held[name] = columns
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		missing := map[string][]string{}
		for _, name := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
			forKeysAlone := slices.ContainsFunc(held[name], func(column string) bool { return slices.Contains(storedForKeysAlone, column) })
			if !forKeysAlone || !slices.Contains(held[name], RowSecurityClasses[name].KeyColumn()) {
				continue
			}
			asked++
			for _, column := range rowSecurityStoredColumns(RowSecurityClasses, name) {
				if !slices.Contains(held[name], column.Name) {
					missing[name] = append(missing[name], column.Name)
				}
			}
		}
		return missing
	}
	if err := rolledBack(t, database.Pool, func(tx pgx.Tx) error {
		for name, columns := range lacking(tx) {
			t.Errorf("%s has stored keys, and its rule also stores %q, for which it has no column", name, columns)
		}
		if asked < 50 {
			t.Errorf("%d tables were asked, want the tables that store a project of their own", asked)
		}
		if _, err := tx.Exec(t.Context(), `alter table message_block_refs drop column owner cascade`); err != nil {
			return err
		}
		if got := lacking(tx)["message_block_refs"]; !slices.Equal(got, []string{"owner"}) {
			t.Errorf("control: without its column owner message_block_refs lacks %q, want owner", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
