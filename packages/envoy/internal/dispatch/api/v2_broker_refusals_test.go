package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/api/unreadablekeysettest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

var v2BrokerCalls = map[string][]brokerCall{
	"GET /api/v2/credential-grants":              {brokerGrantsCall},
	"DELETE /api/v2/credential-grants/{id}":      {brokerRevokeGrantCall},
	"GET /api/v2/credential-requests":            {brokerPendingCall},
	"PUT /api/v2/credential-requests/{id}/state": {brokerDecisionCall, brokerDismissalCall, brokerLookupCall},
	"POST /api/v2/machine-login-lookups":         {brokerLookupCall},
	"GET /api/v2/machine-logins":                 {brokerMachineLoginsCall},
	"DELETE /api/v2/machine-logins/{id}":         {brokerRevokeMachineLoginCall},
	"GET /api/v2/me/signins":                     {brokerSignInsCall},
	"DELETE /api/v2/me/signins/{id}":             {brokerRevokeSignInCall},
}

func TestTheBrokerCallsDeclareEveryRefusalTheBrokerAnswers(t *testing.T) {
	t.Parallel()
	reference := readBrokerReference(t)
	var calls []brokerCall
	for _, route := range slices.Sorted(maps.Keys(v2BrokerCalls)) {
		for _, call := range v2BrokerCalls[route] {
			if !slices.ContainsFunc(calls, func(listed brokerCall) bool { return slices.Equal(listed.Routes, call.Routes) }) {
				calls = append(calls, call)
			}
		}
	}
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
<<<<<<< ours

	t.Run("every /api/v2 route that relays to the broker is listed", func(t *testing.T) {
		var relaying []string
		for _, route := range servedAt(apiV2, (&server{deps: everyRouteDeps()}).routes()) {
			if slices.Contains(route.Refusals, brokerUnconfiguredRefusal) {
				relaying = append(relaying, route.Method+" "+route.Pattern)
			}
		}
		slices.Sort(relaying)
		if listed := slices.Sorted(maps.Keys(v2BrokerCalls)); !slices.Equal(relaying, listed) {
			t.Fatalf("the /api/v2 routes that relay to the broker are %q, and v2BrokerCalls lists %q", relaying, listed)
		}
	})

	t.Run("a code the broker adds, one it renames and one it moves fail it", func(t *testing.T) {
		route := brokerRevokeGrantCall.Routes[0]
		changed := map[string]bool{"418 GRANT_TEAPOT": true, "409 GRANT_SHIFTING": true, "403 ACCOUNT_TOKEN_EXPIRED": true}
		for refusal := range reference.Refusals[route] {
			if refusal != "409 GRANT_MOVING" && refusal != "401 ACCOUNT_TOKEN_EXPIRED" {
				changed[refusal] = true
			}
		}
		mismatches := brokerCallMismatches(map[string]map[string]bool{route: changed}, []brokerCall{brokerRevokeGrantCall})
		want := []string{"418 GRANT_TEAPOT", "409 GRANT_SHIFTING", "409 GRANT_MOVING", "403 ACCOUNT_TOKEN_EXPIRED", "401 ACCOUNT_TOKEN_EXPIRED"}
		for _, refusal := range want {
			if !slices.ContainsFunc(mismatches, func(mismatch string) bool { return strings.Contains(mismatch, refusal) }) {
				t.Errorf("mismatches %q name no %s", mismatches, refusal)
			}
		}
		if len(mismatches) != len(want) {
			t.Fatalf("a broker that adds 418 GRANT_TEAPOT, renames GRANT_MOVING to GRANT_SHIFTING and answers "+
				"ACCOUNT_TOKEN_EXPIRED at 403: mismatches %q, want one for each of %q", mismatches, want)
		}
	})

	t.Run("a member the broker adds to a refusal fails it", func(t *testing.T) {
		route := brokerDecisionCall.Routes[0]
		members := map[string]map[string]bool{route: {"DECIDE_ON_BROKER_PAGE approve_url": true, "DECIDE_ON_BROKER_PAGE page_title": true}}
		mismatches := brokerMemberMismatches(members, []brokerCall{brokerDecisionCall}, kept)
		if len(mismatches) != 1 || !strings.Contains(mismatches[0], "page_title") {
			t.Fatalf("a DECIDE_ON_BROKER_PAGE carrying page_title beside approve_url: mismatches %q, want page_title alone", mismatches)
		}
	})
||||||| base

	t.Run("every /api/v2 route that relays to the broker is listed", func(t *testing.T) {
		var relaying []string
		for _, route := range servedAt(apiV2, (&server{deps: Deps{TestHooksEnabled: true}}).routes()) {
			if slices.Contains(route.Refusals, brokerUnconfiguredRefusal) {
				relaying = append(relaying, route.Method+" "+route.Pattern)
			}
		}
		slices.Sort(relaying)
		if listed := slices.Sorted(maps.Keys(v2BrokerCalls)); !slices.Equal(relaying, listed) {
			t.Fatalf("the /api/v2 routes that relay to the broker are %q, and v2BrokerCalls lists %q", relaying, listed)
		}
	})

	t.Run("a code the broker adds, one it renames and one it moves fail it", func(t *testing.T) {
		route := brokerRevokeGrantCall.Routes[0]
		changed := map[string]bool{"418 GRANT_TEAPOT": true, "409 GRANT_SHIFTING": true, "403 ACCOUNT_TOKEN_EXPIRED": true}
		for refusal := range reference.Refusals[route] {
			if refusal != "409 GRANT_MOVING" && refusal != "401 ACCOUNT_TOKEN_EXPIRED" {
				changed[refusal] = true
			}
		}
		mismatches := brokerCallMismatches(map[string]map[string]bool{route: changed}, []brokerCall{brokerRevokeGrantCall})
		want := []string{"418 GRANT_TEAPOT", "409 GRANT_SHIFTING", "409 GRANT_MOVING", "403 ACCOUNT_TOKEN_EXPIRED", "401 ACCOUNT_TOKEN_EXPIRED"}
		for _, refusal := range want {
			if !slices.ContainsFunc(mismatches, func(mismatch string) bool { return strings.Contains(mismatch, refusal) }) {
				t.Errorf("mismatches %q name no %s", mismatches, refusal)
			}
		}
		if len(mismatches) != len(want) {
			t.Fatalf("a broker that adds 418 GRANT_TEAPOT, renames GRANT_MOVING to GRANT_SHIFTING and answers "+
				"ACCOUNT_TOKEN_EXPIRED at 403: mismatches %q, want one for each of %q", mismatches, want)
		}
	})

	t.Run("a member the broker adds to a refusal fails it", func(t *testing.T) {
		route := brokerDecisionCall.Routes[0]
		members := map[string]map[string]bool{route: {"DECIDE_ON_BROKER_PAGE approve_url": true, "DECIDE_ON_BROKER_PAGE page_title": true}}
		mismatches := brokerMemberMismatches(members, []brokerCall{brokerDecisionCall}, kept)
		if len(mismatches) != 1 || !strings.Contains(mismatches[0], "page_title") {
			t.Fatalf("a DECIDE_ON_BROKER_PAGE carrying page_title beside approve_url: mismatches %q, want page_title alone", mismatches)
		}
	})
=======
>>>>>>> theirs
}

func brokerCallMismatches(answered map[string]map[string]bool, calls []brokerCall) []string {
	var mismatches []string
	for _, call := range calls {
		declared := map[string]bool{}
		for _, refusal := range call.Refusals {
			declared[fmt.Sprintf("%d %s", refusal.Code.Status(), refusal.Code.Name())] = true
		}
		for _, account := range brokerAccountRefusals {
			declared[fmt.Sprintf("%d %s", account.BrokerStatus, account.Refusal.Code.Name())] = true
		}
		if !call.Missing.Code.IsZero() {
			declared[fmt.Sprintf("%d %s", http.StatusNotFound, brokerNotFoundCode)] = true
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

func brokerMemberMismatches(members map[string]map[string]bool, calls []brokerCall, kept map[string]bool) []string {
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
	typ := reflect.TypeFor[brokerRefusalV2]()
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
	data, err := os.ReadFile(filepath.Join(repositoryRoot(t), filepath.FromSlash(brokerRefusalsFile)))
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
		Routes map[string][]string `json:"routes"`
		Bodies map[string][]string `json:"bodies"`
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
			answered[refusal] = true
			_, code, ok := strings.Cut(refusal, " ")
			if !ok {
				return brokerReference{}, fmt.Errorf("%s: refusal %q has no status and code", route, refusal)
			}
			for _, field := range printed.Bodies[code] {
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

type refusingBroker struct {
	server     *httptest.Server
	mu         sync.Mutex
	status     int
	body       string
	retryAfter string
	called     []string
}

func newRefusingBroker(t *testing.T) *refusingBroker {
	t.Helper()
	broker := &refusingBroker{}
	broker.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		broker.mu.Lock()
		broker.called = append(broker.called, r.Method+" "+r.URL.Path)
		status, body, retryAfter := broker.status, broker.body, broker.retryAfter
		broker.mu.Unlock()
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	testcleanup.Add(t, broker.server.Close)
	return broker
}

func (b *refusingBroker) refuse(status int, body, retryAfter string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.status, b.body, b.retryAfter, b.called = status, body, retryAfter, nil
}

func (b *refusingBroker) calls() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.called)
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

func TestTheBrokersRefusalIsTypedOnV2AndRelayedVerbatimOnV1(t *testing.T) {
	t.Parallel()
	broker := newRefusingBroker(t)
	handler := newCredentialTestHandler(t, broker.server.URL)
<<<<<<< ours
	operations := map[string]apiRoute{}
	for _, route := range servedAt(apiV2, (&server{deps: everyRouteDeps()}).routes()) {
		operations[route.Method+" "+route.Pattern] = route
	}
||||||| base
	operations := map[string]apiRoute{}
	for _, route := range servedAt(apiV2, (&server{deps: Deps{TestHooksEnabled: true}}).routes()) {
		operations[route.Method+" "+route.Pattern] = route
	}
=======
>>>>>>> theirs
	code := "ABCD-1234"
	for _, test := range []struct {
		name           string
		v2Route        string
		v2Path, v1Path string
		v2Body, v1Body any
		v1Method       string
		call           brokerCall
		status         int
		body           string
		retryAfter     string
		want           apicode.Code
		message        string
		members        map[string]any
	}{
		{
			name: "a grant list the broker refuses", v2Route: "GET /api/v2/credential-grants",
			v2Path: "/api/v2/credential-grants", v1Method: http.MethodGet, v1Path: "/api/v1/credential-grants?approver=me",
			call: brokerGrantsCall, status: http.StatusBadRequest,
			body: `{"code":"APPROVER_IS_GROUP","error":"approver names a person, not a group","answer_id":"answer-1"}`,
			want: apicode.ApproverIsGroup, message: "approver names a person, not a group", members: map[string]any{"answer_id": "answer-1"},
		},
		{
			name: "Dispatch's own token, expired", v2Route: "GET /api/v2/credential-grants",
			v2Path: "/api/v2/credential-grants", v1Method: http.MethodGet, v1Path: "/api/v1/credential-grants?approver=me",
			call: brokerGrantsCall, status: http.StatusUnauthorized,
			body: `{"code":"ACCOUNT_TOKEN_EXPIRED","error":"the caller's identity token has expired","answer_id":"answer-2"}`,
			want: apicode.AccountTokenExpired, message: "the caller's identity token has expired", members: map[string]any{"answer_id": "answer-2"},
		},
		{
			name: "a grant that keeps moving", v2Route: "DELETE /api/v2/credential-grants/{id}",
			v2Path: "/api/v2/credential-grants/grant1", v1Method: http.MethodPost, v1Path: "/api/v1/credential-grants/grant1/revoke",
			call: brokerRevokeGrantCall, status: http.StatusConflict,
			body: `{"code":"GRANT_MOVING","error":"the grant moved while it was revoked; send it again","answer_id":"answer-3"}`,
			want: apicode.GrantMoving, message: "the grant moved while it was revoked; send it again", members: map[string]any{"answer_id": "answer-3"},
		},
		{
			name: "a request list the broker refuses", v2Route: "GET /api/v2/credential-requests",
			v2Path: "/api/v2/credential-requests", v1Method: http.MethodGet, v1Path: "/api/v1/credential-requests?approver=me",
			call: brokerPendingCall, status: http.StatusBadRequest,
			body: `{"code":"STATE_INPUT","error":"state is \"pending\" or \"expired\"","answer_id":"answer-4"}`,
			want: apicode.StateInput, message: `state is "pending" or "expired"`, members: map[string]any{"answer_id": "answer-4"},
		},
		{
			name: "an approval of a secret request, its page kept", v2Route: "PUT /api/v2/credential-requests/{id}/state",
			v2Path: "/api/v2/credential-requests/rec1/state", v2Body: map[string]any{"state": "approved"},
			v1Method: http.MethodPost, v1Path: "/api/v1/credential-requests/rec1/approve",
			call: brokerDecisionCall, status: http.StatusForbidden,
			body: `{"code":"DECIDE_ON_BROKER_PAGE","error":"decide it on the broker's page: https://secrets.example.com/approve/rec1",` +
				`"approve_url":"https://secrets.example.com/approve/rec1","answer_id":"answer-5"}`,
			want: apicode.DecideOnBrokerPage, message: "decide it on the broker's page: https://secrets.example.com/approve/rec1",
			members: map[string]any{"approve_url": "https://secrets.example.com/approve/rec1", "answer_id": "answer-5"},
		},
		{
			name: "a deny whose code's lookup the broker refuses", v2Route: "PUT /api/v2/credential-requests/{id}/state",
			v2Path: "/api/v2/credential-requests/rec1/state", v2Body: map[string]any{"state": "denied", "code": code},
			v1Method: http.MethodPost, v1Path: "/api/v1/credential-requests/rec1/deny", v1Body: map[string]any{"code": code},
			call: brokerLookupCall, status: http.StatusBadRequest,
			body: `{"code":"INVALID_LOOKUP","error":"body must be one valid JSON object","answer_id":"answer-6"}`,
			want: apicode.InvalidLookup, message: "body must be one valid JSON object", members: map[string]any{"answer_id": "answer-6"},
		},
		{
			name: "a dismissal of a request still pending", v2Route: "PUT /api/v2/credential-requests/{id}/state",
			v2Path: "/api/v2/credential-requests/rec1/state", v2Body: map[string]any{"state": "dismissed"},
			v1Method: http.MethodPost, v1Path: "/api/v1/credential-requests/rec1/dismiss",
			call: brokerDismissalCall, status: http.StatusConflict,
			body: `{"code":"RECORD_PENDING","error":"the request can still be decided","answer_id":"answer-7"}`,
			want: apicode.RecordPending, message: "the request can still be decided", members: map[string]any{"answer_id": "answer-7"},
		},
		{
			name: "a code no machine login has", v2Route: "POST /api/v2/machine-login-lookups",
			v2Path: "/api/v2/machine-login-lookups", v2Body: map[string]any{"code": code},
			v1Method: http.MethodPost, v1Path: "/api/v1/credential-requests/machine-lookup", v1Body: map[string]any{"code": code},
			call: brokerLookupCall, status: http.StatusNotFound,
			body: `{"code":"NO_SUCH_CODE","error":"no pending machine login has this code","answer_id":"answer-8"}`,
			want: apicode.NoSuchCode, message: "no pending machine login has this code", members: map[string]any{"answer_id": "answer-8"},
		},
		{
			name: "a machine-login list the broker fails, a 5xx carrying no answer_id", v2Route: "GET /api/v2/machine-logins",
			v2Path: "/api/v2/machine-logins", v1Method: http.MethodGet, v1Path: "/api/v1/machine-logins",
			call: brokerMachineLoginsCall, status: http.StatusInternalServerError,
			body: `{"code":"INTERNAL","error":"list launcher credentials failed"}`,
			want: apicode.InternalError, message: "list launcher credentials failed",
		},
		{
			name: "a machine login the caller did not approve", v2Route: "DELETE /api/v2/machine-logins/{id}",
			v2Path: "/api/v2/machine-logins/cred1", v1Method: http.MethodPost, v1Path: "/api/v1/machine-logins/cred1/revoke",
			call: brokerRevokeMachineLoginCall, status: http.StatusForbidden,
			body: `{"code":"NOT_APPROVER","error":"not the approver of this machine login","answer_id":"answer-9"}`,
			want: apicode.NotApprover, message: "not the approver of this machine login", members: map[string]any{"answer_id": "answer-9"},
		},
		{
			name: "Dispatch's own account, past the broker's rate", v2Route: "GET /api/v2/me/signins",
			v2Path: "/api/v2/me/signins", v1Method: http.MethodGet, v1Path: "/api/v1/signins",
			call: brokerSignInsCall, status: http.StatusTooManyRequests, retryAfter: "7",
			body: `{"code":"RATE_LIMITED","error":"too many requests","answer_id":"answer-10"}`,
			want: apicode.RateLimited, message: "too many requests", members: map[string]any{"answer_id": "answer-10"},
		},
		{
			name: "a sign-in of anyone else's", v2Route: "DELETE /api/v2/me/signins/{id}",
			v2Path: "/api/v2/me/signins/signin1", v1Method: http.MethodPost, v1Path: "/api/v1/signins/signin1/revoke",
			call: brokerRevokeSignInCall, status: http.StatusNotFound,
			body: `{"code":"NOT_FOUND","error":"no sign-in of that person has that id","answer_id":"answer-11"}`,
			want: apicode.SigninNotFound, message: "no sign-in of that person has that id", members: map[string]any{"answer_id": "answer-11"},
		},
		{
			name: "a code the call does not declare", v2Route: "DELETE /api/v2/credential-grants/{id}",
			v2Path: "/api/v2/credential-grants/grant1", v1Method: http.MethodPost, v1Path: "/api/v1/credential-grants/grant1/revoke",
			call: brokerRevokeGrantCall, status: http.StatusConflict,
			body:    `{"code":"GRANT_SHIFTING","error":"a code a newer broker answers","answer_id":"answer-12"}`,
			want:    apicode.AgentSecretsRefusalUndeclared,
			message: "the secrets broker answered 409 GRANT_SHIFTING: a code a newer broker answers", members: map[string]any{"answer_id": "answer-12"},
		},
		{
			name: "a declared code at a status the call does not declare", v2Route: "DELETE /api/v2/machine-logins/{id}",
			v2Path: "/api/v2/machine-logins/cred1", v1Method: http.MethodPost, v1Path: "/api/v1/machine-logins/cred1/revoke",
			call: brokerRevokeMachineLoginCall, status: http.StatusConflict,
			body: `{"code":"NOT_APPROVER","error":"not the approver","answer_id":"answer-13"}`,
			want: apicode.AgentSecretsRefusalUndeclared, message: "the secrets broker answered 409 NOT_APPROVER: not the approver",
			members: map[string]any{"answer_id": "answer-13"},
		},
		{
			name: "a refusal of Dispatch's token at a status the call does not declare", v2Route: "POST /api/v2/machine-login-lookups",
			v2Path: "/api/v2/machine-login-lookups", v2Body: map[string]any{"code": code},
			v1Method: http.MethodPost, v1Path: "/api/v1/credential-requests/machine-lookup", v1Body: map[string]any{"code": code},
			call: brokerLookupCall, status: http.StatusUnauthorized,
			body:    `{"code":"ACCOUNT_NOT_LISTED","error":"this account is not in BROKER_API_ACCOUNTS","answer_id":"answer-14"}`,
			want:    apicode.AgentSecretsRefusalUndeclared,
			message: "the secrets broker answered 401 ACCOUNT_NOT_LISTED: this account is not in BROKER_API_ACCOUNTS",
			members: map[string]any{"answer_id": "answer-14"},
		},
		{
			name: "an answer that names no code", v2Route: "GET /api/v2/me/signins",
			v2Path: "/api/v2/me/signins", v1Method: http.MethodGet, v1Path: "/api/v1/signins",
			call: brokerSignInsCall, status: http.StatusBadGateway,
			body: `<html>502 Bad Gateway</html>`,
			want: apicode.AgentSecretsRefusalUndeclared, message: "the secrets broker answered 502 naming no code",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			method, _, _ := strings.Cut(test.v2Route, " ")
			broker.refuse(test.status, test.body, test.retryAfter)
			v2 := dispatchRequest(t, handler, method, test.v2Path, bodyOrEmpty(test.v2Body), "alice")
			if calls := broker.calls(); len(calls) == 0 || !brokerRouteOf(test.call.Routes, calls[0]) {
				t.Fatalf("%s %s called the broker at %q, want first a call of %q", method, test.v2Path, calls, test.call.Routes)
			}
			var answered map[string]any
			if err := json.Unmarshal(v2.Body.Bytes(), &answered); err != nil {
				t.Fatalf("%s %s answered %d %s, which is no JSON object: %v", method, test.v2Path, v2.Code, v2.Body.String(), err)
			}
			want := map[string]any{"code": test.want.Name(), "error": test.message}
			maps.Copy(want, test.members)
			if v2.Code != test.want.Status() || !maps.Equal(answered, want) {
				t.Fatalf("%s %s answered %d %s, want %d %v", method, test.v2Path, v2.Code, v2.Body.String(), test.want.Status(), want)
			}
			if retryAfter := v2.Header().Get("Retry-After"); retryAfter != test.retryAfter {
				t.Errorf("%s %s answered Retry-After %q, want the broker's %q", method, test.v2Path, retryAfter, test.retryAfter)
			}

			broker.refuse(test.status, test.body, test.retryAfter)
			v1 := dispatchRequest(t, handler, test.v1Method, test.v1Path, bodyOrEmpty(test.v1Body), "alice")
			if v1.Code != test.status || v1.Body.String() != test.body {
				t.Fatalf("%s %s answered %d %s, want the broker's %d %s byte for byte", test.v1Method, test.v1Path, v1.Code, v1.Body.String(), test.status, test.body)
			}
		})
	}
}

func TestAV2CredentialRouteAnswersTheBrokersKeySetOutageWithItsRetryAfter(t *testing.T) {
	t.Parallel()
	outage := unreadablekeysettest.Read(t).JSONRoute.Asking("90")
	var brokerBody map[string]any
	if err := json.Unmarshal(outage.Body, &brokerBody); err != nil || brokerBody["code"] != apicode.IssuerUnavailable.Name() {
		t.Fatalf("the broker's captured outage %s is no JSON object naming %s: %v", outage.Body, apicode.IssuerUnavailable.Name(), err)
	}
	broker := newRefusingBroker(t)
	handler := newCredentialTestHandler(t, broker.server.URL)
<<<<<<< ours
	operations := map[string]apiRoute{}
	for _, route := range servedAt(apiV2, (&server{deps: everyRouteDeps()}).routes()) {
		operations[route.Method+" "+route.Pattern] = route
	}
||||||| base
	operations := map[string]apiRoute{}
	for _, route := range servedAt(apiV2, (&server{deps: Deps{TestHooksEnabled: true}}).routes()) {
		operations[route.Method+" "+route.Pattern] = route
	}
=======
>>>>>>> theirs
	code := "ABCD-1234"
	for _, test := range []struct {
		name, v2Route, path string
		body                any
		call                brokerCall
	}{
		{"the grant list", "GET /api/v2/credential-grants", "/api/v2/credential-grants", nil, brokerGrantsCall},
		{"a grant's revoke", "DELETE /api/v2/credential-grants/{id}", "/api/v2/credential-grants/grant1", nil, brokerRevokeGrantCall},
		{"the request list", "GET /api/v2/credential-requests", "/api/v2/credential-requests", nil, brokerPendingCall},
		{
			"an approval", "PUT /api/v2/credential-requests/{id}/state", "/api/v2/credential-requests/rec1/state",
			map[string]any{"state": "approved"}, brokerDecisionCall,
		},
		{
			"a deny whose code is looked up first", "PUT /api/v2/credential-requests/{id}/state", "/api/v2/credential-requests/rec1/state",
			map[string]any{"state": "denied", "code": code}, brokerLookupCall,
		},
		{
			"a dismissal", "PUT /api/v2/credential-requests/{id}/state", "/api/v2/credential-requests/rec1/state",
			map[string]any{"state": "dismissed"}, brokerDismissalCall,
		},
		{"a machine-login lookup", "POST /api/v2/machine-login-lookups", "/api/v2/machine-login-lookups", map[string]any{"code": code}, brokerLookupCall},
		{"the machine-login list", "GET /api/v2/machine-logins", "/api/v2/machine-logins", nil, brokerMachineLoginsCall},
		{"a machine login's revoke", "DELETE /api/v2/machine-logins/{id}", "/api/v2/machine-logins/cred1", nil, brokerRevokeMachineLoginCall},
		{"the sign-in list", "GET /api/v2/me/signins", "/api/v2/me/signins", nil, brokerSignInsCall},
		{"a sign-in's revoke", "DELETE /api/v2/me/signins/{id}", "/api/v2/me/signins/signin1", nil, brokerRevokeSignInCall},
	} {
		t.Run(test.name, func(t *testing.T) {
			method, _, _ := strings.Cut(test.v2Route, " ")
			broker.refuse(outage.Status, string(outage.Body), outage.RetryAfter)
			v2 := dispatchRequest(t, handler, method, test.path, bodyOrEmpty(test.body), "alice")
			if calls := broker.calls(); len(calls) == 0 || !brokerRouteOf(test.call.Routes, calls[0]) {
				t.Fatalf("%s %s called the broker at %q, want first a call of %q", method, test.path, calls, test.call.Routes)
			}
			var answered map[string]any
			_ = json.Unmarshal(v2.Body.Bytes(), &answered)
			if retryAfter := v2.Header().Get("Retry-After"); v2.Code != outage.Status || retryAfter != outage.RetryAfter || !maps.Equal(answered, brokerBody) {
				t.Fatalf("%s %s answered %d, Retry-After %q, %s; want the broker's %d with its Retry-After %q and its code and message %v",
					method, test.path, v2.Code, retryAfter, v2.Body.String(), outage.Status, outage.RetryAfter, brokerBody)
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
