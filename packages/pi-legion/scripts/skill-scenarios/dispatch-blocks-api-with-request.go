// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the glue through
// which dispatch-blocks.go answers a refusal as Dispatch's routes answer it, the form for a commit
// whose api package declares writeHandlerError(w http.ResponseWriter, r *http.Request, err error),
// as it does from 91be99d7c. dispatch-blocks.ts reads that declaration in the checkout it builds
// the program in and adds the form that calls it to the api package (`go build -overlay`), beside
// dispatch-blocks-api.go; dispatch-blocks-api-without-request.go is the other form. It holds the
// call of Dispatch's own mapping alone, and the form's name, which the program reports.

package api

import (
	"net/http"
	"net/http/httptest"
)

// SkillScenariosGlue names this form of the glue (`dispatch-blocks built`).
const SkillScenariosGlue = "writeHandlerError(w, r, err)"

// SkillScenariosRefusal is the status and the body every /api/v1 route answers err with
// (writeHandlerError).
func SkillScenariosRefusal(err error) (int, []byte) {
	answer := httptest.NewRecorder()
	(&server{}).writeHandlerError(answer, httptest.NewRequest(http.MethodPost, "/api/v1", nil), err)
	return answer.Code, answer.Body.Bytes()
}
