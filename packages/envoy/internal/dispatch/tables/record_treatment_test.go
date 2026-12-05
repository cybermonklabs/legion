package tables_test

//ci:reads .dispatch/architecture/** The record checks load the architecture notes through tables.Load.

import (
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func TestEveryAsOfTreatmentMatchesTheAsofLists(t *testing.T) {
	records := loadRecords(t).Records
	listed := make(map[string]bool)
	for _, tc := range []struct {
		treatment string
		tables    []string
	}{
		{"shadowed", asof.ShadowedTables()},
		{"machinery", slices.Sorted(maps.Keys(asof.MachineryTables))},
		{"cut-read", slices.Sorted(maps.Keys(asof.CutReadTables))},
	} {
		t.Run(tc.treatment, func(t *testing.T) {
			for _, table := range tc.tables {
				listed[table] = true
				record, ok := records[table]
				if !ok {
					t.Errorf("%s is listed in asof but has no table record", table)
				} else if record.AsOf != tc.treatment {
					t.Errorf("%s: as_of = %q, want %q", table, record.AsOf, tc.treatment)
				}
			}
		})
	}
	t.Run("refused-under-cut", func(t *testing.T) {
		for _, table := range slices.Sorted(maps.Keys(records)) {
			if got := records[table].AsOf; !listed[table] && got != "refused-under-cut" {
				t.Errorf("%s: as_of = %q, want refused-under-cut (not listed in asof)", table, got)
			}
		}
	})
}

func TestEveryOneTimeTableNamesItsRetireCondition(t *testing.T) {
	t.Run("missing retire", func(t *testing.T) {
		records := fstest.MapFS{
			"entries.yaml": {Data: []byte("table: entries\nowner: issues\nclass: entity\nlifecycle: one-time\nas_of: refused-under-cut\n")},
		}
		owners := fstest.MapFS{"issues.yaml": {Data: []byte("owner: issues\nfunctions: []\n")}}
		_, err := tables.LoadFS(os.DirFS("../../../../.."), records, owners)
		wantError(t, err, "records/entries.yaml: one-time lifecycle needs a retire condition")
	})
	records := loadRecords(t).Records
	for _, table := range slices.Sorted(maps.Keys(records)) {
		record := records[table]
		if record.Lifecycle == "one-time" && strings.TrimSpace(record.Retire) == "" {
			t.Errorf("%s: one-time table needs a retire condition", table)
		}
	}
}
