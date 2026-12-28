package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

func skillScenariosReadBack(batch editBatch, outcome EditOutcome, written pmdoc.ValidDocument) (EditOutcome, error) {
	markdown, offsets, _, err := documentRenderingValidWithLayout(written)
	if err != nil {
		return EditOutcome{}, err
	}
	outcome.Written = batch.readBack(written.Node(), markdown, offsets)
	return outcome, nil
}

func skillScenariosWrittenNode(written pmdoc.ValidDocument) (*pmdoc.Node, error) {
	return written.Node(), nil
}

func SkillScenariosWritten(outcome EditOutcome) (string, bool) {
	return outcome.Written, true
}
