package graphstore

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/graphstoretest"
)

func TestGraphstoretestBaseAttributesAreTheStoresOwn(t *testing.T) {
	if copied := graphstoretest.BaseAttributes(); !slices.Equal(copied, baseAttributes[:]) {
		t.Errorf("graphstoretest.BaseAttributes is %q and the base attributes IsBaseAttribute reads are %q: change the copy with the set", copied, baseAttributes)
	}
}

func TestGraphstoretestNodeStatesAreTheStoresOwn(t *testing.T) {
	if copied := graphstoretest.NodeStates(); !slices.Equal(copied, nodeStates[:]) {
		t.Errorf("graphstoretest.NodeStates is %q and the states the store takes are %q: change the copy with the set", copied, nodeStates)
	}
}

func TestBaseAttributesStandInMarkOrder(t *testing.T) {
	for _, row := range []struct {
		attribute string
		mark      int
	}{
		{AttributeVisibility, markVisibility},
		{AttributeState, markState},
		{AttributeProject, markProject},
		{AttributeParties, markParties},
	} {
		place := slices.Index(baseAttributes[:], row.attribute)
		if place < 0 {
			t.Errorf("baseAttributes is %q, which holds no %s", baseAttributes, row.attribute)
			continue
		}
		if bit := 1 << place; bit != row.mark {
			t.Errorf("%s stands at place %d of baseAttributes %q, so its skip bit is %d, want its mark %d", row.attribute, place, baseAttributes, bit, row.mark)
		}
	}
}
