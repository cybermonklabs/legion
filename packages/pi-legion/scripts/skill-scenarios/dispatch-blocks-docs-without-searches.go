package docs

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func skillScenariosRenderTree(tree *pmdoc.Node) (string, error) {
	return renderTree(tree)
}

func skillScenariosParseWrittenReplacing(live *pmdoc.Node, markdown string) (*pmdoc.Node, error) {
	target, _, err := parseWrittenReplacing(live, markdown)
	return target, err
}

func skillScenariosStampAskBlockIDs(tree *pmdoc.Node) {
	stampAskBlockIDs(tree)
}

func skillScenariosApplyBatch(start *batchTree, ops []model.EditOp) (editBatch, error) {
	return applyBatch(start, ops, nil, "")
}
