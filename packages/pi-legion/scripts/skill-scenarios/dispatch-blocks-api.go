// This file is the skill-scenario rig's, not Dispatch's: dispatch-blocks.ts adds it to the api
// package of the checkout it builds dispatch-blocks.go in (`go build -overlay`), so that program
// reads a write's body as its route reads it, through this package's own functions, which it
// keeps unexported, and answers a refusal with the status and the body Dispatch's routes answer it
// with (SkillScenariosRefusal), through skillScenariosWriteHandlerError, which the form of the
// glue that calls writeHandlerError as the checkout declares it defines
// (dispatch-blocks-api-with-request.go, dispatch-blocks-api-without-request.go), added beside
// this file.

package api

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// SkillScenariosRefusal is the status and the body every /api/v1 route answers err with
// (writeHandlerError, called by the glue's form).
func SkillScenariosRefusal(err error) (int, []byte) {
	answer := httptest.NewRecorder()
	skillScenariosWriteHandlerError(answer, err)
	return answer.Code, answer.Body.Bytes()
}

// SkillScenariosEditInput is the ops and the precondition body holds, as POST
// /api/v1/artifacts/{id}/edits reads its body before it reads the document (editArtifact's
// decodeJSONBody, applyEdits' replaceFieldsRefusal), or that read's refusal.
func SkillScenariosEditInput(body []byte) ([]model.EditOp, *model.EditPrecondition, error) {
	request := httptest.NewRequest(http.MethodPost, "/api/v1/artifacts/document/edits", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	var input editArtifactInput
	read, err := decodeJSONBody(request, &input)
	if err != nil {
		return nil, nil, err
	}
	if err := replaceFieldsRefusal(input.Ops, read); err != nil {
		return nil, nil, err
	}
	return input.Ops, input.Precondition, nil
}

// SkillScenariosReadBody is the refusal route, one of the stand-in's write routes with a JSON body
// named by its method and pattern, makes of body as it reads it, each route into its own input
// type with its own reader: the status and the body it answers, or 0 and no body where it reads
// body. Its error names a route the stand-in reads no JSON body of.
func SkillScenariosReadBody(route string, body []byte) (int, []byte, error) {
	request := httptest.NewRequest(http.MethodPost, "/api/v1", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	var err error
	switch route {
	case "POST /api/v1/issues":
		err = decodeJSON(request, new(createIssueInput))
	case "PATCH /api/v1/issues/{key}":
		err = decodeJSON(request, new(updateIssueInput))
	case "POST /api/v1/issues/{key}/messages":
		err = decodeJSON(request, new(createMessageInput))
	case "POST /api/v1/issues/{key}/claim":
		err = decodeJSON(request, new(claimIssueInput))
	case "DELETE /api/v1/issues/{key}/claim":
		err = decodeJSON(request, new(actorInput))
	case "POST /api/v1/issues/{key}/comments":
		err = decodeJSON(request, new(commentInput))
	case "POST /api/v1/artifacts/{id}/approval-requests":
		// decodeOptionalJSON: a request with no body reads as none.
		if len(body) > 0 {
			err = decodeJSON(request, new(approvalRequestInput))
		}
	case "POST /api/v1/issues/{key}/artifacts":
		answer := httptest.NewRecorder()
		if _, read := (&server{}).jsonArtifactUpload(answer, request); !read {
			return answer.Code, answer.Body.Bytes(), nil
		}
		return 0, nil, nil
	default:
		return 0, nil, fmt.Errorf("the stand-in reads no JSON body of %s", route)
	}
	if err != nil {
		status, refusal := SkillScenariosRefusal(err)
		return status, refusal, nil
	}
	return 0, nil, nil
}
