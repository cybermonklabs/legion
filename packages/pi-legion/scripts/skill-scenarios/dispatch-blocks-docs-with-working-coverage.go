package docs

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

func skillScenariosBatch(start *batchTree, ops []model.EditOp) (editBatch, error) {
	return applyBatch(start, ops, nil, "", notInTransaction)
}

func skillScenariosCoverage(start *batchTree, ops []model.EditOp, precondition model.EditPrecondition, tokens SkillScenariosTokens) ([]model.EditBlockPrecondition, error) {
	unguarded, err := requirePreconditionCoverage(start, ops, precondition, tokens.Document, notInTransaction)
	if failed, ok := err.(*ErrPreconditionFailed); ok {
		skillScenariosCoverageTokens(failed.Unguarded, tokens)
	}
	skillScenariosCoverageTokens(unguarded, tokens)
	return unguarded, err
}

func skillScenariosCoverageTokens(blocks []model.EditBlockPrecondition, tokens SkillScenariosTokens) {
	for index := range blocks {
		blocks[index].Token = tokens.Blocks[blocks[index].ID]
	}
}

func skillScenariosUnguarded(outcome EditOutcome, unguarded []model.EditBlockPrecondition) EditOutcome {
	outcome.UnguardedBlocks = unguarded
	return outcome
}

func SkillScenariosUnguardedBlocks(outcome EditOutcome) []model.EditBlockPrecondition {
	return outcome.UnguardedBlocks
}
