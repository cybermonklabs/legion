package docs

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// skillScenariosSearches are the searches of a write that runs under no spelling run.
var skillScenariosSearches = (&Service{places: newSpellPlaces(spellPlaceCapacity(), holdBound, time.Now)}).searchesOf(context.Background())

// skillScenariosRenderTree is tree's markdown (writeSearches.renderTree).
func skillScenariosRenderTree(tree *pmdoc.Node) (string, error) {
	return skillScenariosSearches.renderTree(tree)
}

// skillScenariosParseWrittenReplacing is markdown parsed as an upload over live parses it
// (writeSearches.parseWrittenReplacing).
func skillScenariosParseWrittenReplacing(live *pmdoc.Node, markdown string) (*pmdoc.Node, error) {
	target, _, err := skillScenariosSearches.parseWrittenReplacing(live, markdown)
	return target, err
}

// skillScenariosStampAskBlockIDs gives each ask block of tree that carries no id one
// (stampAskBlockIDs).
func skillScenariosStampAskBlockIDs(tree *pmdoc.Node) {
	stampAskBlockIDs(skillScenariosSearches, tree)
}

// skillScenariosApplyBatch is ops applied to start with no operation validator and no rendering
// before (applyBatch).
func skillScenariosApplyBatch(start *batchTree, ops []model.EditOp) (editBatch, error) {
	return applyBatch(skillScenariosSearches, start, ops, nil, "")
}
