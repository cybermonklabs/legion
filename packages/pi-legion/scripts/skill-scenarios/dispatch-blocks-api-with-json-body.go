package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func skillScenariosDecodeEditBody(request *http.Request, value any) ([]byte, error) {
	return decodeJSONBody(request, value)
}

func skillScenariosReplaceFields(ops []model.EditOp, body []byte) error {
	return replaceFieldsRefusal(ops, body)
}
