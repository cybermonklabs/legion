package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

func skillScenariosReadBack(batch editBatch, outcome EditOutcome, written pmdoc.ValidDocument) (EditOutcome, error) {
	markdown, offsets, _, err := documentRenderingValidWithLayout(written)
	if err != nil {
		return EditOutcome{}, err
	}
	outcome.Written = batch.readBack(pmdoc.WholeDocument(written.Node()), markdown, offsets)
	return outcome, nil
}

func SkillScenariosWritten(outcome EditOutcome) (string, bool) {
	return outcome.Written, true
}
