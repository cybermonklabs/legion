package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func skillScenariosReadInput(route string, request *http.Request) (known, untyped bool, err error) {
	switch route {
	case "POST /api/v1/issues", "PATCH /api/v1/issues/{key}", "POST /api/v1/issues/{key}/claim",
		"DELETE /api/v1/issues/{key}/claim", "POST /api/v2/issues", "PATCH /api/v2/issues/{key}",
		"PUT /api/v2/issues/{key}/claim", "DELETE /api/v2/issues/{key}/claim",
		"POST /api/v1/artifacts/{id}/approval-requests":
		return true, true, decodeJSON(request, new(map[string]json.RawMessage))
	}
	return false, false, nil
}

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

func skillScenariosMember(raw json.RawMessage, value any) error {
	if raw == nil {
		return nil
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1", bytes.NewReader(raw))
	request.Header.Set("Content-Type", "application/json")
	return decodeJSON(request, value)
}
