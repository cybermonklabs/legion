package refs

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A derived index names, for its pass's mention scan, the top-level block holding each block the
// version changed and each block holding a link the index holds, once each and in document order.
// It answers false where its rows do not account for every mention: a whole read, a version
// holding a block that is no node of the index, and a target of the document's own edges that no
// indexed link names.
func TestScannedBlocksReadsTheTopLevelBlocksOfTheChangedAndLinkedBlocks(t *testing.T) {
	t.Parallel()
	blocks := []model.ArtifactBlock{
		{ID: "a", From: 0, To: 10},
		{ID: "b", From: 12, To: 40},
		{ID: "b1", From: 14, To: 20},
		{ID: "b2", From: 22, To: 30},
		{ID: "c", From: 42, To: 50},
		{ID: "d", From: 52, To: 60},
		{ID: "e", From: 62, To: 70},
	}
	cited := Target{Kind: "issue", ID: "CORE-1"}
	derived := func(nodes bool) BlockIndex {
		return BlockIndex{
			derived: &derivation{nodes: nodes, blocks: map[string]struct{}{"b1": {}, "b2": {}, "e": {}}},
			links:   []indexedLink{{blockPair: blockPair{blockID: "c", kind: "cites", target: cited}}},
		}
	}
	scan, ok := derived(true).ScannedBlocks(blocks, []Target{cited})
	if want := []int{1, 4, 6}; !ok || !slices.Equal(scan, want) {
		t.Errorf("ScannedBlocks = %v, %t; want %v, true: b (holding the changed b1 and b2) once, c (holding a link) and the changed e", scan, ok, want)
	}
	refused := []struct {
		name  string
		index BlockIndex
		held  []Target
	}{
		{"a whole read", BlockIndex{links: derived(true).links}, []Target{cited}},
		{"a block that is no node of the index", derived(false), []Target{cited}},
		{"a held target no indexed link names", derived(true), []Target{cited, {Kind: "issue", ID: "CORE-2"}}},
	}
	for _, row := range refused {
		if scan, ok := row.index.ScannedBlocks(blocks, row.held); ok || scan != nil {
			t.Errorf("%s: ScannedBlocks = %v, %t; want nothing and false", row.name, scan, ok)
		}
	}
}
