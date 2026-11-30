package refs

import (
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
)

func TestRefstestBacklinkKindsAreTheArmTablesKinds(t *testing.T) {
	t.Parallel()
	if copied, declared := refstest.BacklinkKinds(), slices.Sorted(maps.Keys(backlinkArms)); !slices.Equal(copied, declared) {
		t.Errorf("refstest.BacklinkKinds is %q and backlinkArms declares %q: change the copy with the table", copied, declared)
	}
}
