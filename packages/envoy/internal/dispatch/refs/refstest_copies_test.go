package refs

import (
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
)

// TestRefstestBacklinkKindsAreTheArmTablesKinds holds refstest's copy of the node kinds
// BacklinkCounts answers for to the keys of backlinkArms, sorted, so a kind the table gains or
// loses is gained or lost by the list the tests outside this package count.
func TestRefstestBacklinkKindsAreTheArmTablesKinds(t *testing.T) {
	t.Parallel()
	if copied, declared := refstest.BacklinkKinds(), slices.Sorted(maps.Keys(backlinkArms)); !slices.Equal(copied, declared) {
		t.Errorf("refstest.BacklinkKinds is %q and backlinkArms declares %q: change the copy with the table", copied, declared)
	}
}

// TestTheOracleIsTheBaseStatement holds refstest's copy of the base's statement, the oracle the
// count kept in the background is held to, to the statement this build counts an issue with: the
// worker counts with the base's statement, so a change of backlinkCountSQL's issue statement, or a
// base moved under the branch, fails here, and the oracle and the stored counts are read again.
func TestTheOracleIsTheBaseStatement(t *testing.T) {
	t.Parallel()
	statement, ok := backlinkCountSQL("issue", nil, true)
	if !ok {
		t.Fatal("backlinkCountSQL answers no statement for an issue's own count")
	}
	if oracle := refstest.Base63ade0deBacklinkCountSQL(); statement != oracle {
		t.Errorf("the issue's count is not the base's statement:\nthis build's: %s\nthe base's: %s", statement, oracle)
	}
}
