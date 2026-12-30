package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestCopyRulesCoverTheTargetCatalog holds the copy's refusals of the target server's schema to
// refusals.txt beside its catalog: it fails when a rule arrives for a finding the file still names,
// and when a table or column the file does not name has no rule.
func TestCopyRulesCoverTheTargetCatalog(t *testing.T) {
	t.Parallel()
	catalogs, err := filepath.Glob(filepath.Join("testdata", "fillcompat", "*", "catalog.json"))
	if err != nil || len(catalogs) == 0 {
		t.Fatalf("find target catalogs: %v, %v", catalogs, err)
	}
	for _, file := range catalogs {
		t.Run(filepath.Base(filepath.Dir(file)), func(t *testing.T) {
			t.Parallel()
			catalog, err := readServerCatalog(file, filepath.Base(filepath.Dir(file)))
			if err != nil {
				t.Fatal(err)
			}
			failures := catalog.ruleFailures(false)
			raw, err := os.ReadFile(filepath.Join(filepath.Dir(file), "refusals.txt"))
			if err != nil {
				t.Fatal(err)
			}
			want := strings.FieldsFunc(string(raw), func(r rune) bool { return r == '\n' })
			if !slices.Equal(failures, want) {
				t.Fatalf("server %s copy rule refusals changed:\ngot (%d):\n%s\nwant (%d):\n%s", catalog.ServerCommit,
					len(failures), strings.Join(failures, "\n"), len(want), strings.Join(want, "\n"))
			}
		})
	}
}

func TestCopyRulesCoverTheCurrentCatalog(t *testing.T) {
	t.Parallel()
	requireCopyRulesFitTheSchema(t, storetest.Open(t), false)
}

func TestCopyRuleInventoryNamesUnclassifiedColumns(t *testing.T) {
	t.Parallel()
	columns := []schemaColumn{
		{Table: "issues", Name: "unclassified_prose", DataType: "text", UDTName: "text"},
		{Table: "issues", Name: "unclassified_id", DataType: "uuid", UDTName: "uuid"},
		{Table: "issues", Name: "unclassified_key", DataType: "integer", UDTName: "int4"},
		{Table: "issues", Name: "unclassified_vector", DataType: "halfvec(1024)", UDTName: "halfvec"},
	}
	failures := copyRuleInventoryFailures([]string{"issues", "unclassified_table"}, map[string][]schemaColumn{"issues": columns}, nil, false)
	for _, want := range []string{"unclassified_prose", "unclassified_id", "unclassified_key", "unclassified_vector", `table "unclassified_table" has no copy rule`} {
		if !strings.Contains(strings.Join(failures, "\n"), want) {
			t.Errorf("inventory failures %v do not name %s", failures, want)
		}
	}
}

// TestCopyRuleInventoryHoldsAnOrderBoundaryToItsType gives the inventory the column that a rule names
// as an order boundary (EventBoundaryCols) in each type a server could hold it. The multiply maps a
// bigint alone. A schema without the column fails only where it is the newest, since an earlier
// server has none.
func TestCopyRuleInventoryHoldsAnOrderBoundaryToItsType(t *testing.T) {
	t.Parallel()
	const table, column = "workflow_run_launches", "team_lifecycle_event_id"
	for _, c := range []struct {
		name, dataType, udt string
		newest              bool
		want                string
	}{
		{"a bigint", "bigint", "int8", true, ""},
		{"an integer", "integer", "int4", false, `EventBoundaryCols column "team_lifecycle_event_id" is integer`},
		{"a text", "text", "text", false, `EventBoundaryCols column "team_lifecycle_event_id" is text`},
		{"no column, on an earlier server", "", "", false, ""},
		{"no column, on the newest", "", "", true, `EventBoundaryCols names unknown column "team_lifecycle_event_id"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			columns := []schemaColumn{{Table: table, Name: "issue_key", DataType: "text", UDTName: "text"}}
			if c.dataType != "" {
				columns = append(columns, schemaColumn{Table: table, Name: column, DataType: c.dataType, UDTName: c.udt})
			}
			failures := slices.DeleteFunc(copyRuleInventoryFailures([]string{table}, map[string][]schemaColumn{table: columns}, nil, c.newest),
				func(failure string) bool { return !strings.Contains(failure, column) })
			if c.want == "" && len(failures) == 0 {
				return
			}
			if c.want == "" || len(failures) != 1 || !strings.Contains(failures[0], c.want) {
				t.Errorf("the inventory's failures of the boundary are %q, want one that says %q, or none where that is empty", failures, c.want)
			}
		})
	}
}
