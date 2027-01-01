//go:build testhooks

package store

import (
	"maps"
	"regexp"
	"slices"
	"testing"
)

var tableReadByStamp = regexp.MustCompile(`(?:from|join) public\.(\w+)`)

// TestAStepPutAsideHoldsEachTableWhoseStampReadsIt: such a stamp gives a row no keys while the table that it reads has none.
func TestAStepPutAsideHoldsEachTableWhoseStampReadsIt(t *testing.T) {
	t.Parallel()
	read := 0
	for _, fill := range rowSecurityKeyFills() {
		if !fill.walksItsTable() || len(RowSecurityClasses[fill.table].CustomKeyColumns) != 0 {
			continue
		}
		stamp, err := RowSecurityClasses.stampSQL(fill.table)
		if err != nil {
			t.Fatalf("the stamp of %s: %v", fill.table, err)
		}
		sources := map[string]bool{}
		for _, found := range tableReadByStamp.FindAllStringSubmatch(stamp, -1) {
			if source := found[1]; source != fill.table && RowSecurityClasses[source].installed() {
				sources[source] = true
			}
		}
		for _, source := range slices.Sorted(maps.Keys(sources)) {
			read++
			held := map[string]bool{source: true}
			if RowSecurityClasses.holdDependents(held); !held[fill.table] {
				t.Errorf("%s is filled although the step of %s, which its stamp reads, was put aside", fill.table, source)
			}
		}
	}
	if read == 0 {
		t.Error("no stamp reads another table, so nothing was asked")
	}
}
