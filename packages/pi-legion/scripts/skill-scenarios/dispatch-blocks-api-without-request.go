package api

import "net/http"

// SkillScenariosGlue names this form of the glue (`dispatch-blocks built`).
const SkillScenariosGlue = "writeHandlerError(w, err)"

func skillScenariosWriteHandlerError(w http.ResponseWriter, err error) {
	(&server{}).writeHandlerError(w, err)
}
