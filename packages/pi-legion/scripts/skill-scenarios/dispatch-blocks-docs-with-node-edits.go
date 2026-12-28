package docs

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func skillScenariosEditedTree(start *batchTree, batch editBatch) error {
	pmdoc.EnsureBlockIDs(batch.tree)
	if err := validateEditedAskBlocks(start.node, batch.tree); err != nil {
		return &ErrInvalidAskBlock{Reason: err}
	}
	return nil
}

func skillScenariosCheckSparseText(_, _ *pmdoc.Node, introduced any) error {
	return fmt.Errorf("the docs glue knows no shape of introducedCIChecks %T", introduced)
}
