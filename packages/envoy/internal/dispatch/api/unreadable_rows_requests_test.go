package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const unreadableRowSession = "session-fedcba9876543210"

const unreadableRowRecipient = "s1"

const unreadableRowRestricted = "restricted-member@example.com"

const unreadableRowRestrictedProject = "RMEM"

func mintListingToken(t *testing.T, handler http.Handler, login, name string, projects []string) string {
	t.Helper()
	minted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": name, "projects": projects}, login)
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint %s's %q token listing %v: status=%d body=%s", login, name, projects, minted.Code, minted.Body.String())
	}
	return decodeBody[agentTokenResponse](t, minted).Token
}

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
	restrictedLogin bool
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

func (write unreadableRowWrite) check() (tool, target string, policy map[string]any, mapped bool) {
	route, _, _ := strings.Cut(write.route, ", ")
	switch route {
	case "PATCH /api/v2/comments/{id}":
		return "dispatch_edit_comment", "comment", map[string]any{"body": write.body["body"]}, true
	case "DELETE /api/v2/comments/{id}":
		return "dispatch_delete_comment", "comment", map[string]any{}, true
	case "PUT /api/v2/comments/{id}/state resolved":
		return "dispatch_resolve_comment", "comment", map[string]any{}, true
	case "PATCH /api/v2/messages/{id}":
		return "dispatch_edit_message", "message", map[string]any{"body": write.body["body"]}, true
	case "DELETE /api/v2/messages/{id}":
		return "dispatch_delete_message", "message", map[string]any{}, true
	case "PATCH /api/v2/asks/{id} question":
		return "dispatch_edit_ask", "ask", map[string]any{"question": write.body["question"]}, true
	case "PUT /api/v2/asks/{id}/state resolved", "PUT /api/v2/asks/{id}/state retracted":
		return "dispatch_resolve_ask", "ask", map[string]any{"kind": write.body["state"], "reason": write.body["reason"]}, true
	case "PUT /api/v2/results/{id}/state retracted":
		return "dispatch_result", "retract", map[string]any{"reason": write.body["reason"]}, true
	}
	return "", "", nil, false
}

func (write unreadableRowWrite) missingAnswer(caller unreadableRowCaller) (status int, code, message string) {
	switch {
	case caller.delegated && !write.delegation:
		refusal := delegationRefusal("this route is not a session read or a permitted text answer operation")
		return http.StatusForbidden, write.codeName(refusal.code), refusal.message
	case caller.delegated:
		refusal := delegationRefusal("this write does not resolve within the delegated project")
		return http.StatusForbidden, write.codeName(refusal.code), refusal.message
	case caller.names != "" && write.personScope:
		return http.StatusForbidden, write.codeName(apicode.OAuthScopeRequired), ""
	case caller.names != "":
		refusal := outsideProjectScopeError(caller.names)
		return http.StatusForbidden, write.codeName(refusal.code), refusal.message
	case caller.approveOnly && !write.approveOnly:
		return http.StatusForbidden, write.codeName(apicode.ApproveOnlyToken), ""
	case caller.personPod && write.podDecision:
		return http.StatusForbidden, write.codeName(apicode.PersonPodToken), ""
	case caller.scopeless && (write.personScope || write.bodyPersonScope):
		return http.StatusForbidden, write.codeName(apicode.OAuthScopeRequired), ""
	case caller.restricted && write.restrictedLogin:
		return http.StatusBadRequest, write.codeName(apicode.AssigneeNotAllowed), ""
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
	restricted   bool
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

func unreadableStateBearer(token string) func(*testing.T, string, string, any) *http.Request {
	return func(t *testing.T, method, path string, body any) *http.Request {
		return brokerRequest(t, method, path, body, "Bearer "+token, "")
	}
}

func unreadableStatePresenting(caller *brokerCaller, token string) func(*testing.T, string, string, any) *http.Request {
	return func(t *testing.T, method, path string, body any) *http.Request {
		return caller.presenting(t, method, path, token, body)
	}
}

func unreadableStateAtABrowser(login string) func(*testing.T, string, string, any) *http.Request {
	return func(t *testing.T, method, path string, body any) *http.Request {
		return withPerson(brokerRequest(t, method, path, body, "", ""), login)
	}
}

func liveSessionListener(t *testing.T) *httptest.Server {
	t.Helper()
	live := true
	sent := []map[string]any{}
	listener := sessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	return listener
}
