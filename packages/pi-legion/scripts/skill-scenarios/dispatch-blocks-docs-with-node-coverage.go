package docs

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func skillScenariosCoverage(start *pmdoc.Node, ops []model.EditOp, precondition model.EditPrecondition, _ SkillScenariosTokens) ([]model.EditBlockPrecondition, error) {
	return nil, requirePreconditionCoverage(start, ops, precondition)
}

func skillScenariosUnguarded(outcome EditOutcome, _ []model.EditBlockPrecondition) EditOutcome {
	return outcome
}

func SkillScenariosUnguardedBlocks(EditOutcome) []model.EditBlockPrecondition {
	return nil
}
