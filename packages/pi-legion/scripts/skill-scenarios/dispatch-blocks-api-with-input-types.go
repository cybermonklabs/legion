// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the input glue
// through which dispatch-blocks.go reads a write's JSON body as its route reads it, the form for a
// commit whose api package declares each route's input type: createIssueInput,
// updateIssueInput, claimIssueInput, actorInput, approvalRequestInput and editArtifactInput.
// dispatch-blocks.ts reads those declarations in the checkout it builds the program in
// (dispatch-blocks-glue.ts inputGlue) and adds this form to the api package (`go build -overlay`);
// dispatch-blocks-api-without-input-types.go is the other form. It holds the calls of Dispatch's
// own reader alone, each into the route's own type.

package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// skillScenariosReadInput is route's read of request's body into the input type this commit
// declares for it (decodeJSON): whether this form reads route (known), never without the route's
// type (untyped), and the read's refusal.
func skillScenariosReadInput(route string, request *http.Request) (known, untyped bool, err error) {
	switch route {
	case "POST /api/v1/issues":
		return true, false, decodeJSON(request, new(createIssueInput))
	case "PATCH /api/v1/issues/{key}":
		return true, false, decodeJSON(request, new(updateIssueInput))
	case "POST /api/v1/issues/{key}/claim":
		return true, false, decodeJSON(request, new(claimIssueInput))
	case "DELETE /api/v1/issues/{key}/claim":
		return true, false, decodeJSON(request, new(actorInput))
	case "POST /api/v1/artifacts/{id}/approval-requests":
		return true, false, decodeJSON(request, new(approvalRequestInput))
	}
	return false, false, nil
}

// skillScenariosEditInput is the ops and the precondition request's body holds, as POST
// /api/v1/artifacts/{id}/edits reads it into editArtifactInput through the JSON-body glue's read
// and holds its ops to that glue's rule of a replace's members, never without the route's type
// (untyped), or that read's refusal.
func skillScenariosEditInput(request *http.Request) (ops []model.EditOp, precondition *model.EditPrecondition, untyped bool, err error) {
	var input editArtifactInput
	read, err := skillScenariosDecodeEditBody(request, &input)
	if err != nil {
		return nil, nil, false, err
	}
	if err := skillScenariosReplaceFields(input.Ops, read); err != nil {
		return nil, nil, false, err
	}
	return input.Ops, input.Precondition, false, nil
}
