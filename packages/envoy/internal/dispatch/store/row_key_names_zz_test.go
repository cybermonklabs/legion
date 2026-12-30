package store

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestZZKeyNamesColumns(t *testing.T) {
	database := openTestStore(t)
	catalog, err := readKeyNamesCatalog(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range slices.Sorted(maps.Keys(catalog)) {
		table := catalog[name]
		var columns []string
		for index, column := range table.columns {
			if kind := table.types[index]; (strings.Contains(kind, "text") || strings.Contains(kind, "json") || strings.Contains(kind, "uuid")) && !slices.Contains(table.keys, column) {
				columns = append(columns, column+":"+kind)
			}
		}
		if table.keyed() {
			t.Logf("COLUMNS %s (%s) %s", name, strings.Join(table.primary, " "), strings.Join(columns, " "))
		} else {
			t.Logf("UNKEYED %s %s", name, RowSecurityClasses[name].Class)
		}
	}
}
