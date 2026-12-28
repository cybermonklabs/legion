package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

func skillScenariosReadBack(batch editBatch, outcome EditOutcome, written pmdoc.ValidSparseDocument) (EditOutcome, error) {
	read, err := batch.readBack(nil, written)
	outcome.Written = read
	return outcome, err
}

func skillScenariosWrittenNode(written pmdoc.ValidSparseDocument) (*pmdoc.Node, error) {
	whole, err := written.Whole()
	if err != nil {
		return nil, err
	}
	return whole.Node(), nil
}

func SkillScenariosWritten(outcome EditOutcome) (string, bool) {
	return outcome.Written, true
}
