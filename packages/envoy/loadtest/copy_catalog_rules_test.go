package main

import (
	"encoding/json"
	"maps"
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
	raw, err := os.ReadFile(filepath.Join("testdata", "fillcompat", "f860341", "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	var catalog struct {
		ServerCommit string `json:"server_commit"`
		Tables       map[string]struct {
			Parent string `json:"parent"`
		} `json:"tables"`
		Columns map[string]struct {
			Type      string `json:"type"`
			Generated string `json:"generated"`
		} `json:"columns"`
	}
	if err := json.Unmarshal(raw, &catalog); err != nil {
		t.Fatal(err)
	}
	if catalog.ServerCommit != "f860341665d982f7cabc517f5904162d4977b4d6" || len(catalog.Tables) == 0 || len(catalog.Columns) == 0 {
		t.Fatalf("target catalog is incomplete or names another server: %s, %d tables, %d columns", catalog.ServerCommit, len(catalog.Tables), len(catalog.Columns))
	}
	cols := map[string][]schemaColumn{}
	for _, key := range slices.Sorted(maps.Keys(catalog.Columns)) {
		column := catalog.Columns[key]
		table, name, ok := strings.Cut(key, ".")
		if !ok || table == "" || name == "" {
			t.Fatalf("invalid catalog column %q", key)
		}
		udt := column.Type
		array := strings.HasSuffix(udt, "[]")
		udt = strings.TrimSuffix(udt, "[]")
		udt, _, _ = strings.Cut(udt, "(")
		if array {
			udt = "_" + udt
		}
		cols[table] = append(cols[table], schemaColumn{Table: table, Name: name, DataType: column.Type, UDTName: udt, Generated: column.Generated != ""})
	}
	parents := map[string]string{}
	for name, table := range catalog.Tables {
		parents[name] = table.Parent
	}
	failures := copyRuleInventoryFailures(slices.Sorted(maps.Keys(catalog.Tables)), cols, parents, false)
	raw, err = os.ReadFile(filepath.Join("testdata", "fillcompat", "f860341", "refusals.txt"))
	if err != nil {
		t.Fatal(err)
	}
	want := strings.FieldsFunc(string(raw), func(r rune) bool { return r == '\n' })
	if !slices.Equal(failures, want) {
		t.Fatalf("server %s copy rule refusals changed:\ngot (%d):\n%s\nwant (%d):\n%s", catalog.ServerCommit,
			len(failures), strings.Join(failures, "\n"), len(want), strings.Join(want, "\n"))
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
