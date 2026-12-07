// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the JSON-body glue
// through which dispatch-blocks.go reads an edit's body as POST /api/v1/artifacts/{id}/edits reads
// it, the form for a commit whose api package declares neither decodeJSONBody nor
// replaceFieldsRefusal, whose edit route reads its body with decodeJSON and reads it no second
// time. dispatch-blocks.ts reads those declarations in the checkout it builds the program in
// (dispatch-blocks-glue.ts jsonBodyGlue) and adds this form to the api package
// (`go build -overlay`); dispatch-blocks-api-with-json-body.go is the other form. It holds the call
// of Dispatch's own reader alone, and leaves out the step such a commit does not take: the
// refusal of a replace op by the members its body names.

package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// skillScenariosDecodeEditBody is the edit route's read of request's body into value
// (decodeJSON), and no bytes, which this commit's route does not read again.
func skillScenariosDecodeEditBody(request *http.Request, value any) ([]byte, error) {
	return nil, decodeJSON(request, value)
}

// skillScenariosReplaceFields refuses nothing: this commit's edit route reads no op's members
// from its body.
func skillScenariosReplaceFields([]model.EditOp, []byte) error {
	return nil
}
