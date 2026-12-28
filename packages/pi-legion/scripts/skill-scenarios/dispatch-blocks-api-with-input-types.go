package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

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
