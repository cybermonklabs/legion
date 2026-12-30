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
