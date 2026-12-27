package docs

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var skillScenariosSearches = (&Service{places: newSpellPlaces(spellPlaceCapacity(), holdBound, time.Now)}).searchesOf(context.Background())

func skillScenariosRenderTree(tree *pmdoc.Node) (string, error) {
	return skillScenariosSearches.renderTree(tree)
}

func skillScenariosParseWrittenReplacing(live *pmdoc.Node, markdown string) (*pmdoc.Node, error) {
	target, _, err := skillScenariosSearches.parseWrittenReplacing(live, markdown)
	return target, err
}

func skillScenariosStampAskBlockIDs(tree *pmdoc.Node) {
	stampAskBlockIDs(skillScenariosSearches, tree)
}

func skillScenariosApplyBatch(start *batchTree, ops []model.EditOp) (editBatch, error) {
	return applyBatch(skillScenariosSearches, start, ops, nil, "")
}
