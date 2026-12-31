package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

func skillScenariosOutcome(_ *pmdoc.Node, batch editBatch, applied int) (EditOutcome, pmdoc.ValidDocument, error) {
	settled, err := settleBatchTree(batch)
	if err != nil {
		return EditOutcome{}, pmdoc.ValidDocument{}, err
	}
	outcome, sparse, err := settled.outcome(applied)
	if err != nil {
		return EditOutcome{}, pmdoc.ValidDocument{}, err
	}
	written, err := sparse.Whole()
	return outcome, written, err
}
