package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const unreadableRowSession = "session-fedcba9876543210"

const unreadableRowRestricted = "restricted-member@example.com"

type unreadableRowPlace struct {
	project, threads, child string
}

type unreadableRowWrite struct {
	route           string
	method, path    string
	body            map[string]any
	refusedBody     map[string]any
	namesSession    bool
	personScope     bool
	bodyPersonScope bool
	delegation      bool
	approveOnly     bool
	podDecision     bool
	missing         apicode.Code
	seed            func(t *testing.T, place unreadableRowPlace) (id, ifMatch string)
}

func (write unreadableRowWrite) v1() bool {
	return strings.HasPrefix(write.path, "/api/v1/")
}

func (write unreadableRowWrite) codeName(code apicode.Code) string {
	if write.v1() {
		return code.V1Name()
	}
	return code.Name()
}

func (write unreadableRowWrite) missingAnswer(caller unreadableRowCaller) (status int, code, message string) {
	switch {
	case caller.delegated && !write.delegation:
		refusal := delegationRefusal("this route is not a session read or a permitted text answer operation")
		return http.StatusForbidden, write.codeName(refusal.code), refusal.message
	case caller.delegated:
		refusal := outsideScopeRefusal(caller.names, true)
		return http.StatusForbidden, write.codeName(refusal.code), refusal.message
	case caller.names != "" && write.personScope:
		return http.StatusForbidden, write.codeName(apicode.OAuthScopeRequired), ""
	case caller.names != "":
		refusal := outsideScopeRefusal(caller.names, false)
		return http.StatusForbidden, write.codeName(refusal.code), refusal.message
	case caller.approveOnly && !write.approveOnly:
		return http.StatusForbidden, write.codeName(apicode.ApproveOnlyToken), ""
	case caller.personPod && write.podDecision:
		return http.StatusForbidden, write.codeName(apicode.PersonPodToken), ""
	case caller.scopeless && (write.personScope || write.bodyPersonScope):
		return http.StatusForbidden, write.codeName(apicode.OAuthScopeRequired), ""
	}
	return http.StatusNotFound, write.codeName(write.missing), ""
}

type unreadableRowCaller struct {
	name         string
	names        string
	delegated    bool
	approveOnly  bool
	personPod    bool
	namesSession bool
	scopeless    bool
	public       bool
	request      func(t *testing.T, method, path string, body any) *http.Request
}

func unreadableRowRefusal(response *httptest.ResponseRecorder) (code, message string) {
	var refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &refusal)
	return refusal.Code, refusal.Error
}
