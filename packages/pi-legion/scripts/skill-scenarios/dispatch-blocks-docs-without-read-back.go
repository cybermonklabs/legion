// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the read-back glue
// through which dispatch-blocks.go answers what an edit wrote as Dispatch's edit route answers it,
// the form for a commit whose docs package declares no editBatch.readBack and an EditOutcome that
// holds no Written: such a commit's ApplyOps reads nothing back of a batch, and its edit route
// answers no `written` member. dispatch-blocks.ts reads those declarations in the checkout it
// builds the program in (dispatch-blocks-glue.ts readBackGlue) and adds this form to the docs
// package (`go build -overlay`); dispatch-blocks-docs-with-read-back.go is the other form. It
// leaves out the step such a commit does not take, the read-back, and calls nothing.

package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

// skillScenariosReadBack is outcome as batch.outcome gave it: this commit reads nothing back.
func skillScenariosReadBack(_ editBatch, outcome EditOutcome, _ pmdoc.ValidDocument) (EditOutcome, error) {
	return outcome, nil
}

// SkillScenariosWritten answers false: this commit's edit route answers no `written` member.
func SkillScenariosWritten(EditOutcome) (string, bool) {
	return "", false
}
