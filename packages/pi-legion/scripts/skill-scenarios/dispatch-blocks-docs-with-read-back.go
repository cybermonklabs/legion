// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the read-back glue
// through which dispatch-blocks.go answers what an edit wrote as Dispatch's edit route answers it,
// the form for a commit whose docs package declares the method
// (b editBatch) readBack(written pmdoc.ValidDocument) (string, error) and an EditOutcome that
// holds `Written string`. dispatch-blocks.ts reads those declarations in the checkout it builds
// the program in (dispatch-blocks-glue.ts readBackGlue) and adds this form to the docs package
// (`go build -overlay`); dispatch-blocks-docs-without-read-back.go is the other form. It holds the
// calls of Dispatch's own functions alone.

package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

// skillScenariosReadBack is outcome with what finishBatch reads back of a batch that changed the
// document: Written, the markdown the batch wrote, read back off written (editBatch.readBack).
func skillScenariosReadBack(batch editBatch, outcome EditOutcome, written pmdoc.ValidDocument) (EditOutcome, error) {
	read, err := batch.readBack(written)
	outcome.Written = read
	return outcome, err
}

// SkillScenariosWritten is what the edit route answers as `written` for outcome, its Written, and
// true: this commit's route answers that member.
func SkillScenariosWritten(outcome EditOutcome) (string, bool) {
	return outcome.Written, true
}
