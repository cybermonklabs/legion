// This file is the skill-scenario rig's, not Dispatch's: one of the three forms of the layout glue
// through which dispatch-blocks.go renders the text an upload stores and refuses an edit's
// precondition as Dispatch does, and says whether Dispatch holds a check block's own attributes to
// a rule, the form for a commit whose docs package declares
// renderTreeWithLayout(tree *pmdoc.Node) (string, []pmdoc.BlockOffset, *pmdoc.Layout, error),
// adviseRemovedPreconditionBlock(tree *batchTree, ops []model.EditOp, err error) error and
// refuseCICheckBlocks, the write's check of its check blocks. dispatch-blocks-glue.ts layoutGlue
// selects this form from those declarations, and dispatch-blocks.ts buildDispatchBlocks adds it
// to the docs package (`go build -overlay`); dispatch-blocks-docs-with-rendered-layout.go, for the
// renderTreeWithLayout that answers a renderedTree, and dispatch-blocks-docs-without-layout.go are
// the other forms. It holds the calls of Dispatch's own functions alone.

package docs

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// SkillScenariosCheckBlockRule says this commit's writes hold a check block's own attributes to a
// rule (refuseCICheckBlocks), which the docs glue's form either calls or leaves out.
const SkillScenariosCheckBlockRule = true

// skillScenariosReplaceRender is ReplaceText's render of the tree an upload stores: the markdown
// renderTreeWithLayout renders it as.
func skillScenariosReplaceRender(tree *pmdoc.Node) (string, error) {
	canonical, _, _, err := renderTreeWithLayout(tree)
	return canonical, err
}

// skillScenariosPreconditionRefusal is ApplyOps' refusal err of a precondition the batch's start
// does not meet, with the way back from a block start no longer holds:
// adviseRemovedPreconditionBlock.
func skillScenariosPreconditionRefusal(start *batchTree, ops []model.EditOp, err error) error {
	return adviseRemovedPreconditionBlock(start, ops, err)
}
