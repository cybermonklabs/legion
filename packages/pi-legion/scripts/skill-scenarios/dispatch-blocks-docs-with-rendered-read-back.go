// This file is the skill-scenario rig's, not Dispatch's: the read-back glue for a
// docs package whose editBatch.readBack takes the written node and its rendering, which
// finishBatch renders with documentRenderingValidWithLayout. The selector in
// dispatch-blocks-glue.ts chooses this declaration-specific form;
// dispatch-blocks-docs-with-searched-read-back.go is the form for one that renders it through
// the write's searches.
package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

// skillScenariosReadBack follows finishBatch: render the valid document once,
// then let readBack cut its excerpts from that exact rendering and its offsets.
func skillScenariosReadBack(batch editBatch, outcome EditOutcome, written pmdoc.ValidDocument) (EditOutcome, error) {
	markdown, offsets, _, err := documentRenderingValidWithLayout(written)
	if err != nil {
		return EditOutcome{}, err
	}
	outcome.Written = batch.readBack(written.Node(), markdown, offsets)
	return outcome, nil
}

// SkillScenariosWritten is the written member the edit route answers.
func SkillScenariosWritten(outcome EditOutcome) (string, bool) {
	return outcome.Written, true
}
