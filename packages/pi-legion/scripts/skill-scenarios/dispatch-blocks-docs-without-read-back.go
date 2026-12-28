package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

func skillScenariosReadBack(_ editBatch, outcome EditOutcome, _ pmdoc.ValidDocument) (EditOutcome, error) {
	return outcome, nil
}

func skillScenariosWrittenNode(written pmdoc.ValidDocument) (*pmdoc.Node, error) {
	return written.Node(), nil
}

func SkillScenariosWritten(EditOutcome) (string, bool) {
	return "", false
}
