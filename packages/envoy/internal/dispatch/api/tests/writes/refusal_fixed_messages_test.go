//go:build testhooks

package writes_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	brokerFixedRows  = "broker-fixed"
	keptUpstreamRows = "kept-upstream"
)

type fixedMessageTable struct {
	rows     string
	messages map[apicode.Code]string
	words    map[apicode.Code]string
	variants map[apicode.Code]map[string]string
	answer   func(routes []core.ApiRouteForTest, version core.ApiVersionForTest, code apicode.Code) (name, unanswered string)
}

func fixedMessageTables() []fixedMessageTable {
	return []fixedMessageTable{
		{brokerFixedRows, access.BrokerFixedMessagesForTest, brokerFixedWords, brokerFixedVariants, brokerFixedAnswer},
		{keptUpstreamRows, access.UpstreamRefusalMessagesForTest, keptUpstreamWords, nil, keptUpstreamAnswer},
	}
}

func (table fixedMessageTable) upstream(c fixedMessageCase) string {
	if c.variant != "" {
		return table.variants[c.code][c.variant]
	}
	return table.words[c.code]
}

type fixedMessageCase struct {
	code    apicode.Code
	version core.ApiVersionForTest
	variant string
	want    string
	name    string
}

func statedRoutes() []core.ApiRouteForTest {
	return api.ServerRoutesForTest(api.NewServerForTest(core.ServerFieldsForTest{}))
}

func fixedMessageRoutes() []core.ApiRouteForTest { return core.RoutesAndEntries(statedRoutes()) }

func fixedMessageCodeName(code apicode.Code) string { return cmp.Or(code.Name(), code.V1Name()) }

func fixedMessageRowName(version core.ApiVersionForTest, table string, code apicode.Code) string {
	return strings.TrimPrefix(core.VersionPrefixForTest(version), "/api/") + "/" + table + "/" + fixedMessageCodeName(code)
}

func fixedMessageCases(routes []core.ApiRouteForTest, table fixedMessageTable) (cases []fixedMessageCase, unanswered []string) {
	for _, code := range sortedCodes(table.messages) {
		for _, version := range []core.ApiVersionForTest{core.ApiV2ForTest, core.ApiV1ForTest} {
			name := fixedMessageRowName(version, table.rows, code)
			want, why := table.answer(routes, version, code)
			if why != "" {
				unanswered = append(unanswered, fmt.Sprintf("%s needs no row: %s", name, why))
				continue
			}
			cases = append(cases, fixedMessageCase{code, version, "", want, name})
			for _, variant := range slices.Sorted(maps.Keys(table.variants[code])) {
				cases = append(cases, fixedMessageCase{code, version, variant, want, name + "/" + variant})
			}
		}
	}
	return cases, unanswered
}

func sortedCodes(messages map[apicode.Code]string) []apicode.Code {
	return slices.SortedFunc(maps.Keys(messages), func(a, b apicode.Code) int { return strings.Compare(fixedMessageCodeName(a), fixedMessageCodeName(b)) })
}

func declaresCode(route core.ApiRouteForTest, code apicode.Code) bool {
	return slices.ContainsFunc(route.Refusals, func(refusal apicode.Refusal) bool { return refusal.Code == code })
}

func brokerAnswerOf(call access.BrokerCallForTest, code apicode.Code) (status int, name string, declared bool) {
	if call.Missing.Code == code {
		return http.StatusNotFound, apicode.NotFound.Name(), true
	}
	if slices.ContainsFunc(call.Refusals, func(refusal apicode.Refusal) bool { return refusal.Code == code }) {
		return code.Status(), code.Name(), true
	}
	for _, account := range access.BrokerAccountRefusalsForTest {
		if account.Refusal.Code == code {
			return account.BrokerStatus, code.Name(), true
		}
	}
	return 0, "", false
}

func relaysTheBroker(route core.ApiRouteForTest) bool {
	method, pattern := route.Method, route.Pattern
	if route.Version == core.ApiV1ForTest {
		method, pattern = route.Successor.Method, core.VersionPrefixForTest(core.ApiV2ForTest)+route.Successor.Pattern
	}
	return len(testserver.V2BrokerCalls[method+" "+pattern]) > 0
}

func brokerFixedAnswer(routes []core.ApiRouteForTest, version core.ApiVersionForTest, code apicode.Code) (name, unanswered string) {
	request, found := brokerFixedRequest(routes, version, code, nil)
	if !found {
		return "", "no route of the version that relays the secrets broker answers it"
	}
	if version == core.ApiV2ForTest {
		return code.Name(), ""
	}
	_, name, _ = brokerAnswerOf(request.call, code)
	return name, ""
}

func keptRefusalForm(version core.ApiVersionForTest) apirefusal.Form {
	if version == core.ApiV2ForTest {
		return apirefusal.V2Problem
	}
	return apirefusal.V1
}

func keptUpstreamAnswer(routes []core.ApiRouteForTest, version core.ApiVersionForTest, code apicode.Code) (name, unanswered string) {
	name, _, answers := apirefusal.VersionPair(keptRefusalForm(version), code)
	if !answers {
		return "", core.VersionPrefixForTest(version) + " names no such code"
	}
	if !slices.ContainsFunc(routes, func(route core.ApiRouteForTest) bool {
		return route.Version == version && usecases.KeyedMethodForTest(route) && (version == core.ApiV1ForTest || declaresCode(route, code))
	}) {
		return "", "no route of the version that takes an Idempotency-Key answers it"
	}
	return name, ""
}

func fixedMessageCensus(rows apiRefusalRows, routes []core.ApiRouteForTest, tables []fixedMessageTable) (mismatches, unanswered []string) {
	for _, table := range tables {
		cases, why := fixedMessageCases(routes, table)
		unanswered = append(unanswered, why...)
		counted, answered := map[string]bool{}, map[apicode.Code]bool{}
		for _, c := range cases {
			counted[c.name], answered[c.code] = true, true
			row, held := rows[c.name]
			if !held {
				mismatches = append(mismatches, fmt.Sprintf("%s of %s has no row %s", fixedMessageCodeName(c.code), table.rows, c.name))
				continue
			}
			var body struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}
			if err := json.Unmarshal([]byte(row.Body), &body); err != nil || body.Code != c.want {
				mismatches = append(mismatches, fmt.Sprintf("%s answers %s, want %s", c.name, row.Body, c.want))
			}
			if words := table.upstream(c); body.Error != words && row.MessageChange == (messageChange{}) {
				mismatches = append(mismatches, fmt.Sprintf("%s answers other words than the upstream's %q, and names no reason", c.name, words))
			}
		}
		for _, code := range sortedCodes(table.messages) {
			if !answered[code] {
				mismatches = append(mismatches, fmt.Sprintf("%s of %s: no route of either version answers it", fixedMessageCodeName(code), table.rows))
			}
		}
		for _, name := range slices.Sorted(maps.Keys(rows)) {
			_, rest, _ := strings.Cut(name, "/")
			if strings.HasPrefix(rest, table.rows+"/") && !counted[name] {
				mismatches = append(mismatches, fmt.Sprintf("%s answers no entry of %s", name, table.rows))
			}
		}
	}
	return mismatches, unanswered
}

// TestEachFixedMessageHasARefusalRow holds each entry of the tables of messages that Dispatch
// writes in place of an upstream's text to a row of testdata/refusal-bytes.json on each version
// that answers it, and each row whose words are not the upstream's to a reason. The bytes stand in
// the golden file alone, so a changed entry fails TestEachAPIRefusalKeepsItsBytes.
func TestEachFixedMessageHasARefusalRow(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../../testdata/refusal-bytes.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows apiRefusalRows
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}
	routes := fixedMessageRoutes()
	mismatches, unanswered := fixedMessageCensus(rows, routes, fixedMessageTables())
	for _, line := range unanswered {
		t.Log(line)
	}
	for _, mismatch := range mismatches {
		t.Error(mismatch)
	}

	t.Run("an entry with no row, a row of no entry and a row with no reason fail it", func(t *testing.T) {
		t.Parallel()
		tables, faulty := fixedMessageTables(), maps.Clone(rows)
		broker, variants := maps.Clone(tables[0].messages), maps.Clone(tables[0].variants)
		broker[apicode.FeatureOff] = "a scratch entry"
		delete(broker, apicode.GrantMoving)
		variants[apicode.ApproverAccountInput] = map[string]string{"scratch": "a scratch text"}
		tables[0].messages, tables[0].variants = broker, variants
		reasonless := faulty["v2/broker-fixed/JUDGE_DECIDES"]
		reasonless.MessageChange = messageChange{}
		faulty["v2/broker-fixed/JUDGE_DECIDES"] = reasonless
		delete(faulty, "v1/kept-upstream/AGENT_SECRETS_UNAVAILABLE")
		mismatches, _ := fixedMessageCensus(faulty, routes, tables)
		for _, want := range []string{
			"FEATURE_OFF of broker-fixed: no route of either version answers it",
			"APPROVER_ACCOUNT_INPUT of broker-fixed has no row v1/broker-fixed/APPROVER_ACCOUNT_INPUT/scratch",
			"AGENT_SECRETS_UNAVAILABLE of kept-upstream has no row v1/kept-upstream/AGENT_SECRETS_UNAVAILABLE",
			"v2/broker-fixed/GRANT_MOVING answers no entry of broker-fixed",
			fmt.Sprintf("v2/broker-fixed/JUDGE_DECIDES answers other words than the upstream's %q, and names no reason", brokerFixedWords[apicode.JudgeDecides]),
		} {
			if !slices.Contains(mismatches, want) {
				t.Errorf("the census reported %q, want %q among them", mismatches, want)
			}
		}
	})
}

const (
	brokerFixedRecord      = "141afefe64bc472323f12b9b50d6449185a7d59252bf5b4601fa48083fbedfbb"
	brokerFixedGrant       = "3f2504e0-4f89-41d3-9a0c-0305e82c3301"
	brokerFixedLogin       = "8c1d5a52-1d6e-4c55-9a43-2f0a7f7b6a10"
	brokerFixedSignIn      = "b9f2a6e4-07c3-4d7e-8e51-6d2f1c4a9e83"
	brokerFixedMachineCode = "ABCD-2345"
	brokerFixedAnswerID    = "0123456789abcdef0123456789abcdef"
	brokerFixedPageURL     = "https://secrets.example.test/approve/" + brokerFixedRecord
)

type brokerRelayRequest struct {
	route  string
	target string
	body   any
	call   access.BrokerCallForTest
}

func (request brokerRelayRequest) asked(t testing.TB, addresses *testserver.RowAddresses) testserver.Asked {
	t.Helper()
	method, _, _ := strings.Cut(request.route, " ")
	return addresses.Asked(t, request.route, testserver.Asked{Method: method, Target: request.target, Body: request.body})
}

var brokerRelayRequests = []brokerRelayRequest{
	{"GET /api/v1/credential-grants", "/api/v1/credential-grants?approver=me", nil, access.BrokerGrantsCallForTest},
	{"POST /api/v1/credential-grants/{id}/revoke", "/api/v1/credential-grants/" + brokerFixedGrant + "/revoke", nil, access.BrokerRevokeGrantCallForTest},
	{"GET /api/v1/credential-requests", "/api/v1/credential-requests?approver=me", nil, access.BrokerPendingCallForTest},
	{"POST /api/v1/credential-requests/machine-lookup", "/api/v1/credential-requests/machine-lookup", map[string]any{"code": brokerFixedMachineCode}, access.BrokerLookupCallForTest},
	{"POST /api/v1/credential-requests/{id}/approve", "/api/v1/credential-requests/" + brokerFixedRecord + "/approve", nil, access.BrokerDecisionCallForTest},
	{"POST /api/v1/credential-requests/{id}/deny", "/api/v1/credential-requests/" + brokerFixedRecord + "/deny", nil, access.BrokerDecisionCallForTest},
	{"POST /api/v1/credential-requests/{id}/dismiss", "/api/v1/credential-requests/" + brokerFixedRecord + "/dismiss", nil, access.BrokerDismissalCallForTest},
	{"GET /api/v2/credential-grants", "/api/v2/credential-grants", nil, access.BrokerGrantsCallForTest},
	{"DELETE /api/v2/credential-grants/{id}", "/api/v2/credential-grants/" + brokerFixedGrant, nil, access.BrokerRevokeGrantCallForTest},
	{"GET /api/v2/credential-requests", "/api/v2/credential-requests", nil, access.BrokerPendingCallForTest},
	{"PUT /api/v2/credential-requests/{id}/state", "/api/v2/credential-requests/" + brokerFixedRecord + "/state", map[string]any{"state": "approved"}, access.BrokerDecisionCallForTest},
	{"PUT /api/v2/credential-requests/{id}/state", "/api/v2/credential-requests/" + brokerFixedRecord + "/state", map[string]any{"state": "dismissed"}, access.BrokerDismissalCallForTest},
	{"POST /api/v2/machine-login-lookups", "/api/v2/machine-login-lookups", map[string]any{"code": brokerFixedMachineCode}, access.BrokerLookupCallForTest},
	{"GET /api/v2/machine-logins", "/api/v2/machine-logins", nil, access.BrokerMachineLoginsCallForTest},
	{"DELETE /api/v2/machine-logins/{id}", "/api/v2/machine-logins/" + brokerFixedLogin, nil, access.BrokerRevokeMachineLoginCallForTest},
	{"GET /api/v2/me/signins", "/api/v2/me/signins", nil, access.BrokerSignInsCallForTest},
	{"DELETE /api/v2/me/signins/{id}", "/api/v2/me/signins/" + brokerFixedSignIn, nil, access.BrokerRevokeSignInCallForTest},
}

var brokerFixedWords = map[apicode.Code]string{
	apicode.AccountLacksPower:         `the caller "dispatch" may not call GET /v1/grants`,
	apicode.AccountNotListed:          "this account is not in BROKER_API_ACCOUNTS",
	apicode.AccountTokenExpired:       "the caller's identity token has expired",
	apicode.AccountTokenInvalid:       "the caller's identity token does not verify",
	apicode.AccountTokenTooLongLived:  "the caller's identity token lives longer than an hour from its issue",
	apicode.AccountTokensOff:          "this broker trusts no token issuer for its API callers, so no caller authenticates with an identity token",
	apicode.IssuerUnavailable:         "the broker could not check the token, because its issuer's discovery document or key set could not be read: send it again after Retry-After",
	apicode.RateLimited:               "too many requests with a ServiceAccount token; try again later",
	apicode.ApproverAccountInput:      "approver_issuer and approver_subject name one account, so both are given or neither is",
	apicode.ApproverIsGroup:           "approver names a person, not a group",
	apicode.ApproverReplaced:          "the account approving this machine login no longer holds its approver's address: another account holds it now",
	apicode.ApproverRequired:          "approver is required",
	apicode.BrowserSignInRequired:     "sign in to Dispatch in a browser to confirm or deny this box sign-in",
	apicode.CodeMismatch:              "confirmation code does not match",
	apicode.CodeRequired:              "code is required to decide a machine login",
	apicode.CredentialIDInput:         "launcher credential ids are UUIDs",
	apicode.DatabaseUnavailable:       "decide machine login failed: a dependency the broker needs is unavailable",
	apicode.DecideOnBrokerPage:        "a secret request is decided only on the secrets broker's own page, by a person signed in to the broker: " + brokerFixedPageURL,
	apicode.DispatchSigninOff:         "this broker serves no Dispatch sign-in: BROKER_DISPATCH_SIGNIN is off",
	apicode.GrantIDInput:              "grant ids are UUIDs",
	apicode.GrantMoving:               "the grant moved to another box each time this revoke read it, so nothing was revoked; run the same revoke again",
	apicode.InternalError:             "list grants for approver failed",
	apicode.InvalidDecision:           `body must be one valid JSON object: json: unknown field "approver_login"`,
	apicode.InvalidDismissal:          `body must be one valid JSON object: json: unknown field "approver_login"`,
	apicode.InvalidLookup:             `body must be one valid JSON object: json: unknown field "machine_code"`,
	apicode.InvalidRevoke:             `body must be one valid JSON object: json: unknown field "approver_login"`,
	apicode.JudgeDecides:              "the model judge is deciding this secret request; no person approves or denies it unless the judge cannot decide it",
	apicode.KeyBindsReadToken:         "a live read token is bound to this machine login's key, and a key that signs launcher proofs is bound to no read token: make a new key and log in with it",
	apicode.KeyHoldsLiveCredential:    "this machine login's key already holds a live launcher credential",
	apicode.MemberKindUncheckable:     "whether Dispatch calls alice a restricted member cannot be read: the broker could not ask Dispatch",
	apicode.NoSuchCode:                "no pending machine login has this code",
	apicode.NotApprover:               "only the grant's approver or the person its session acts for may revoke it",
	apicode.PersonRequired:            "person is required",
	apicode.ProjectAccessUnavailable:  "the broker could not ask Dispatch about the project of a requested secret, so nothing was decided or released; ask again once Dispatch answers",
	apicode.RecordIDInput:             "record ids are lowercase-hex sha256 hashes",
	apicode.RecordPending:             "request has not expired; it can still be decided",
	apicode.RecordTerminal:            "this machine login has already been decided",
	apicode.RequestEnded:              "the request ended before the revoke finished; send it again",
	apicode.RequestTooLarge:           "request body exceeds 1048576 bytes",
	apicode.ScopeNotAsked:             "the decision names a scope the sign-in did not ask for",
	apicode.ScopeNotConsentable:       `the scope "settings" is not consentable; a Dispatch sign-in may approve only person, p0, issue-create`,
	apicode.ScopesOnDenial:            "a denial takes no scopes",
	apicode.ScopesRequired:            "a Dispatch sign-in approval requires scopes",
	apicode.ServiceLogsInWithToken:    "a service logs in with its own projected Kubernetes ServiceAccount token at POST /v1/launcher-credentials/token, never through a code a person approves",
	apicode.SigninIDInput:             "sign-in ids are UUIDs",
	apicode.StateInput:                `state is "pending" or "expired", and is repeated to list both`,
	apicode.CredentialGrantNotFound:   "no such grant",
	apicode.CredentialRequestNotFound: "no such credential request",
	apicode.MachineLoginNotFound:      "no such machine login",
	apicode.SigninNotFound:            "no sign-in of that person has that id",
}

var brokerFixedVariants = map[apicode.Code]map[string]string{
	apicode.ScopeNotAsked:  {"machine-login": "a machine login takes no scopes"},
	apicode.ScopesRequired: {"box-approve": `a box-approve approval requires scopes: ["approve"]`},
}

var brokerFixedRetryAfter = map[apicode.Code]string{apicode.IssuerUnavailable: "5", apicode.RateLimited: "1"}

func brokerRefusalBody(status int, name, words string) string {
	member := func(key, value string) string {
		encoded, _ := json.Marshal(value)
		return fmt.Sprintf("%q:%s", key, encoded)
	}
	members := []string{member("code", name), member("error", words)}
	if name == apicode.DecideOnBrokerPage.Name() {
		members = append(members, member("approve_url", brokerFixedPageURL))
	}
	if status < http.StatusInternalServerError {
		members = append(members, member("answer_id", brokerFixedAnswerID))
	}
	return "{" + strings.Join(members, ",") + "}\n"
}

func brokerFixedRequest(routes []core.ApiRouteForTest, version core.ApiVersionForTest, code apicode.Code, call *access.BrokerCallForTest) (brokerRelayRequest, bool) {
	for _, route := range routes {
		if route.Version != version || !relaysTheBroker(route) || (version == core.ApiV2ForTest && !declaresCode(route, code)) {
			continue
		}
		for _, request := range brokerRelayRequests {
			_, _, declared := brokerAnswerOf(request.call, code)
			if request.route == route.Method+" "+route.Pattern && declared && (call == nil || slices.Equal(call.Routes, request.call.Routes)) {
				return request, true
			}
		}
	}
	return brokerRelayRequest{}, false
}

// Once the old address of an entry is gone, its request reaches the broker through the address that
// serves the entry as a case.
func TestABrokerRelayIsAskedWhereItsRowIsServed(t *testing.T) {
	t.Parallel()
	broker := apitest.NewRefusingBroker(t)
	old, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		IdentityTestOptions: testserver.IdentityTestOptions{AgentSecretsURL: broker.Server.URL}, Clock: clocktest.New(refusalFixtureTime),
	})
	entry := testserver.ServedRow(t, served, http.MethodDelete, "/credential-grants/{id}")
	onlyACase := testserver.OnlyACase(entry)
	handler := testserver.BesideRows(served, old, onlyACase)
	name := "DELETE /api/v2/credential-grants/{id}"
	table := slices.DeleteFunc(slices.Clone(testserver.ServedRoutes(served)), func(route core.ApiRouteForTest) bool { return route.TableName() == name })
	addresses := testserver.RowAddressesOf(append(table, requestkit.MountRowForTest(onlyACase)...))
	at := slices.IndexFunc(brokerRelayRequests, func(request brokerRelayRequest) bool { return request.route == name })
	request := brokerRelayRequests[at]
	asked := request.asked(t, addresses)
	if want := "/api/v2" + onlyACase.Pattern + "?the_id=" + brokerFixedGrant; asked.Method != http.MethodDelete || asked.Target != want {
		t.Fatalf("the request goes to %s %s, want DELETE %s", asked.Method, asked.Target, want)
	}
	status, code, _ := brokerAnswerOf(request.call, apicode.CredentialGrantNotFound)
	broker.Refuse(status, brokerRefusalBody(status, code, brokerFixedWords[apicode.CredentialGrantNotFound]), "")
	response := apitest.DispatchRequest(t, handler, asked.Method, asked.Target, asked.Body, "alice")
	if calls := broker.Calls(); len(calls) != 1 || !calledRoute(request.call.Routes, calls[0]) {
		t.Errorf("%s called the broker at %q and answered %d %s, want one call at one of %q", name, calls, response.Code, response.Body, request.call.Routes)
	}
}

func calledRoute(patterns []string, called string) bool {
	return slices.ContainsFunc(patterns, func(pattern string) bool {
		mux := http.NewServeMux()
		mux.Handle(pattern, http.NotFoundHandler())
		method, path, _ := strings.Cut(called, " ")
		_, matched := mux.Handler(httptest.NewRequest(method, path, nil))
		return matched == pattern
	})
}

func apiBrokerFixedMessageRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	routes := fixedMessageRoutes()
	for _, route := range routes {
		if relaysTheBroker(route) && !slices.ContainsFunc(brokerRelayRequests, func(request brokerRelayRequest) bool { return request.route == route.Method+" "+route.Pattern }) {
			t.Errorf("brokerRelayRequests holds no request of %s %s, which relays the secrets broker", route.Method, route.Pattern)
		}
	}
	broker := apitest.NewRefusingBroker(t)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		IdentityTestOptions: testserver.IdentityTestOptions{AgentSecretsURL: broker.Server.URL}, Clock: clocktest.New(refusalFixtureTime), Store: database,
	})
	table := fixedMessageTables()[0]
	addresses := testserver.RowAddressesOf(statedRoutes())
	cases, _ := fixedMessageCases(routes, table)
	reached := map[apicode.Code]*access.BrokerCallForTest{}
	for _, c := range cases {
		words := table.upstream(c)
		if words == "" {
			t.Errorf("%s: brokerFixedWords holds no words of the broker's for it", c.name)
			continue
		}
		request, found := brokerFixedRequest(routes, c.version, c.code, reached[c.code])
		if !found {
			t.Errorf("%s: no request of brokerRelayRequests reaches the call of the secrets broker that the other version's row reached", c.name)
			continue
		}
		reached[c.code] = &request.call
		status, brokerName, _ := brokerAnswerOf(request.call, c.code)
		broker.Refuse(status, brokerRefusalBody(status, brokerName, words), brokerFixedRetryAfter[c.code])
		asked := request.asked(t, addresses)
		response := apitest.DispatchRequest(t, handler, asked.Method, asked.Target, asked.Body, "alice")
		if calls := broker.Calls(); len(calls) != 1 || !calledRoute(request.call.Routes, calls[0]) {
			t.Errorf("%s: %s called the broker at %q, want once at one of %q", c.name, request.route, calls, request.call.Routes)
		}
		if c.version == core.ApiV2ForTest {
			status = c.code.Status()
		}
		recordInPlaceOf(t, rows, words, c.name, c.want, status, response)
	}
}

func recordInPlaceOf(t *testing.T, rows apiRefusalRows, words, name, code string, status int, response *httptest.ResponseRecorder) {
	t.Helper()
	if _, text := testserver.RefusalOf(t, response); text != words {
		rows.RecordChanged(t, upstreamTextReplaced, name, code, status, response)
		return
	}
	rows.Record(t, name, code, status, response)
}

type keptUpstreamRequest struct {
	method, pattern, target string
	path                    map[string]string
}

var keptUpstreamRequests = map[core.ApiVersionForTest]keptUpstreamRequest{
	core.ApiV1ForTest: {http.MethodPost, "/api/v1/credential-requests/{id}/approve", "/api/v1/credential-requests/" + brokerFixedRecord + "/approve", map[string]string{"id": brokerFixedRecord}},
	core.ApiV2ForTest: {http.MethodDelete, "/api/v2/credential-grants/{id}", "/api/v2/credential-grants/" + brokerFixedGrant, map[string]string{"id": brokerFixedGrant}},
}

var keptUpstreamWords = map[apicode.Code]string{
	apicode.AgentSecretsRefusalUndeclared: "the secrets broker answered 503 DATABASE_UNAVAILABLE: revoke grant failed: a dependency the broker needs is unavailable",
	apicode.AgentSecretsUnavailable:       "the secrets broker is unreachable: dial tcp 10.0.0.7:8080: connect: connection refused",
}

func apiKeptUpstreamRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.New(refusalFixtureTime), Store: database})
	cases, _ := fixedMessageCases(fixedMessageRoutes(), fixedMessageTables()[1])
	for _, c := range cases {
		words, request := keptUpstreamWords[c.code], keptUpstreamRequests[c.version]
		if words == "" {
			t.Errorf("%s: keptUpstreamWords holds no words of the upstream's for it", c.name)
			continue
		}
		_, status, _ := apirefusal.VersionPair(keptRefusalForm(c.version), c.code)
		stored, err := json.Marshal(map[string]string{"code": c.want, "error": words})
		if err != nil {
			t.Fatal(err)
		}
		key := strings.NewReplacer("/", "-", "_", "-").Replace(c.name)
		held := httptest.NewRequest(request.method, request.target, http.NoBody)
		held.Header.Set("Content-Type", "application/json")
		for name, value := range request.path {
			held.SetPathValue(name, value)
		}
		testserver.HoldRequestKey(t, database, apitest.HeldKey{Login: "alice", Key: key, Status: &status, Pattern: request.pattern, Request: held})
		apitest.SeedExec(t, database, "a refusal an earlier build kept",
			`update request_keys set response = $2, headers = $3 where login = 'alice' and idempotency_key = $1`,
			key, append(stored, '\n'), []byte(`{"Content-Type":["application/json"]}`))
		response := apitest.KeyedRequest(t, handler, request.method, request.target, nil, "alice", key)
		if !apitest.Replayed(response) {
			t.Errorf("%s: %s ran its handler, where its key holds a kept refusal", c.name, request.pattern)
		}
		recordInPlaceOf(t, rows, words, c.name, c.want, status, response)
	}
}
