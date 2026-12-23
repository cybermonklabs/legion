package routes

import (
	"net/http"
	"net/http/httptest"
)

// SkillScenariosUnmatched answers a POST to an absent round-trip route through staticHandler,
// the fallback mount registers at "/" (router.go), including its status, headers and body.
func SkillScenariosUnmatched(pattern string) (int, http.Header, []byte) {
	answer := httptest.NewRecorder()
	(&router{}).staticHandler(answer, httptest.NewRequest(http.MethodPost, pattern, nil))
	return answer.Code, answer.Header(), answer.Body.Bytes()
}
