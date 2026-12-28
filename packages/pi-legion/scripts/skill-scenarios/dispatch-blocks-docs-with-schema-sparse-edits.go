package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

func skillScenariosEditedTree(start *batchTree, batch editBatch) error {
	next, err := batch.tree.Whole()
	if err != nil {
		return err
	}
	pmdoc.EnsureBlockIDs(next)
	if err := validateEditedAskBlocks(pmdoc.CurrentSchemaContext(), start.doc, batch.tree); err != nil {
		return &ErrInvalidAskBlock{Reason: err}
	}
	return nil
}

func skillScenariosCheckSparseText(prior, tree *pmdoc.Node, _ any) error {
	return refuseCICheckText(introducedCIChecks(checkBlockNodes(pmdoc.WholeDocument(tree)), pmdoc.WholeDocument(prior)))
}
