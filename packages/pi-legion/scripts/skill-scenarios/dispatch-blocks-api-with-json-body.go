package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

func skillScenariosDecodeEditBody(request *http.Request, value any) ([]byte, error) {
	return decodeJSONBody(request, value)
}

func skillScenariosReplaceFields(ops []model.EditOp, body []byte) error {
	return replaceFieldsRefusal(ops, body)
}
