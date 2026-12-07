// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the input glue
// through which dispatch-blocks.go reads a write's JSON body as its route reads it, the form for a
// commit whose api package declares none of createIssueInput, updateIssueInput, claimIssueInput,
// actorInput, approvalRequestInput and editArtifactInput. Each of those routes' handlers there
// reads its body into a struct type it declares inside itself, which no function of the commit
// exposes. dispatch-blocks.ts reads those declarations in the checkout it builds the program in
// (dispatch-blocks-glue.ts inputGlue) and adds this form to the api package (`go build -overlay`);
// dispatch-blocks-api-with-input-types.go is the other form.
//
// It calls the commit's own reader, decodeJSON, with a map of the body's members for its target,
// so each refusal that reader makes of a body is the commit's own: its content type, its size, one
// JSON value and nothing after it, and text the store cannot hold. It leaves out the two refusals
// the handler's own type makes, of a member that type does not declare and of a member whose value
// that type cannot hold, and every answer it reads so says it read the body without the route's
// type (untyped), which the write's row of dispatch-writes.jsonl names. An edit's `ops` and
// `precondition` are read from their members, by those exact names, into Dispatch's own model
// types, each through decodeJSON again, so a value those types cannot hold is refused as
// decodeJSON refuses a body it cannot read (400 INVALID_JSON), in the decoder's words of the
// member alone.

package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// skillScenariosReadInput is route's read of request's body by decodeJSON into a map of its
// members: whether this form reads route (known), always without the route's own type (untyped),
// and the read's refusal.
func skillScenariosReadInput(route string, request *http.Request) (known, untyped bool, err error) {
	switch route {
	case "POST /api/v1/issues", "PATCH /api/v1/issues/{key}", "POST /api/v1/issues/{key}/claim",
		"DELETE /api/v1/issues/{key}/claim", "POST /api/v1/artifacts/{id}/approval-requests":
		return true, true, decodeJSON(request, new(map[string]json.RawMessage))
	}
	return false, false, nil
}

// skillScenariosEditInput is the ops and the precondition request's body holds, as POST
// /api/v1/artifacts/{id}/edits reads it: its members read by the JSON-body glue's read into a map,
// `ops` and `precondition` each read into its model type (skillScenariosMember), the ops held to
// that glue's rule of a replace's members; always without the route's own type (untyped); or the
// refusal of one of those reads.
func skillScenariosEditInput(request *http.Request) (ops []model.EditOp, precondition *model.EditPrecondition, untyped bool, err error) {
	var members map[string]json.RawMessage
	read, err := skillScenariosDecodeEditBody(request, &members)
	if err == nil {
		err = skillScenariosMember(members["ops"], &ops)
	}
	if err == nil {
		err = skillScenariosMember(members["precondition"], &precondition)
	}
	if err == nil {
		err = skillScenariosReplaceFields(ops, read)
	}
	if err != nil {
		return nil, nil, true, err
	}
	return ops, precondition, true, nil
}

// skillScenariosMember reads raw, one member of a body decodeJSON read, into value through
// decodeJSON, so a member value's type cannot hold is refused as decodeJSON refuses a body it
// cannot read; an absent member, nil, reads as none.
func skillScenariosMember(raw json.RawMessage, value any) error {
	if raw == nil {
		return nil
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1", bytes.NewReader(raw))
	request.Header.Set("Content-Type", "application/json")
	return decodeJSON(request, value)
}
