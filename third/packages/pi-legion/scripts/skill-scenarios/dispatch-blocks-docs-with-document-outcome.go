package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

func skillScenariosOutcome(live *pmdoc.Node, batch editBatch, applied int) (EditOutcome, pmdoc.ValidDocument, error) {
	pmdoc.EnsureBlockIDs(batch.tree)
	if err := validateEditedAskBlocks(live, batch.tree); err != nil {
		return EditOutcome{}, pmdoc.ValidDocument{}, &ErrInvalidAskBlock{Reason: err}
	}
	return batch.outcome(applied)
}
