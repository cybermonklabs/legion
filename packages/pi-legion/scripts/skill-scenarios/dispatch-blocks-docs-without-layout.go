// This file is the skill-scenario rig's, not Dispatch's: one of the three forms of the layout glue
// through which dispatch-blocks.go renders the text an upload stores and refuses an edit's
// precondition as Dispatch does, and says whether Dispatch holds a check block's own attributes to
// a rule, the form for a commit whose docs package declares none of renderTreeWithLayout,
// adviseRemovedPreconditionBlock and refuseCICheckBlocks, whose ReplaceText renders the tree it
// stores with renderTree, whose ApplyOps answers a precondition's refusal as checkEditPrecondition
// makes it (docs/mutation.go), and whose writes hold a check block to no rule of its attributes.
// dispatch-blocks-glue.ts layoutGlue selects this form from those declarations, and
// dispatch-blocks.ts buildDispatchBlocks adds it to the docs package (`go build -overlay`);
// dispatch-blocks-docs-with-layout.go and dispatch-blocks-docs-with-searched-layout.go are the
// other forms. It holds the calls of Dispatch's own
// functions alone, and leaves out the steps such a commit does not take: the
// advice on a precondition block the document no longer holds, and the rule of a check block's
// own attributes.

package docs

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// SkillScenariosCheckBlockRule says this commit's writes hold a check block's own attributes to no
// rule: it declares no refuseCICheckBlocks.
const SkillScenariosCheckBlockRule = false

// skillScenariosReplaceRender is ReplaceText's render of the tree an upload stores: renderTree.
func skillScenariosReplaceRender(tree *pmdoc.Node) (string, error) {
	return renderTree(tree)
}

// skillScenariosPreconditionRefusal is err as it stands: this commit's ApplyOps answers the
// refusal of a precondition with no advice added to it.
func skillScenariosPreconditionRefusal(_ *batchTree, _ []model.EditOp, err error) error {
	return err
}
