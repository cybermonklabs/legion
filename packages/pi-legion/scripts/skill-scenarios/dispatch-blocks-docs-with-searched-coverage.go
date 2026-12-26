package docs

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// skillScenariosCoverageSearches are the searches of a write that runs under no spelling run, on
// a service that holds the places NewService gives one and nothing else.
var skillScenariosCoverageSearches = (&Service{places: newSpellPlaces(spellPlaceCapacity(), holdBound, time.Now)}).searchesOf(context.Background())

// skillScenariosCoverage is requirePreconditionCoverage's refusal of precondition, the block guard
// of ops over start, or the blocks it answers the guard left unnamed. Its current document and
// block tokens are those the stand-in's own reads list and its precondition check takes.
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

// skillScenariosUnguarded is outcome with unguarded, what skillScenariosCoverage answered, as its
// UnguardedBlocks, as ApplyOps puts them on the outcome finishBatch gives.
func skillScenariosUnguarded(outcome EditOutcome, unguarded []model.EditBlockPrecondition) EditOutcome {
	outcome.UnguardedBlocks = unguarded
	return outcome
}

// SkillScenariosUnguardedBlocks is what the edit route renders as unguarded_blocks, omitted where
// empty.
func SkillScenariosUnguardedBlocks(outcome EditOutcome) []model.EditBlockPrecondition {
	return outcome.UnguardedBlocks
}
