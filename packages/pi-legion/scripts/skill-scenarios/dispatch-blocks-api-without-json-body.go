package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func skillScenariosDecodeEditBody(request *http.Request, value any) ([]byte, error) {
	return nil, decodeJSON(request, value)
}

func skillScenariosReplaceFields([]model.EditOp, []byte) error {
	return nil
}
