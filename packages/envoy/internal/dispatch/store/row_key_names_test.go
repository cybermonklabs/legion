package store

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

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
					t.Errorf("%s: WRONG %s %s (%s): %d rows, %s", when, table.Table, place.Place, place.Kind, place.Rows, strings.Join(place.Keys, "; "))
				}
			}
		}
		search("seeded")
		if fixture.Move != nil {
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
