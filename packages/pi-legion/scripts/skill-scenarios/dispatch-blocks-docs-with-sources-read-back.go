// This file is the skill-scenario rig's, not Dispatch's: the read-back glue for a
// docs package whose editBatch.readBack takes the written node and its rendering, and whose
// finishBatch renders the written document once with its text sources, renderValidTextSources.
// The selector in dispatch-blocks-glue.ts chooses this declaration-specific form.
package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

// skillScenariosReadBack follows finishBatch: render the valid document once with its sources,
// then let readBack cut its excerpts from that exact rendering and its offsets.
func skillScenariosReadBack(batch editBatch, outcome EditOutcome, written pmdoc.ValidDocument) (EditOutcome, error) {
	rendered, err := renderValidTextSources(written, true)
	if err != nil {
		return EditOutcome{}, err
	}
	outcome.Written = batch.readBack(written.Node(), rendered.markdown, rendered.offsets)
	return outcome, nil
}

// SkillScenariosWritten is the written member the edit route answers.
func SkillScenariosWritten(outcome EditOutcome) (string, bool) {
	return outcome.Written, true
}
