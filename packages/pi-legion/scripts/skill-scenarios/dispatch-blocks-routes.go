package routes

import (
	"net/http"
	"net/http/httptest"
)

func SkillScenariosUnmatched(pattern string) (int, http.Header, []byte) {
	answer := httptest.NewRecorder()
	(&router{}).staticHandler(answer, httptest.NewRequest(http.MethodPost, pattern, nil))
	return answer.Code, answer.Header(), answer.Body.Bytes()
}
