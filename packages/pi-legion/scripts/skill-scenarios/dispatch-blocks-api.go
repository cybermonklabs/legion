// This file is the skill-scenario rig's, not Dispatch's: dispatch-blocks.ts adds it to the api
// package of the checkout it builds dispatch-blocks.go in (`go build -overlay`), so that program
// answers a refusal with the status and the body Dispatch's routes answer it with, and reads an
// edit's body as the edit route reads it, through this package's own functions, which it keeps
// unexported.

package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// SkillScenariosRefusal is the status and the body every /api/v1 route answers err with
// (writeHandlerError).
func SkillScenariosRefusal(err error) (int, []byte) {
	answer := httptest.NewRecorder()
	(&server{}).writeHandlerError(answer, httptest.NewRequest(http.MethodPost, "/api/v1", nil), err)
	return answer.Code, answer.Body.Bytes()
}

// SkillScenariosEditOps is the ops body holds, as POST /api/v1/artifacts/{id}/edits reads its
// body before it reads the document (editArtifact's decodeJSONBody, applyEdits'
// replaceFieldsRefusal), or that read's refusal.
func SkillScenariosEditOps(body []byte) ([]model.EditOp, error) {
	request := httptest.NewRequest(http.MethodPost, "/api/v1/artifacts/document/edits", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	var input editArtifactInput
	read, err := decodeJSONBody(request, &input)
	if err != nil {
		return nil, err
	}
	if err := replaceFieldsRefusal(input.Ops, read); err != nil {
		return nil, err
	}
	return input.Ops, nil
}
