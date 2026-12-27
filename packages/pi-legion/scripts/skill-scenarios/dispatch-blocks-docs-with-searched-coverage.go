package docs

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var skillScenariosCoverageSearches = (&Service{places: newSpellPlaces(spellPlaceCapacity(), holdBound, time.Now)}).searchesOf(context.Background())

func skillScenariosCoverage(start *batchTree, ops []model.EditOp, precondition model.EditPrecondition, tokens SkillScenariosTokens) ([]model.EditBlockPrecondition, error) {
	unguarded, err := requirePreconditionCoverage(skillScenariosCoverageSearches, start, ops, precondition, tokens.Document)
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

// SkillScenariosUnguardedBlocks is what the edit route renders as unguarded_blocks, omitted where
// empty.
func SkillScenariosUnguardedBlocks(outcome EditOutcome) []model.EditBlockPrecondition {
	return outcome.UnguardedBlocks
}
