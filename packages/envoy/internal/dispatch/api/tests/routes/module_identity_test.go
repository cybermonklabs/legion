//go:build testhooks

package routes_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = apitest.AppendRows(&callerWholeMounts, "callerWholeMounts", apitest.Itself, []string{
	// Their handlers judge the caller by what the request names (callerValueChecks).
	"PATCH /api/v2/me/credential-requests/{id}",
	"PUT /api/v2/credential-requests/{id}/state",
})

var _ = apitest.AddRows(callerUnadmitted, "callerUnadmitted", map[string]string{
	"POST /api/v2/session-moves":         callerNoBoxSession,
	"POST /api/v2/session-moves/consume": callerNoBoxSession,
	"POST /api/v2/session-moves/assign":  "an assignment reads the session's owner from the Envoy listener's registration of the session (sessionMoveRegistryOwner), which no world's listener serves",
})

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"GET /api/v2/credential-grants": {
		{Name: "the broker's refusal of the approver", Change: brokerRefuses(http.MethodGet, "/v1/grants", "APPROVER_REQUIRED", http.StatusBadRequest), Code: apicode.ApproverRequired},
	},
	"DELETE /api/v2/credential-grants/{id}": {
		{Name: "a grant the broker saw move", Change: brokerRefuses(http.MethodPost, "/v1/grants/{id}/revoke-by-approver", "GRANT_MOVING", http.StatusConflict), Code: apicode.GrantMoving},
		{Name: "a code of the broker's the route does not declare", Change: brokerRefuses(http.MethodPost, "/v1/grants/{id}/revoke-by-approver", "GRANT_SHIFTING", http.StatusConflict), Code: apicode.AgentSecretsRefusalUndeclared},
	},
	"GET /api/v2/credential-requests": {
		{Name: "the broker's refusal of the states", Change: brokerRefuses(http.MethodGet, "/v1/pending", "STATE_INPUT", http.StatusBadRequest), Code: apicode.StateInput},
	},
	"PUT /api/v2/credential-requests/{id}/state": {
		{Name: "a denial that names scopes", Change: credentialStateWithScopes("denied"), Code: apicode.InvalidBody},
		{Name: "a dismissal that names scopes", Change: credentialStateWithScopes("dismissed"), Code: apicode.InvalidBody},
		{Name: "a code that is not the login's", Change: brokerRefuses(http.MethodPost, "/v1/credential-requests/{id}/approve", "CODE_MISMATCH", http.StatusForbidden), Code: apicode.CodeMismatch},
		{Name: "a secret request, decided on the broker's page", Change: brokerAnswers(http.MethodPost, "/v1/credential-requests/{id}/approve", http.StatusForbidden, map[string]string{
			"code": "DECIDE_ON_BROKER_PAGE", "error": "decide it on the broker's page", "approve_url": "https://secrets.example.com/approve/tour", "answer_id": "tour-broker-answer",
		}), Code: apicode.DecideOnBrokerPage},
	},
	"PATCH /api/v2/me/credential-requests/{id}": {
		{Name: "a denial that names scopes", Change: credentialStateWithScopes("denied"), Code: apicode.InvalidBody},
		{Name: "a dismissal that names scopes", Change: credentialStateWithScopes("dismissed"), Code: apicode.InvalidBody},
		{Name: "a code that is not the login's", Change: brokerRefuses(http.MethodPost, "/v1/credential-requests/{id}/approve", "CODE_MISMATCH", http.StatusForbidden), Code: apicode.CodeMismatch},
		{Name: "a secret request, decided on the broker's page", Change: brokerAnswers(http.MethodPost, "/v1/credential-requests/{id}/approve", http.StatusForbidden, map[string]string{
			"code": "DECIDE_ON_BROKER_PAGE", "error": "decide it on the broker's page", "approve_url": "https://secrets.example.com/approve/tour", "answer_id": "tour-broker-answer",
		}), Code: apicode.DecideOnBrokerPage},
	},
	"POST /api/v2/machine-login-lookups": {
		{Name: "a code no machine login has", Change: brokerRefuses(http.MethodPost, "/v1/machine-logins/lookup", "NO_SUCH_CODE", http.StatusNotFound), Code: apicode.NoSuchCode},
	},
	"GET /api/v2/machine-logins": {
		{Name: "Dispatch's own account, which the broker does not list", Change: brokerRefuses(http.MethodGet, "/v1/launcher-credentials", "ACCOUNT_NOT_LISTED", http.StatusForbidden), Code: apicode.AccountNotListed},
	},
	"DELETE /api/v2/machine-logins/{id}": {
		{Name: "a machine login the caller did not approve", Change: brokerRefuses(http.MethodPost, "/v1/launcher-credentials/{id}/revoke-by-approver", "NOT_APPROVER", http.StatusForbidden), Code: apicode.NotApprover},
	},
	"GET /api/v2/me/grants": {
		{Name: "the broker's refusal of the approver", Change: brokerRefuses(http.MethodGet, "/v1/grants", "APPROVER_REQUIRED", http.StatusBadRequest), Code: apicode.ApproverRequired},
		{Name: "the broker's refusal of the person", Change: brokerRefuses(http.MethodGet, "/v1/person-signins", "PERSON_REQUIRED", http.StatusBadRequest), Code: apicode.PersonRequired},
	},
	"DELETE /api/v2/me/grants/{id}": {
		{Name: "a grant the broker saw move", Change: brokerRefuses(http.MethodPost, "/v1/grants/{grant}/revoke-by-approver", "GRANT_MOVING", http.StatusConflict), Code: apicode.GrantMoving},
	},
	"GET /api/v2/me/signins": {
		{Name: "the broker's refusal of the person", Change: brokerRefuses(http.MethodGet, "/v1/person-signins", "PERSON_REQUIRED", http.StatusBadRequest), Code: apicode.PersonRequired},
	},
	"DELETE /api/v2/me/signins/{id}": {
		{Name: "a sign-in id the broker refuses", Change: brokerRefuses(http.MethodPost, "/v1/person-signins/{id}/revoke", "SIGNIN_ID_INPUT", http.StatusBadRequest), Code: apicode.SigninIDInput},
		{Name: "Dispatch's own account, past the broker's rate", Change: brokerRefuses(http.MethodPost, "/v1/person-signins/{id}/revoke", "RATE_LIMITED", http.StatusTooManyRequests), Code: apicode.RateLimited},
	},
	"POST /api/v2/session-moves": {
		{Name: "a body that is no JSON", Change: refusalAsUpload, Code: apicode.JSONContentType},
		{Name: "a sandbox_uid that is no string", Change: refusalBody("sandbox_uid", 1), Code: apicode.InvalidJSON},
		{Name: "a body past its byte bound", Change: refusalBody("registration_proof", strings.Repeat("a", contracts.JSONRequestMaxBytes)), Code: apicode.RequestTooLarge},
	},
})

const callerNoBoxSession = "a session move is reserved by a session's own box sign-in token alone, the reservation a consumption needs, and no caller of these worlds presents one"

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/machine-login-lookups": {postCall: noObject},
	"POST /api/v2/me/agent-tokens":       {postCall: noObject},
	"POST /api/v2/session-moves":         {postCall: noObject},
	"POST /api/v2/session-moves/assign":  {postCall: noObject},
	"POST /api/v2/session-moves/consume": {postCall: noObject},
})

func credentialStateWithScopes(state string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		request.Body = map[string]any{"state": state, "scopes": []string{model.ScopePerson}}
		return request
	}
}

func refusalAsUpload(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	request.Body = apitest.TourUpload{Filename: "body.json", ContentType: "application/json", Content: []byte("{}")}
	return request
}
