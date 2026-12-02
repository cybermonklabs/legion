package tables_test

//ci:reads .dispatch/architecture/** The record checks load the architecture notes through tables.Load.

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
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
	records := loadRecords(t).Records
	for _, table := range slices.Sorted(maps.Keys(records)) {
		record := records[table]
		if record.Lifecycle == "one-time" && strings.TrimSpace(record.Retire) == "" {
			t.Errorf("%s: one-time table needs a retire condition", table)
		}
	}
}
