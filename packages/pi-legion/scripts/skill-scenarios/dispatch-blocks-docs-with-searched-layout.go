// This file is the skill-scenario rig's, not Dispatch's: one of the three forms of the layout glue
// through which dispatch-blocks.go renders the text an upload stores and refuses an edit's
// precondition as Dispatch does, and says whether Dispatch holds a check block's own attributes to
// a rule, the form for a commit whose docs package declares renderTreeWithLayout as a method of
// writeSearches, (w writeSearches) renderTreeWithLayout(tree *pmdoc.Node) (string,
// []pmdoc.BlockOffset, *pmdoc.Layout, error), whose spelling searches run within a place the
// document service holds, beside adviseRemovedPreconditionBlock(tree *batchTree, ops
// []model.EditOp, err error) error and refuseCICheckBlocks, the write's check of its check blocks.
// dispatch-blocks-glue.ts layoutGlue selects this form from those declarations, and
// dispatch-blocks.ts buildDispatchBlocks adds it to the docs package (`go build -overlay`);
// dispatch-blocks-docs-with-layout.go and dispatch-blocks-docs-without-layout.go are the other
// forms. It holds the calls of Dispatch's own functions alone, on a service that holds nothing
// but the places those searches take.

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
