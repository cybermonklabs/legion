package docs

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func applyOperations(tree *pmdoc.Node, ops []model.EditOp) (editBatch, error) {
	return applyBatch(newBatchTree(tree), ops, nil, "", notInTransaction)
}
