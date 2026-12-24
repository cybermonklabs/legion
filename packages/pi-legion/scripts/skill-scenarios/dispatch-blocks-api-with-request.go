package api

import (
	"net/http"
	"net/http/httptest"
)

const SkillScenariosGlue = "writeHandlerError(w, r, err)"

func skillScenariosWriteHandlerError(w http.ResponseWriter, err error) {
	(&server{}).writeHandlerError(w, httptest.NewRequest(http.MethodPost, "/api/v1", nil), err)
}
