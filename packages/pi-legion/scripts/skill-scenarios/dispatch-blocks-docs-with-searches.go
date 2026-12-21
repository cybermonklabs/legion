// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the searches glue
// through which dispatch-blocks-docs.go renders a tree, parses an upload's text over the live
// document, stamps an edit's ask blocks and applies an edit's batch, the form for a commit whose
// docs package declares renderTree and parseWrittenReplacing as methods of writeSearches and
// stampAskBlockIDs and applyBatch with the write's searches first, whose spelling searches run
// within a place the document service holds. dispatch-blocks-glue.ts searchesGlue selects this form
// from the declaration of renderTree, and dispatch-blocks.ts buildDispatchBlocks adds it to the docs
// package (`go build -overlay`); dispatch-blocks-docs-without-searches.go is the other form. It holds
// the calls of Dispatch's own functions alone, through the searches of a write that runs under no
// spelling run, on a service that holds nothing but the places NewService gives one. Such a commit's
// writes also spell a tree that holds a verbatim writer's shape before they store it (pmdoc.Spell),
// a step the rig's renders leave out, as its seeds' do not (the docs glue's
// dispatch-blocks-docs-with-service-renderings.go).

package docs

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// skillScenariosSearches are the searches of a write that runs under no spelling run.
var skillScenariosSearches = (&Service{places: newSpellPlaces(spellPlaceCapacity(), holdBound, time.Now)}).searchesOf(context.Background())

// skillScenariosRenderTree is tree's markdown (writeSearches.renderTree).
func skillScenariosRenderTree(tree *pmdoc.Node) (string, error) {
	return skillScenariosSearches.renderTree(tree)
}

// skillScenariosParseWrittenReplacing is markdown parsed as an upload over live parses it
// (writeSearches.parseWrittenReplacing).
func skillScenariosParseWrittenReplacing(live *pmdoc.Node, markdown string) (*pmdoc.Node, error) {
	target, _, err := skillScenariosSearches.parseWrittenReplacing(live, markdown)
	return target, err
}

// skillScenariosStampAskBlockIDs gives each ask block of tree that carries no id one
// (stampAskBlockIDs).
func skillScenariosStampAskBlockIDs(tree *pmdoc.Node) {
	stampAskBlockIDs(skillScenariosSearches, tree)
}

// skillScenariosApplyBatch is ops applied to start with no operation validator and no rendering
// before (applyBatch).
func skillScenariosApplyBatch(start *batchTree, ops []model.EditOp) (editBatch, error) {
	return applyBatch(skillScenariosSearches, start, ops, nil, "")
}
