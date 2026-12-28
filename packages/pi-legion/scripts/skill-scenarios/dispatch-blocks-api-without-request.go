package api

import "net/http"

const SkillScenariosGlue = "writeHandlerError(w, err)"

func skillScenariosWriteHandlerError(w http.ResponseWriter, err error) {
	(&server{}).writeHandlerError(w, err)
}
