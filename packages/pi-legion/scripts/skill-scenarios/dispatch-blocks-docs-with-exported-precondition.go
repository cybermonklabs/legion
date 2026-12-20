// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the
// edit-precondition glue through which dispatch-blocks-docs.go's skillScenariosPrecondition refuses
// a malformed precondition of an edit as checkEditPrecondition refuses it, the form for a commit
// whose docs package declares ValidateEditPrecondition(precondition model.EditPrecondition) error,
// the name it takes from cybermonklabs/legion#10624 on, which the api package calls too.
// dispatch-blocks-glue.ts editPreconditionGlue selects this form from that declaration, and
// dispatch-blocks.ts buildDispatchBlocks adds it to the docs package (`go build -overlay`);
// dispatch-blocks-docs-with-unexported-precondition.go is the other form. It holds the call of
// Dispatch's own function alone.

package docs

import "github.com/sjawhar/envoy/internal/dispatch/model"

// skillScenariosValidatePrecondition is ValidateEditPrecondition's refusal of precondition's form.
func skillScenariosValidatePrecondition(precondition model.EditPrecondition) error {
	return ValidateEditPrecondition(precondition)
}
