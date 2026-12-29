package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func skillScenariosDecodeEditBody(request *http.Request, value any) ([]byte, error) {
	return nil, decodeJSON(request, value)
}

func skillScenariosReplaceFields([]model.EditOp, []byte) error {
	return nil
}
