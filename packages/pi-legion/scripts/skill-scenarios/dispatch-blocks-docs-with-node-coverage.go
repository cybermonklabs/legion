package docs

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func skillScenariosCoverage(start *pmdoc.Node, ops []model.EditOp, precondition model.EditPrecondition, _ SkillScenariosTokens) ([]model.EditBlockPrecondition, error) {
	return nil, requirePreconditionCoverage(start, ops, precondition)
}

func skillScenariosUnguarded(outcome EditOutcome, _ []model.EditBlockPrecondition) EditOutcome {
	return outcome
}

// SkillScenariosUnguardedBlocks answers none: this commit's edit route has no such member.
func SkillScenariosUnguardedBlocks(EditOutcome) []model.EditBlockPrecondition {
	return nil
}
