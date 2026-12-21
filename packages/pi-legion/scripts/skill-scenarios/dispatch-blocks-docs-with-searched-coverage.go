// This file is the skill-scenario rig's, not Dispatch's: one of the four forms of the coverage glue
// through which dispatch-blocks-docs.go's skillScenariosEdit holds an edit's block guard to the
// blocks its batch requires, as ApplyOps holds it, the form for a commit whose docs package
// declares requirePreconditionCoverage(w writeSearches, tree *batchTree, ops []model.EditOp,
// precondition model.EditPrecondition, before string) (unguarded []model.EditBlockPrecondition,
// err error), whose spelling searches run within a place the document service holds, and an
// EditOutcome that holds `UnguardedBlocks []model.EditBlockPrecondition`: such a commit refuses a
// guard that leaves out a block the batch requires or removes, and its ApplyOps puts on the edit's
// outcome each typed block a replace rewrote in place that the guard did not name.
// dispatch-blocks-glue.ts coverageGlue selects this form from those declarations, and
// dispatch-blocks.ts buildDispatchBlocks adds it to the docs package (`go build -overlay`);
// dispatch-blocks-docs-with-unguarded-blocks.go, dispatch-blocks-docs-without-unguarded-blocks.go
// and dispatch-blocks-docs-with-node-coverage.go are the other forms. It calls Dispatch's own
// coverage check, on a service that holds nothing but the places its searches take, and gives its
// answer the tokens the stand-in's reads list.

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
