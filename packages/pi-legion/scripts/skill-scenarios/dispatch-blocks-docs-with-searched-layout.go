package docs

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// SkillScenariosCheckBlockRule says this commit's writes hold a check block's own attributes to a
// rule (refuseCICheckBlocks), which the docs glue's form either calls or leaves out.
const SkillScenariosCheckBlockRule = true

// skillScenariosLayoutSearches are the searches of a write that runs under no spelling run, on a
// service that holds the places NewService gives one and nothing else.
var skillScenariosLayoutSearches = (&Service{places: newSpellPlaces(spellPlaceCapacity(), holdBound, time.Now)}).searchesOf(context.Background())

// skillScenariosReplaceRender is ReplaceText's render of the tree an upload stores: the markdown
// renderTreeWithLayout renders it as.
func skillScenariosReplaceRender(tree *pmdoc.Node) (string, error) {
	canonical, _, _, err := skillScenariosLayoutSearches.renderTreeWithLayout(tree)
	return canonical, err
}

// skillScenariosPreconditionRefusal is ApplyOps' refusal err of a precondition the batch's start
// does not meet, with the way back from a block start no longer holds:
// adviseRemovedPreconditionBlock.
func skillScenariosPreconditionRefusal(start *batchTree, ops []model.EditOp, err error) error {
	return adviseRemovedPreconditionBlock(start, ops, err)
}
