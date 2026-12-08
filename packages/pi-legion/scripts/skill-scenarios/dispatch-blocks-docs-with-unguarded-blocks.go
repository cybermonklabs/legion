// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the coverage glue
// through which dispatch-blocks-docs.go's skillScenariosEdit holds an edit's block guard to the
// blocks its batch requires, as ApplyOps holds it, the form for a commit whose docs package
// declares requirePreconditionCoverage(tree *batchTree, ops []model.EditOp, precondition
// model.EditPrecondition, before string) (unguarded []model.EditBlockPrecondition, err error) and
// an EditOutcome that holds `UnguardedBlocks []model.EditBlockPrecondition`: such a commit refuses
// a guard that leaves out a block the batch requires or removes, and its ApplyOps puts on the
// edit's outcome each typed block a replace rewrote in place that the guard did not name.
// dispatch-blocks-glue.ts coverageGlue selects this form from those declarations, and
// dispatch-blocks.ts buildDispatchBlocks adds it to the docs package (`go build -overlay`);
// dispatch-blocks-docs-without-unguarded-blocks.go is the other form. It holds the call of
// Dispatch's own function alone.

package docs

import "github.com/sjawhar/envoy/internal/dispatch/model"

// skillScenariosCoverage is requirePreconditionCoverage's refusal of precondition, the block guard
// of ops over start, or the blocks it answers the guard left unnamed, each with the token it
// carried before the edit. It passes "" for the token of start's tree, which the batch then
// encodes itself, as skillScenariosEdit's applyBatch does.
func skillScenariosCoverage(start *batchTree, ops []model.EditOp, precondition model.EditPrecondition) ([]model.EditBlockPrecondition, error) {
	return requirePreconditionCoverage(start, ops, precondition, "")
}

// skillScenariosUnguarded is outcome with unguarded, what skillScenariosCoverage answered, as its
// UnguardedBlocks, as ApplyOps puts them on the outcome finishBatch gives.
func skillScenariosUnguarded(outcome EditOutcome, unguarded []model.EditBlockPrecondition) EditOutcome {
	outcome.UnguardedBlocks = unguarded
	return outcome
}
