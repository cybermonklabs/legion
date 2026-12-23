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
