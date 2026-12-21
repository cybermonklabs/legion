// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the searches glue
// through which dispatch-blocks-docs.go renders a tree, parses an upload's text over the live
// document, stamps an edit's ask blocks and applies an edit's batch, the form for a commit whose
// docs package declares no writeSearches, whose renderTree, parseWrittenReplacing,
// stampAskBlockIDs and applyBatch are functions of their inputs alone. dispatch-blocks-glue.ts
// searchesGlue selects this form from that declaration, and dispatch-blocks.ts
// buildDispatchBlocks adds it to the docs package (`go build -overlay`);
// dispatch-blocks-docs-with-searches.go is the other form. It holds the calls of Dispatch's own
// functions alone.

package docs

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// skillScenariosRenderTree is tree's markdown (renderTree).
func skillScenariosRenderTree(tree *pmdoc.Node) (string, error) {
	return renderTree(tree)
}

// skillScenariosParseWrittenReplacing is markdown parsed as an upload over live parses it
// (parseWrittenReplacing).
func skillScenariosParseWrittenReplacing(live *pmdoc.Node, markdown string) (*pmdoc.Node, error) {
	target, _, err := parseWrittenReplacing(live, markdown)
	return target, err
}

// skillScenariosStampAskBlockIDs gives each ask block of tree that carries no id one
// (stampAskBlockIDs).
func skillScenariosStampAskBlockIDs(tree *pmdoc.Node) {
	stampAskBlockIDs(tree)
}

// skillScenariosApplyBatch is ops applied to start with no operation validator and no rendering
// before (applyBatch).
func skillScenariosApplyBatch(start *batchTree, ops []model.EditOp) (editBatch, error) {
	return applyBatch(start, ops, nil, "")
}
