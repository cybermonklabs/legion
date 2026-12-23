package api

import (
	"net/http"
	"net/http/httptest"
)

// SkillScenariosGlue names this form of the glue (`dispatch-blocks built`).
const SkillScenariosGlue = "writeHandlerError(w, r, err)"

func skillScenariosWriteHandlerError(w http.ResponseWriter, err error) {
	(&server{}).writeHandlerError(w, httptest.NewRequest(http.MethodPost, "/api/v1", nil), err)
}
