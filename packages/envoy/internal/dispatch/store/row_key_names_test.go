package store

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// movedAlone are the cases whose Move drops the constraints and moves one row away from the rows that belong to it.
var movedAlone = []string{"task-issue-rows", "inserted-task-issue-rows", "report-acceptance-parent"}

func TestARowHoldsTheProjectOfEachItemThatItNames(t *testing.T) {
	proven := map[string]bool{}
	forEachRowSecurityKeyCase(t, func(t *testing.T, database *Store, fixture rowSecurityKeyCase) {
		search := func(when string) {
			t.Helper()
			report, err := database.SearchKeysByNames(t.Context(), 1000)
			if err != nil {
				t.Fatal(err)
			}
			for _, table := range report.Tables {
				proven[table.Table] = proven[table.Table] || table.Elsewhere != 0
				if table.Unread != "" {
					t.Errorf("%s: %s was not read: %s", when, table.Table, table.Unread)
				}
				for _, place := range table.Wrong {
					t.Errorf("%s: WRONG %s %s (%s): %d rows, %s: %s", when, table.Table, place.Place, place.Kind, place.Rows, strings.Join(place.Keys, "; ")+" lacks "+strings.Join(place.Lacks, ", "), shownRow(t, database, table.Table, place.Keys[0]))
				}
			}
		}
		search("seeded")
		if fixture.Move != nil && !slices.Contains(movedAlone, fixture.Name) {
			fixture.Move(t, database)
			search("moved")
		}
	})
	var open []string
	for _, table := range slices.Sorted(maps.Keys(proven)) {
		if !proven[table] {
			open = append(open, table)
		}
	}
	t.Logf("OPEN %d of %d tables: %s", len(open), len(proven), strings.Join(open, " "))
}

func shownRow(t *testing.T, database *Store, table, key string) string {
	t.Helper()
	catalog, err := readKeyNamesCatalog(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	columns := catalog[table].primary
	if len(columns) == 0 {
		return "no key"
	}
	var row string
	if err := database.Pool.QueryRow(t.Context(), `select to_jsonb(t)::text from public.`+quoted(table)+` t where concat_ws(' ', `+strings.Join(columns, ", ")+`) = $1`, key).Scan(&row); err != nil {
		return err.Error()
	}
	return row
}
