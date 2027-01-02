//go:build testhooks

package requests_test

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cipherfake"
	"github.com/sjawhar/envoy/dispatchops/grants"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/brokercall"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/testcheckout"
)

var routesTheBrokersOperatorCallsToo = []string{
	"GET /v1/launcher-credentials",
	"GET /v1/person-signins",
	"POST /v1/launcher-credentials/{id}/revoke-by-approver",
	"POST /v1/person-signins/{id}/revoke",
}

func (r brokerReference) leaveOutWhatDispatchNeverGets(t *testing.T) {
	t.Helper()
	for _, route := range routesTheBrokersOperatorCallsToo {
		for _, member := range []string{"current", "hold_id", "message", "restore_gen"} {
			carried := "service_ended " + member
			if !r.Members[route][carried] {
				t.Errorf("%s no longer answers the broker's operator %s: take it out of this list", route, carried)
			}
			delete(r.Members[route], carried)
		}
	}
}

func TestTheBrokerCallsDeclareEveryRefusalTheBrokerAnswers(t *testing.T) {
	t.Parallel()
	reference := readBrokerReference(t)
	reference.leaveOutWhatDispatchNeverGets(t)
	calls := brokercall.Calls
	for _, mismatch := range brokerCallMismatches(reference.Refusals, calls) {
		t.Error(mismatch)
	}
	kept := brokerRefusalMembers()
	for _, mismatch := range brokerMemberMismatches(reference.Members, calls, kept) {
		t.Error(mismatch)
	}
	for _, call := range calls {
		for _, route := range call.Routes {
			t.Logf("%s: a refusal's members beside code and error: %q, and answer_id on every 4xx refusal",
				route, slices.Sorted(maps.Keys(reference.Members[route])))
		}
	}
	if !kept["answer_id"] {
		t.Errorf("brokerRefusalV2 carries %q, and no answer_id, which the broker adds to every 4xx refusal", slices.Sorted(maps.Keys(kept)))
	}
}

func brokerCallMismatches(answered map[string]map[string]bool, calls []brokercall.Call) []string {
	var mismatches []string
	for _, call := range calls {
		declared := map[string]bool{}
		for _, refusal := range call.Refusals {
			declared[fmt.Sprintf("%d %s", refusal.Code.Status(), refusal.Code.Name())] = true
		}
		for _, account := range brokercall.AccountRefusals {
			declared[fmt.Sprintf("%d %s", account.BrokerStatus, account.Refusal.Code.Name())] = true
		}
		if !call.Missing.Code.IsZero() {
			declared[fmt.Sprintf("%d %s", http.StatusNotFound, apicode.NotFound.Name())] = true
		}
		for _, route := range call.Routes {
			refusals, served := answered[route]
			if !served {
				mismatches = append(mismatches, route+": the broker's reference lists no such route")
				continue
			}
			for _, refusal := range slices.Sorted(maps.Keys(refusals)) {
				if !declared[refusal] {
					mismatches = append(mismatches, fmt.Sprintf("%s answers %s, which its call does not declare", route, refusal))
				}
			}
			for _, refusal := range slices.Sorted(maps.Keys(declared)) {
				if !refusals[refusal] {
					mismatches = append(mismatches, fmt.Sprintf("%s: its call declares %s, which the broker does not answer there", route, refusal))
				}
			}
		}
	}
	return mismatches
}

func brokerMemberMismatches(members map[string]map[string]bool, calls []brokercall.Call, kept map[string]bool) []string {
	var mismatches []string
	for _, call := range calls {
		for _, route := range call.Routes {
			for _, carried := range slices.Sorted(maps.Keys(members[route])) {
				code, member, _ := strings.Cut(carried, " ")
				if !kept[member] {
					mismatches = append(mismatches, fmt.Sprintf("%s answers %s with the member %s, which brokerRefusalV2 does not carry", route, code, member))
				}
			}
		}
	}
	return mismatches
}

func brokerRefusalMembers() map[string]bool {
	members := map[string]bool{}
	typ := reflect.TypeFor[brokercall.BrokerRefusalV2]()
	for i := range typ.NumField() {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		if name != "code" && name != "error" {
			members[name] = true
		}
	}
	return members
}

type brokerReference struct {
	Refusals map[string]map[string]bool
	Members  map[string]map[string]bool
}

const brokerRefusalsFile = "packages/envoy/cmd/cipher-refgen/testdata/refusals.json"

func readBrokerReference(t *testing.T) brokerReference {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(testcheckout.RepositoryRoot(t), filepath.FromSlash(brokerRefusalsFile)))
	if err != nil {
		t.Fatalf("read the broker's refusals: %v", err)
	}
	reference, err := decodeBrokerReference(data)
	if err != nil {
		t.Fatalf("read the broker's refusals in %s: %v", brokerRefusalsFile, err)
	}
	return reference
}

func decodeBrokerReference(data []byte) (brokerReference, error) {
	var printed struct {
		Routes map[string][]string            `json:"routes"`
		Bodies map[string]map[string][]string `json:"bodies"`
	}
	if err := json.Unmarshal(data, &printed); err != nil {
		return brokerReference{}, err
	}
	if len(printed.Routes) == 0 {
		return brokerReference{}, errors.New("it lists no route")
	}
	reference := brokerReference{
		Refusals: make(map[string]map[string]bool, len(printed.Routes)),
		Members:  make(map[string]map[string]bool),
	}
	for route, refusals := range printed.Routes {
		answered := make(map[string]bool, len(refusals))
		reference.Refusals[route] = answered
		var members map[string]bool
		for _, refusal := range refusals {
			status, code, ok := strings.Cut(refusal, " ")
			if !ok {
				return brokerReference{}, fmt.Errorf("%s: refusal %q has no status and code", route, refusal)
			}
			answered[status+" "+brokercall.CodeName(code)] = true
			for _, field := range printed.Bodies[route][code] {
				if field == "code" || field == "error" {
					continue
				}
				if members == nil {
					members = make(map[string]bool)
					reference.Members[route] = members
				}
				members[code+" "+field] = true
			}
		}
	}
	return reference, nil
}

func brokerRouteOf(patterns []string, called string) bool {
	method, path, _ := strings.Cut(called, " ")
	segments := strings.Split(path, "/")
	return slices.ContainsFunc(patterns, func(pattern string) bool {
		patternMethod, patternPath, _ := strings.Cut(pattern, " ")
		patternSegments := strings.Split(patternPath, "/")
		if patternMethod != method || len(patternSegments) != len(segments) {
			return false
		}
		for i, segment := range patternSegments {
			if !strings.HasPrefix(segment, "{") && segment != segments[i] {
				return false
			}
		}
		return true
	})
}

const (
	v1StandInForAnEndedList   = "/api/v1/credential-grants?approver=me"
	v1StandInForAnEndedRevoke = "/api/v1/credential-grants/grant1/revoke"
)

func TestTheBrokersRefusalIsTypedOnV2AndRelayedUnderItsOwnCodeOnV1(t *testing.T) {
	t.Parallel()
	broker := apitest.NewRefusingBroker(t)
	handler := testserver.NewCredentialTestHandler(t, broker.Server.URL)
	code := "ABCD-1234"
	for _, test := range []struct {
		name              string
		v2Route           string
		v2Path, v1Path    string
		v2Body, v1Body    any
		v1Method          string
		call              brokercall.Call
		status            int
		body              string
		retryAfter        string
		want              apicode.Code
		message           string
		members           map[string]any
		v1Code, v1Message string
	}{
		{
			name: "a grant list the broker refuses", v2Route: "GET /api/v2/credential-grants",
			v2Path: "/api/v2/credential-grants", v1Method: http.MethodGet, v1Path: "/api/v1/credential-grants?approver=me",
			call: brokercall.Grants, status: http.StatusBadRequest,
			body: `{"code":"APPROVER_IS_GROUP","error":"approver names a person, not a group","answer_id":"answer-1"}`,
			want: apicode.ApproverIsGroup, message: "the approver must be a person, not a group", members: map[string]any{"answer_id": "answer-1"},
		},
		{
			name: "Dispatch's own account, past the broker's rate, as a person's grants", v2Route: "GET /api/v2/me/grants",
			v2Path: "/api/v2/me/grants", v1Method: http.MethodGet, v1Path: "/api/v1/credential-grants?approver=me",
			call: grants.ListCredentials, status: http.StatusTooManyRequests, retryAfter: "7",
			body: `{"code":"RATE_LIMITED","error":"too many requests","answer_id":"answer-10"}`,
			want: apicode.RateLimited, message: "the secrets broker is limiting the calls Dispatch makes; try again in a minute",
			members: map[string]any{"answer_id": "answer-10"},
		},
		{
			name: "Dispatch's own token, expired", v2Route: "GET /api/v2/credential-grants",
			v2Path: "/api/v2/credential-grants", v1Method: http.MethodGet, v1Path: "/api/v1/credential-grants?approver=me",
			call: brokercall.Grants, status: http.StatusUnauthorized,
			body: `{"code":"ACCOUNT_TOKEN_EXPIRED","error":"the caller's identity token has expired","answer_id":"answer-2"}`,
			want: apicode.AccountTokenExpired, message: "the secrets broker refused Dispatch's own ServiceAccount token: it has expired",
			members: map[string]any{"answer_id": "answer-2"},
		},
		{
			name: "Dispatch's own pod, which an operator has ended", v2Route: "GET /api/v2/credential-grants",
			v2Path: "/api/v2/credential-grants", v1Method: http.MethodGet, v1Path: "/api/v1/credential-grants?approver=me",
			call: brokercall.Grants, status: http.StatusForbidden,
			body: `{"code":"service_ended","error":"the operator has ended the pod","answer_id":"answer-15"}`,
			want: apicode.ServiceEnded, message: "the secrets broker refused Dispatch's own ServiceAccount token: an operator has ended this pod of Dispatch or its account",
			members: map[string]any{"answer_id": "answer-15"},
		},
		{
			name: "a grant that keeps moving", v2Route: "DELETE /api/v2/credential-grants/{id}",
			v2Path: "/api/v2/credential-grants/grant1", v1Method: http.MethodPost, v1Path: "/api/v1/credential-grants/grant1/revoke",
			call: brokercall.RevokeGrant, status: http.StatusConflict,
			body:    `{"code":"GRANT_MOVING","error":"the grant moved while it was revoked; send it again","answer_id":"answer-3"}`,
			want:    apicode.GrantMoving,
			message: "the grant moved to another box each time the revoke read it, so nothing was revoked: run the same revoke again",
			members: map[string]any{"answer_id": "answer-3"},
		},
		{
			name: "a grant that keeps moving, as a person's grant", v2Route: "DELETE /api/v2/me/grants/{id}",
			v2Path: "/api/v2/me/grants/credential.11111111-1111-4111-8111-111111111111", v1Method: http.MethodPost, v1Path: "/api/v1/credential-grants/grant1/revoke",
			call: grants.EndCredential, status: http.StatusConflict,
			body:    `{"code":"GRANT_MOVING","error":"the grant moved while it was revoked; send it again","answer_id":"answer-3"}`,
			want:    apicode.GrantMoving,
			message: "the grant moved to another box each time the revoke read it, so nothing was revoked: run the same revoke again",
			members: map[string]any{"answer_id": "answer-3"},
		},
		{
			name: "a request list the broker refuses", v2Route: "GET /api/v2/credential-requests",
			v2Path: "/api/v2/credential-requests", v1Method: http.MethodGet, v1Path: "/api/v1/credential-requests?approver=me",
			call: brokercall.Pending, status: http.StatusBadRequest,
			body: `{"code":"STATE_INPUT","error":"state must be pending or expired","answer_id":"answer-4"}`,
			want: apicode.StateInput, message: `the state is "pending" or "expired", repeated to list both`, members: map[string]any{"answer_id": "answer-4"},
		},
		{
			name: "an approval of a secret request, its page kept", v2Route: "PUT /api/v2/credential-requests/{id}/state",
			v2Path: "/api/v2/credential-requests/rec1/state", v2Body: map[string]any{"state": "approved"},
			v1Method: http.MethodPost, v1Path: "/api/v1/credential-requests/rec1/approve",
			call: brokercall.Decision, status: http.StatusForbidden,
			body: `{"code":"DECIDE_ON_BROKER_PAGE","error":"decide it on the broker's page: https://secrets.example.com/approve/rec1",` +
				`"approve_url":"https://secrets.example.com/approve/rec1","answer_id":"answer-5"}`,
			want:    apicode.DecideOnBrokerPage,
			message: "a secret request is decided only on the secrets broker's own page, not through Dispatch",
			members: map[string]any{"approve_url": "https://secrets.example.com/approve/rec1", "answer_id": "answer-5"},
		},
		{
			name: "an approval of a secret request, its page kept, by PATCH", v2Route: "PATCH /api/v2/me/credential-requests/{id}",
			v2Path: "/api/v2/me/credential-requests/rec1", v2Body: map[string]any{"state": "approved"},
			v1Method: http.MethodPost, v1Path: "/api/v1/credential-requests/rec1/approve",
			call: brokercall.Decision, status: http.StatusForbidden,
			body: `{"code":"DECIDE_ON_BROKER_PAGE","error":"decide it on the broker's page: https://secrets.example.com/approve/rec1",` +
				`"approve_url":"https://secrets.example.com/approve/rec1","answer_id":"answer-5"}`,
			want:    apicode.DecideOnBrokerPage,
			message: "a secret request is decided only on the secrets broker's own page, not through Dispatch",
			members: map[string]any{"approve_url": "https://secrets.example.com/approve/rec1", "answer_id": "answer-5"},
		},
		{
			name: "a deny whose code's lookup the broker refuses", v2Route: "PUT /api/v2/credential-requests/{id}/state",
			v2Path: "/api/v2/credential-requests/rec1/state", v2Body: map[string]any{"state": "denied", "code": code},
			v1Method: http.MethodPost, v1Path: "/api/v1/credential-requests/rec1/deny", v1Body: map[string]any{"code": code},
			call: brokercall.MachineLookup, status: http.StatusBadRequest,
			body: `{"code":"INVALID_LOOKUP","error":"body must be one valid JSON object","answer_id":"answer-6"}`,
			want: apicode.InvalidLookup, message: "the machine login lookup is not one the secrets broker accepts",
			members: map[string]any{"answer_id": "answer-6"},
		},
		{
			name: "a deny whose code's lookup the broker refuses, by PATCH", v2Route: "PATCH /api/v2/me/credential-requests/{id}",
			v2Path: "/api/v2/me/credential-requests/rec1", v2Body: map[string]any{"state": "denied", "code": code},
			v1Method: http.MethodPost, v1Path: "/api/v1/credential-requests/rec1/deny", v1Body: map[string]any{"code": code},
			call: brokercall.MachineLookup, status: http.StatusForbidden,
			body: `{"code":"BROWSER_SIGN_IN_REQUIRED","error":"this box sign-in is confirmed in a browser","answer_id":"answer-6"}`,
			want: apicode.BrowserSignInRequired, message: "sign in to Dispatch in a browser to confirm or deny this box sign-in",
			members: map[string]any{"answer_id": "answer-6"},
		},
		{
			name: "a dismissal of a request still pending", v2Route: "PUT /api/v2/credential-requests/{id}/state",
			v2Path: "/api/v2/credential-requests/rec1/state", v2Body: map[string]any{"state": "dismissed"},
			v1Method: http.MethodPost, v1Path: "/api/v1/credential-requests/rec1/dismiss",
			call: brokercall.Dismissal, status: http.StatusConflict,
			body: `{"code":"RECORD_PENDING","error":"the request can still be decided","answer_id":"answer-7"}`,
			want: apicode.RecordPending, message: "this credential request is still pending, so it cannot be dismissed",
			members: map[string]any{"answer_id": "answer-7"},
		},
		{
			name: "a dismissal of a request still pending, by PATCH", v2Route: "PATCH /api/v2/me/credential-requests/{id}",
			v2Path: "/api/v2/me/credential-requests/rec1", v2Body: map[string]any{"state": "dismissed"},
			v1Method: http.MethodPost, v1Path: "/api/v1/credential-requests/rec1/dismiss",
			call: brokercall.Dismissal, status: http.StatusConflict,
			body: `{"code":"RECORD_PENDING","error":"the request can still be decided","answer_id":"answer-7"}`,
			want: apicode.RecordPending, message: "this credential request is still pending, so it cannot be dismissed",
			members: map[string]any{"answer_id": "answer-7"},
		},
		{
			name: "a code no machine login has", v2Route: "POST /api/v2/machine-login-lookups",
			v2Path: "/api/v2/machine-login-lookups", v2Body: map[string]any{"code": code},
			v1Method: http.MethodPost, v1Path: "/api/v1/credential-requests/machine-lookup", v1Body: map[string]any{"code": code},
			call: brokercall.MachineLookup, status: http.StatusNotFound,
			body: `{"code":"NO_SUCH_CODE","error":"no login waits on that code","answer_id":"answer-8"}`,
			want: apicode.NoSuchCode, message: "no pending machine login has this code", members: map[string]any{"answer_id": "answer-8"},
		},
		{
			name: "a machine-login list the broker fails, a 5xx carrying no answer_id", v2Route: "GET /api/v2/machine-logins",
			v2Path: "/api/v2/machine-logins", v1Method: http.MethodGet, v1Path: v1StandInForAnEndedList,
			call: brokercall.MachineLogins, status: http.StatusInternalServerError,
			body: `{"code":"INTERNAL","error":"list launcher credentials failed"}`,
			want: apicode.InternalError, message: "the secrets broker failed while it answered this call",
		},
		{
			name: "a machine login the caller did not approve", v2Route: "DELETE /api/v2/machine-logins/{id}",
			v2Path: "/api/v2/machine-logins/cred1", v1Method: http.MethodPost, v1Path: v1StandInForAnEndedRevoke,
			call: brokercall.RevokeMachineLogin, status: http.StatusForbidden,
			body: `{"code":"NOT_APPROVER","error":"not the approver of this machine login","answer_id":"answer-9"}`,
			want: apicode.NotApprover, message: "you may not decide or manage this credential record", members: map[string]any{"answer_id": "answer-9"},
		},
		{
			name: "a machine login the caller did not approve, as a person's grant", v2Route: "DELETE /api/v2/me/grants/{id}",
			v2Path: "/api/v2/me/grants/machine_login.22222222-2222-4222-8222-222222222222", v1Method: http.MethodPost, v1Path: v1StandInForAnEndedRevoke,
			call: grants.EndMachineLogin, status: http.StatusForbidden,
			body: `{"code":"NOT_APPROVER","error":"not the approver of this machine login","answer_id":"answer-9"}`,
			want: apicode.NotApprover, message: "you may not decide or manage this credential record", members: map[string]any{"answer_id": "answer-9"},
		},
		{
			name: "Dispatch's own account, past the broker's rate", v2Route: "GET /api/v2/me/signins",
			v2Path: "/api/v2/me/signins", v1Method: http.MethodGet, v1Path: v1StandInForAnEndedList,
			call: brokercall.SignIns, status: http.StatusTooManyRequests, retryAfter: "7",
			body: `{"code":"RATE_LIMITED","error":"too many requests","answer_id":"answer-10"}`,
			want: apicode.RateLimited, message: "the secrets broker is limiting the calls Dispatch makes; try again in a minute",
			members: map[string]any{"answer_id": "answer-10"},
		},
		{
			name: "a sign-in of anyone else's", v2Route: "DELETE /api/v2/me/signins/{id}",
			v2Path: "/api/v2/me/signins/signin1", v1Method: http.MethodPost, v1Path: v1StandInForAnEndedRevoke,
			call: brokercall.RevokeSignIn, status: http.StatusNotFound,
			body: `{"code":"NOT_FOUND","error":"no sign-in of that person has that id","answer_id":"answer-11"}`,
			want: apicode.SigninNotFound, message: "the secrets broker holds no sign-in with this id", members: map[string]any{"answer_id": "answer-11"},
			v1Code: "NOT_FOUND", v1Message: "the secrets broker holds no record with this id",
		},
		{
			name: "a sign-in of anyone else's, as a person's grant", v2Route: "DELETE /api/v2/me/grants/{id}",
			v2Path: "/api/v2/me/grants/sign_in.33333333-3333-4333-8333-333333333333", v1Method: http.MethodPost, v1Path: v1StandInForAnEndedRevoke,
			call: grants.EndSignIn, status: http.StatusNotFound,
			body: `{"code":"NOT_FOUND","error":"no sign-in of that person has that id","answer_id":"answer-11"}`,
			want: apicode.CredentialGrantNotFound, message: "the secrets broker holds no credential grant with this id", members: map[string]any{"answer_id": "answer-11"},
			v1Code: "NOT_FOUND", v1Message: "the secrets broker holds no record with this id",
		},
		{
			name: "a code the call does not declare", v2Route: "DELETE /api/v2/credential-grants/{id}",
			v2Path: "/api/v2/credential-grants/grant1", v1Method: http.MethodPost, v1Path: "/api/v1/credential-grants/grant1/revoke",
			call: brokercall.RevokeGrant, status: http.StatusConflict,
			body:    `{"code":"GRANT_SHIFTING","error":"a code a newer broker answers","answer_id":"answer-12"}`,
			want:    apicode.AgentSecretsRefusalUndeclared,
			message: "the secrets broker answered 409 GRANT_SHIFTING", members: map[string]any{"answer_id": "answer-12"},
			v1Code: "GRANT_SHIFTING",
		},
		{
			name: "a declared code at a status the call does not declare", v2Route: "DELETE /api/v2/machine-logins/{id}",
			v2Path: "/api/v2/machine-logins/cred1", v1Method: http.MethodPost, v1Path: v1StandInForAnEndedRevoke,
			call: brokercall.RevokeMachineLogin, status: http.StatusConflict,
			body: `{"code":"NOT_APPROVER","error":"not the approver","answer_id":"answer-13"}`,
			want: apicode.AgentSecretsRefusalUndeclared, message: "the secrets broker answered 409 NOT_APPROVER",
			members: map[string]any{"answer_id": "answer-13"}, v1Code: "NOT_APPROVER",
		},
		{
			name: "a refusal of Dispatch's token at a status the call does not declare", v2Route: "POST /api/v2/machine-login-lookups",
			v2Path: "/api/v2/machine-login-lookups", v2Body: map[string]any{"code": code},
			v1Method: http.MethodPost, v1Path: "/api/v1/credential-requests/machine-lookup", v1Body: map[string]any{"code": code},
			call: brokercall.MachineLookup, status: http.StatusUnauthorized,
			body:    `{"code":"ACCOUNT_NOT_LISTED","error":"this account is not in BROKER_API_ACCOUNTS","answer_id":"answer-14"}`,
			want:    apicode.AgentSecretsRefusalUndeclared,
			message: "the secrets broker answered 401 ACCOUNT_NOT_LISTED",
			members: map[string]any{"answer_id": "answer-14"}, v1Code: "ACCOUNT_NOT_LISTED",
		},
		{
			name: "an answer that names no code", v2Route: "GET /api/v2/me/signins",
			v2Path: "/api/v2/me/signins", v1Method: http.MethodGet, v1Path: v1StandInForAnEndedList,
			call: brokercall.SignIns, status: http.StatusBadGateway,
			body: `<html>502 Bad Gateway</html>`,
			want: apicode.AgentSecretsRefusalUndeclared, message: "the secrets broker answered 502 naming no code",
			v1Code: "AGENT_SECRETS_UNAVAILABLE", v1Message: "the secrets broker returned an unreadable error",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			method, _, _ := strings.Cut(test.v2Route, " ")
			broker.Refuse(test.status, test.body, test.retryAfter)
			v2 := apitest.DispatchRequest(t, handler, method, test.v2Path, bodyOrEmpty(test.v2Body), "alice")
			if calls := broker.Calls(); len(calls) == 0 || !brokerRouteOf(test.call.Routes, calls[0]) {
				t.Fatalf("%s %s called the broker at %q, want first a call of %q", method, test.v2Path, calls, test.call.Routes)
			}
			var answered map[string]any
			if err := json.Unmarshal(v2.Body.Bytes(), &answered); err != nil {
				t.Fatalf("%s %s answered %d %s, which is no JSON object: %v", method, test.v2Path, v2.Code, v2.Body.String(), err)
			}
			want := map[string]any{"code": test.want.Name(), "error": test.message}
			maps.Copy(want, test.members)
			maps.Copy(want, problemHeader(test.want, test.message))
			if v2.Code != test.want.Status() || !maps.Equal(answered, want) {
				t.Fatalf("%s %s answered %d %s, want %d %v", method, test.v2Path, v2.Code, v2.Body.String(), test.want.Status(), want)
			}
			if contentType := v2.Header().Get("Content-Type"); contentType != apirefusal.ProblemContentType {
				t.Errorf("%s %s answered under %q, want %s", method, test.v2Path, contentType, apirefusal.ProblemContentType)
			}
			if retryAfter := v2.Header().Get("Retry-After"); retryAfter != test.retryAfter {
				t.Errorf("%s %s answered Retry-After %q, want the broker's %q", method, test.v2Path, retryAfter, test.retryAfter)
			}

			broker.Refuse(test.status, test.body, test.retryAfter)
			v1 := apitest.DispatchRequest(t, handler, test.v1Method, test.v1Path, bodyOrEmpty(test.v1Body), "alice")
			var relayed map[string]any
			if err := json.Unmarshal(v1.Body.Bytes(), &relayed); err != nil {
				t.Fatalf("%s %s answered %d %s, which is no JSON object: %v", test.v1Method, test.v1Path, v1.Code, v1.Body.String(), err)
			}
			wantV1 := map[string]any{"code": cmp.Or(test.v1Code, test.want.Name()), "error": cmp.Or(test.v1Message, test.message)}
			maps.Copy(wantV1, test.members)
			if v1.Code != test.status || !maps.Equal(relayed, wantV1) {
				t.Fatalf("%s %s answered %d %s, want the broker's status %d with %v", test.v1Method, test.v1Path, v1.Code, v1.Body.String(), test.status, wantV1)
			}
		})
	}
}

func TestAV2CredentialRouteAnswersTheBrokersKeySetOutageWithItsRetryAfter(t *testing.T) {
	t.Parallel()
	outage := cipherfake.KeySetOutage("90")
	var brokerBody map[string]any
	if err := json.Unmarshal([]byte(outage.Body), &brokerBody); err != nil || brokerBody["code"] != apicode.IssuerUnavailable.Name() {
		t.Fatalf("the broker's captured outage %s is no JSON object naming %s: %v", outage.Body, apicode.IssuerUnavailable.Name(), err)
	}
	broker := apitest.NewRefusingBroker(t)
	handler := testserver.NewCredentialTestHandler(t, broker.Server.URL)
	code := "ABCD-1234"
	for _, test := range []struct {
		name, v2Route, path string
		body                any
		call                brokercall.Call
	}{
		{"the grant list", "GET /api/v2/credential-grants", "/api/v2/credential-grants", nil, brokercall.Grants},
		{"a grant's revoke", "DELETE /api/v2/credential-grants/{id}", "/api/v2/credential-grants/grant1", nil, brokercall.RevokeGrant},
		{"the request list", "GET /api/v2/credential-requests", "/api/v2/credential-requests", nil, brokercall.Pending},
		{
			"an approval", "PUT /api/v2/credential-requests/{id}/state", "/api/v2/credential-requests/rec1/state",
			map[string]any{"state": "approved"}, brokercall.Decision,
		},
		{
			"an approval, by PATCH", "PATCH /api/v2/me/credential-requests/{id}", "/api/v2/me/credential-requests/rec1",
			map[string]any{"state": "approved"}, brokercall.Decision,
		},
		{
			"a deny whose code is looked up first", "PUT /api/v2/credential-requests/{id}/state", "/api/v2/credential-requests/rec1/state",
			map[string]any{"state": "denied", "code": code}, brokercall.MachineLookup,
		},
		{
			"a deny whose code is looked up first, by PATCH", "PATCH /api/v2/me/credential-requests/{id}", "/api/v2/me/credential-requests/rec1",
			map[string]any{"state": "denied", "code": code}, brokercall.MachineLookup,
		},
		{
			"a dismissal", "PUT /api/v2/credential-requests/{id}/state", "/api/v2/credential-requests/rec1/state",
			map[string]any{"state": "dismissed"}, brokercall.Dismissal,
		},
		{
			"a dismissal, by PATCH", "PATCH /api/v2/me/credential-requests/{id}", "/api/v2/me/credential-requests/rec1",
			map[string]any{"state": "dismissed"}, brokercall.Dismissal,
		},
		{"a machine-login lookup", "POST /api/v2/machine-login-lookups", "/api/v2/machine-login-lookups", map[string]any{"code": code}, brokercall.MachineLookup},
		{"the machine-login list", "GET /api/v2/machine-logins", "/api/v2/machine-logins", nil, brokercall.MachineLogins},
		{"a machine login's revoke", "DELETE /api/v2/machine-logins/{id}", "/api/v2/machine-logins/cred1", nil, brokercall.RevokeMachineLogin},
		{"a page of the caller's requests", "GET /api/v2/me/credential-requests", "/api/v2/me/credential-requests", nil, brokercall.PendingPage},
		{"the count of the caller's requests", "GET /api/v2/me/credential-requests", "/api/v2/me/credential-requests?limit=0", nil, brokercall.PendingCount},
		{"the list of a person's grants", "GET /api/v2/me/grants", "/api/v2/me/grants", nil, grants.ListCredentials},
		{"the end of a person's grant", "DELETE /api/v2/me/grants/{id}", "/api/v2/me/grants/credential.11111111-1111-4111-8111-111111111111", nil, grants.EndCredential},
		{"the sign-in list", "GET /api/v2/me/signins", "/api/v2/me/signins", nil, brokercall.SignIns},
		{"a sign-in's revoke", "DELETE /api/v2/me/signins/{id}", "/api/v2/me/signins/signin1", nil, brokercall.RevokeSignIn},
	} {
		t.Run(test.name, func(t *testing.T) {
			method, _, _ := strings.Cut(test.v2Route, " ")
			broker.Refuse(outage.Status, outage.Body, outage.RetryAfter)
			v2 := apitest.DispatchRequest(t, handler, method, test.path, bodyOrEmpty(test.body), "alice")
			if calls := broker.Calls(); len(calls) == 0 || !brokerRouteOf(test.call.Routes, calls[0]) {
				t.Fatalf("%s %s called the broker at %q, want first a call of %q", method, test.path, calls, test.call.Routes)
			}
			var answered dispatchwire.Problem
			_ = json.Unmarshal(v2.Body.Bytes(), &answered)
			message := brokercall.FixedMessages[apicode.IssuerUnavailable]
			want := dispatchwire.Problem{
				Type: dispatchwire.ProblemType(apicode.IssuerUnavailable.Name()), Title: http.StatusText(outage.Status), Status: outage.Status,
				Detail: message, Code: apicode.IssuerUnavailable.Name(), Error: message,
			}
			if retryAfter := v2.Header().Get("Retry-After"); v2.Code != outage.Status || retryAfter != outage.RetryAfter ||
				v2.Header().Get("Content-Type") != apirefusal.ProblemContentType || !reflect.DeepEqual(answered, want) {
				t.Fatalf("%s %s answered %d, Retry-After %q, %s; want the broker's %d with its Retry-After %q and the problem %+v",
					method, test.path, v2.Code, retryAfter, v2.Body.String(), outage.Status, outage.RetryAfter, want)
			}
		})
	}
}

func bodyOrEmpty(body any) any {
	if body == nil {
		return map[string]any{}
	}
	return body
}

func problemHeader(code apicode.Code, message string) map[string]any {
	return map[string]any{
		"type": dispatchwire.ProblemType(code.Name()), "title": code.Title(), "status": float64(code.Status()), "detail": message,
	}
}
