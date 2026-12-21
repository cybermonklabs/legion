// This file is the skill-scenario rig's, not Dispatch's: one of the four forms of the coverage glue
// through which dispatch-blocks-docs.go's skillScenariosEdit holds an edit's block guard to the
// blocks its batch requires, as ApplyOps holds it, the form for a commit whose docs package
// declares requirePreconditionCoverage(tree *batchTree, ops []model.EditOp, precondition
// model.EditPrecondition, before string) error and an EditOutcome that holds no UnguardedBlocks:
// such a commit refuses a guard that leaves out a block the batch requires, and its edit answers
// no block the guard left unnamed. dispatch-blocks-glue.ts coverageGlue selects this form from
// those declarations, and dispatch-blocks.ts buildDispatchBlocks adds it to the docs package
// (`go build -overlay`); dispatch-blocks-docs-with-unguarded-blocks.go,
// dispatch-blocks-docs-with-searched-coverage.go and dispatch-blocks-docs-with-node-coverage.go
// are the other forms. It holds the call of Dispatch's
// own function alone, and leaves out the blocks such a commit neither reads nor answers.

package docs

import "github.com/sjawhar/envoy/internal/dispatch/model"

// skillScenariosCoverage is requirePreconditionCoverage's refusal of precondition, the block guard
// of ops over start, and no unguarded blocks: this commit answers none. Its before argument
// affects no answer, so the batch still encodes its own token.
func skillScenariosCoverage(start *batchTree, ops []model.EditOp, precondition model.EditPrecondition, _ SkillScenariosTokens) ([]model.EditBlockPrecondition, error) {
	return nil, requirePreconditionCoverage(start, ops, precondition, "")
}

// skillScenariosUnguarded is outcome as finishBatch gave it: this commit's EditOutcome holds no
// UnguardedBlocks.
func skillScenariosUnguarded(outcome EditOutcome, _ []model.EditBlockPrecondition) EditOutcome {
	return outcome
}

// SkillScenariosUnguardedBlocks answers none: this commit's edit route has no such member.
func SkillScenariosUnguardedBlocks(EditOutcome) []model.EditBlockPrecondition {
	return nil
}
