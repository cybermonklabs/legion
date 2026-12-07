// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the JSON-body glue
// through which dispatch-blocks.go reads an edit's body as POST /api/v1/artifacts/{id}/edits reads
// it, the form for a commit whose api package declares
// decodeJSONBody(r *http.Request, value any) ([]byte, error) and
// replaceFieldsRefusal(ops []model.EditOp, body []byte) error. dispatch-blocks.ts reads those
// declarations in the checkout it builds the program in (dispatch-blocks-glue.ts jsonBodyGlue) and
// adds this form to the api package (`go build -overlay`); dispatch-blocks-api-without-json-body.go
// is the other form. It holds the calls of Dispatch's own functions alone.

package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// skillScenariosDecodeEditBody is the edit route's read of request's body into value, and the
// bytes it read (decodeJSONBody).
func skillScenariosDecodeEditBody(request *http.Request, value any) ([]byte, error) {
	return decodeJSONBody(request, value)
}

// skillScenariosReplaceFields is the edit route's refusal of a replace op whose members body,
// the bytes the route read, names otherwise than a replace names them (replaceFieldsRefusal).
func skillScenariosReplaceFields(ops []model.EditOp, body []byte) error {
	return replaceFieldsRefusal(ops, body)
}
