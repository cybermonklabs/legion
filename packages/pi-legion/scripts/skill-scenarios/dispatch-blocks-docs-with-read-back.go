package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

func skillScenariosReadBack(batch editBatch, outcome EditOutcome, written pmdoc.ValidDocument) (EditOutcome, error) {
	read, err := batch.readBack(written)
	outcome.Written = read
	return outcome, err
}

func skillScenariosWrittenNode(written pmdoc.ValidDocument) (*pmdoc.Node, error) {
	return written.Node(), nil
}

func SkillScenariosWritten(outcome EditOutcome) (string, bool) {
	return outcome.Written, true
}
