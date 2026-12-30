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

// TestTheSearchByNamesFindsASourceThatTheClassesLeaveOut takes the issue that a reference names out of the class of refs and
// out of its stamp. The keys then are what the class asks for, so a count that reads the class finds nothing wrong.
func TestTheSearchByNamesFindsASourceThatTheClassesLeaveOut(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	require := func(when string, classes RowSecurityList, named []string) {
		t.Helper()
		if counted, err := database.misKeyedRowsUnder(t.Context(), classes, "refs"); err != nil || len(counted) != 0 {
			t.Fatalf("%s: the count by the class finds %v, %v; want nothing", when, counted, err)
		}
		report, err := database.SearchKeysByNames(t.Context(), 1000)
		if err != nil {
			t.Fatal(err)
		}
		var found []string
		for _, table := range report.Tables {
			if len(table.Wrong) != 0 {
				found = append(found, table.Table)
			}
		}
		if !slices.Equal(found, named) || report.Clean() != (len(named) == 0) {
			t.Fatalf("%s: the search by names finds %v, clean %t; want %v", when, found, report.Clean(), named)
		}
	}
	const refer = `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('issue', 'KEYCASE-1', 'issue', 'KEYCASE-2', 'mentions')`
	changeRow(t, database, refer)
	require("with the source", RowSecurityClasses, nil)

	planted := cloneRowSecurityClasses(RowSecurityClasses)
	refs := planted["refs"]
	refs.Targets = slices.DeleteFunc(slices.Clone(refs.Targets), func(edge RowSecurityParent) bool { return edge.Table == "issues" })
	planted["refs"] = refs
	stamp, err := planted.stampSQL("refs")
	if err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, stamp)
	changeRow(t, database, `delete from refs`)
	changeRow(t, database, refer)
	require("without the source", planted, []string{"refs"})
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
