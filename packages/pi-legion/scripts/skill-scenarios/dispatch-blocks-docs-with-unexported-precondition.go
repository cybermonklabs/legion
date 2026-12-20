// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the
// edit-precondition glue through which dispatch-blocks-docs.go's skillScenariosPrecondition refuses
// a malformed precondition of an edit as checkEditPrecondition refuses it, the form for a commit
// whose docs package declares validateEditPrecondition(precondition model.EditPrecondition) error,
// as every commit from cybermonklabs/legion#1218 to before cybermonklabs/legion#10624 does.
// dispatch-blocks-glue.ts editPreconditionGlue selects this form from that declaration, and
// dispatch-blocks.ts buildDispatchBlocks adds it to the docs package (`go build -overlay`);
// dispatch-blocks-docs-with-exported-precondition.go is the other form. It holds the call of
// Dispatch's own function alone.

package docs

import "github.com/sjawhar/envoy/internal/dispatch/model"

// skillScenariosValidatePrecondition is validateEditPrecondition's refusal of precondition's form.
func skillScenariosValidatePrecondition(precondition model.EditPrecondition) error {
	return validateEditPrecondition(precondition)
}
