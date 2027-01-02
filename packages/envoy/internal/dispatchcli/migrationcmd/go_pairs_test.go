package migrationcmd

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
)

func leafHasRow(rows []clikit.MigrationRow, command, leaf string) bool {
	return slices.ContainsFunc(rows, func(row clikit.MigrationRow) bool {
		if row.Class == clikit.MigrationUnchanged {
			return strings.HasPrefix(row.Old+" ", "dispatch "+leaf+" ")
		}
		return row.Old == "dispatch "+command && slices.ContainsFunc(row.New, func(form string) bool {
			return strings.HasPrefix(form+" ", "dispatch "+leaf+" ")
		})
	})
}

// TestGoPairsAreTheKeptPairs: the spec's 36 text pairs of the Go dispatch are the 35 pairs that the
// TypeScript keeps, one to one, and issue close's --reason-file, and each Go leaf of a pair is a
// form that the row of its TypeScript command names, or the unchanged form itself. This is the
// manifest of spec check c-stdin, which runs its reads on the built binary.
func TestGoPairsAreTheKeptPairs(t *testing.T) {
	var goPairs, tsPairs []string
	rows := MigrationRows()
	for _, pair := range specGoPairs {
		if pair[1] != pair[0]+"-file" {
			t.Errorf("%s: twin %s", pair[0], pair[1])
		}
		if pair[2] == "request-close" {
			continue
		}
		goPairs = append(goPairs, pair[2]+" "+pair[0])
		for _, leaf := range strings.Split(pair[3], ", ") {
			if !leafHasRow(rows, pair[2], leaf) {
				t.Errorf("%s %s: no row of dispatch %s names %s", pair[2], pair[0], pair[2], leaf)
			}
		}
	}
	for _, pair := range specTypeScriptPairs {
		for _, flag := range flagsOf(pair[1]) {
			tsPairs = append(tsPairs, strings.Trim(pair[0], "`")+" "+flag)
		}
	}
	slices.Sort(goPairs)
	slices.Sort(tsPairs)
	if len(specGoPairs) != 36 || !slices.Equal(goPairs, tsPairs) {
		t.Fatalf("%d Go pairs; without issue close %v\nkept TypeScript pairs %v", len(specGoPairs), goPairs, tsPairs)
	}
}
