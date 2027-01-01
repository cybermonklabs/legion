//go:build testhooks

package pmdoc

import (
	"fmt"
	"strings"
	"testing"
)

func TestTheStandInOracleRequiresDroppedValueAndForcedPlaces(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, live, upload, at string
		droppedValue           bool
	}{
		{"a written-unique paragraph whose unwritten value is dropped", "Unique paragraph.\n\nSame.\n\nSame.\n", "Unique paragraph.\n\nSame.\n\nOther.\n", "0", true},
		{"a forced item inside a changed list", "- Unique first.\n- Unique second.\n- Same.\n", "- Unique first.\n- Unique second.\n- Other.\n", "0/0/0", false},
	} {
		for _, budget := range []int{alignBudget, 0} {
			t.Run(fmt.Sprintf("%s at %d", row.name, budget), func(t *testing.T) {
				t.Parallel()
				live, err := Parse(row.live)
				if err != nil {
					t.Fatal(err)
				}
				EnsureBlockIDs(live)
				if row.droppedValue {
					live.Children[0].Attrs.carried = carriedAttrs{"outside": "a browser value"}
				}
				next, err := parseUnstamped(row.upload, NewWriteBudget())
				if err != nil {
					t.Fatal(err)
				}
				aligned, err := carryBlockIDsWithin(next, live, writtenBlockIDs(next), budget)
				if err != nil {
					t.Fatal(err)
				}
				EnsureBlockIDs(next)
				if row.droppedValue && next.Children[0].ID() == live.Children[0].ID() {
					t.Fatal("the upload kept the id of the paragraph whose value it dropped")
				}
				stands, err := aligned.In(live, next)
				if err != nil {
					t.Fatal(err)
				}
				paths := alignStandPaths(live, next, stands)
				if paths[row.at] != row.at {
					t.Fatalf("the required block %s has stand-in %q", row.at, paths[row.at])
				}
				asked := func(string, string) bool { return true }
				exempt := func(string) bool { return budget == 0 }
				failure, fits := oracleStands(row.live, row.upload, paths, asked, exempt)
				if !fits || failure != "" {
					t.Fatalf("the complete places are refused: fits=%t failure=%s", fits, failure)
				}
				delete(paths, row.at)
				failure, fits = oracleStands(row.live, row.upload, paths, asked, exempt)
				if !fits || !strings.Contains(failure, "live "+row.at+" keeps its id") {
					t.Fatalf("the oracle did not identify the missing required place %s: fits=%t failure=%s", row.at, fits, failure)
				}
			})
		}
	}
}
