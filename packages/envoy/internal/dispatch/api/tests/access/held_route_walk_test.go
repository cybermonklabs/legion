//go:build testhooks

package access_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldWalkCredential is a kind of credential that names a person. The walk presents each kind
// for a held person and for a person whose hold cannot be read.
type heldWalkCredential string

const (
	heldWalkCookie   heldWalkCredential = "cookie session"
	heldWalkPersonal heldWalkCredential = "personal token"
	heldWalkBroker   heldWalkCredential = "broker token"
)

// heldWalkPresented is every credential naming a person that the walk presents on every route,
// whether the route accepts it or not: a route answers a credential it does not accept only after
// it has resolved it, so a held token on a browser-only route is told it is held before it is told
// to sign in at a browser, as a revoked one is told it is revoked (CallerCodes).
var heldWalkPresented = []heldWalkCredential{heldWalkCookie, heldWalkPersonal, heldWalkBroker}

// heldWalkCredentials is the credentials naming a person that a route of the auth cell admits,
// as TestRoutesTableAuthCellsMatchHandlers holds each cell: all three on `any`, a personal token
// and a broker token on `bearer`, and the browser's sign-in alone on `browser` and `sign-in`. A
// public row that names scopes or authorities (gated) admits all three. The deployment's shared
// agent token (Deps.AgentTokens, "agent-token" here) names no person, so no hold of a person can
// apply to it, and the walk does not present it. known is false for an auth cell it does not name.
func heldWalkCredentials(cell string) (credentials []heldWalkCredential, known bool) {
	switch cell {
	case "any", "public":
		return []heldWalkCredential{heldWalkCookie, heldWalkPersonal, heldWalkBroker}, true
	case "bearer":
		return []heldWalkCredential{heldWalkPersonal, heldWalkBroker}, true
	case "browser", "sign-in":
		return []heldWalkCredential{heldWalkCookie}, true
	}
	return nil, false
}

// heldWalkAccepted is the credentials a route of the auth cell accepts: those heldWalkCredentials
// names for the cell, on a route that resolves its caller. A public row that names no scopes and no
// authorities resolves none, so it accepts none. known is false for an auth cell
// heldWalkCredentials does not name.
func heldWalkAccepted(cell string, gated bool) (accepted map[heldWalkCredential]bool, known bool) {
	credentials, known := heldWalkCredentials(cell)
	accepted = map[heldWalkCredential]bool{}
	if cell == "public" && !gated {
		return accepted, known
	}
	for _, credential := range credentials {
		accepted[credential] = true
	}
	return accepted, known
}

// heldWalkCallers is how many callers the walk presents each credential as: a held person and a
// person whose hold cannot be read.
const heldWalkCallers = 2

// heldWalkPairsOfTheRows counts what the walk must probe from the route rows themselves, not from
// the routes it walks: every row the /api/v2 decoder reads (each but those of INFRA-979, which the
// OpenAPI document gives no x-refusal-codes), public rows included, times every credential the walk
// presents, times the two callers. tokenPairs is the part of those pairs whose token the row
// accepts (heldWalkAccepted), which the walk holds to an exact refusal.
func heldWalkPairsOfTheRows(t *testing.T, served *api.ServerForTest) (pairs, tokenPairs, routes int) {
	t.Helper()
	for _, row := range api.ServerRouteRowsForTest(served) {
		if row.OfINFRA979 {
			continue
		}
		cell := requestkit.CallerRuleAuthForTest(row.Caller)
		accepted, known := heldWalkAccepted(cell, len(requestkit.CallerRuleScopesForTest(row.Caller)) > 0 || len(row.Authorities) > 0)
		if !known {
			t.Fatalf("the row %s %s is %q, an auth cell the walk names no credential for", row.Method, row.Pattern, cell)
		}
		routes++
		pairs += heldWalkCallers * len(heldWalkPresented)
		for credential := range accepted {
			if credential != heldWalkCookie {
				tokenPairs += heldWalkCallers
			}
		}
	}
	return pairs, tokenPairs, routes
}

// heldWalkCaller is one person the walk presents, with each credential of theirs and the
// refusal a token of theirs gets on a route that accepts it. sixthEvent marks the person whose
// row records the hold R3's sixth event records: another Google account signed in to the address
// (held_since later than signed_in_at, held_earlier_sub set).
type heldWalkCaller struct {
	state      string
	want       apicode.Code
	sixthEvent bool
	cookie     *http.Cookie
	personal   string
	tokenID    string
	broker     string
}

// heldWalkGuardRequest is the request the walk sends on a route behind the credential-write guard
// (beginPersonCredentialWrite) in place of the generic probe, so that a credential the route
// accepts reaches the guard and not a refusal of the body or the path ahead of it: a name and a
// scope for a mint, the caller's own token for a scope change, and a decision for a credential
// request, which the guard checks before it asks the secrets broker anything.
type heldWalkGuardRequest struct {
	path func(caller heldWalkCaller) string
	body string
}

// heldWalkGuardRoutes are the /api/v2 routes behind the credential-write guard: a personal
// token's mint and scope change, and a machine login's approval or denial.
var heldWalkGuardRoutes = map[string]heldWalkGuardRequest{
	"POST /api/v2/me/agent-tokens": {
		path: func(heldWalkCaller) string { return "/api/v2/me/agent-tokens" },
		body: `{"name":"held walk","scopes":["person"]}`,
	},
	"PATCH /api/v2/me/agent-tokens/{id}": {
		path: func(caller heldWalkCaller) string { return "/api/v2/me/agent-tokens/" + caller.tokenID },
		body: `{"scopes":["person"]}`,
	},
	"PUT /api/v2/credential-requests/{id}/state": {
		path: func(heldWalkCaller) string { return "/api/v2/credential-requests/rec1/state" },
		body: `{"state":"approved"}`,
	},
}

// heldWalkAnswer is what one presented credential of one caller got on one route.
type heldWalkAnswer struct {
	credential heldWalkCredential
	accepted   bool
	caller     string
	status     int
	code       string
}

func (a heldWalkAnswer) String() string {
	how := "accepted"
	if !a.accepted {
		how = "presented, not accepted"
	}
	return fmt.Sprintf("%s (%s) of the person %s: %d %s", a.credential, how, a.caller, a.status, a.code)
}

func heldWalkAnswers(answers []heldWalkAnswer) string {
	written := make([]string, len(answers))
	for i, answer := range answers {
		written[i] = answer.String()
	}
	return strings.Join(written, "; ")
}

// heldWalkDocumentCodes are the codes the walk holds the OpenAPI document to, in both directions.
var heldWalkDocumentCodes = []apicode.Code{apicode.MembershipHeld, apicode.IdentityUnavailable}

// unreadableHoldRead fails, once armed, every read of its person's people row that carries the
// row's hold (held_since > signed_in_at), as a database that cannot answer fails it: a broker
// token's read of the recorded hold (recordedHold) and the browser sign-in's read of the
// membership (identity.Membership.Confirm), which carries those columns. A personal token's hold
// is read from Standing where the row does not decide it (personHold); the walk makes Standing
// unable to answer for that.
type unreadableHoldRead struct {
	person string
	armed  atomic.Bool
	failed atomic.Int64
}

func (f *unreadableHoldRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !f.armed.Load() || !strings.Contains(data.SQL, "held_since > ") {
		return ctx
	}
	for _, arg := range data.Args {
		if value, ok := arg.(string); ok && value == f.person {
			f.failed.Add(1)
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			return cancelled
		}
	}
	return ctx
}

func (*unreadableHoldRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func heldWalkBody(response *httptest.ResponseRecorder) string {
	body := strings.TrimSpace(response.Body.String())
	if len(body) > 240 {
		return body[:240] + "..."
	}
	return body
}

var heldWalkPathReplacements = strings.NewReplacer(
	"/projects/{key}", "/projects/TEST",
	"/issues/{key}", "/issues/TEST-1",
	"/me/issues/{key}", "/me/issues/TEST-1",
	"{id}", "00000000-0000-0000-0000-000000000001",
	"{session_id}", "s1",
	"{block_id}", "b1",
	"{login}", "alice",
	"{owner}", "owner",
	"{repo}", "repo",
	"{slug}", "spec",
	"{number}", "1",
	"{attempt}", "1",
	"{phase}", "plan",
)

func heldWalkProbePath(pattern string) string {
	path := heldWalkPathReplacements.Replace(pattern)
	for _, name := range core.PatternWildcards(pattern) {
		path = strings.ReplaceAll(path, "{"+name+"}", "x")
		path = strings.ReplaceAll(path, "{"+name+"...}", "x")
	}
	return path
}

func heldWalkProbePayload(t *testing.T, route core.ApiRoute) any {
	t.Helper()
	if route.Method+" "+route.Pattern == "POST /api/v2/issues/{key}/parent-approvals" {
		return json.RawMessage(`{"spec_version":1}`)
	}
	actor := map[string]string{"kind": "session", "id": "s1"}
	var discriminator string
	switch route.Body.Kind {
	case core.BodyStateUnion:
		discriminator = "state"
	case core.BodyKindUnion:
		discriminator = "kind"
	default:
		return map[string]any{"actor": actor}
	}
	gated := map[string]bool{}
	for _, rule := range route.Authorities {
		if rule.Where.In == core.PartBody && rule.Where.Name == discriminator {
			gated[rule.Value] = true
		}
	}
	arms := slices.Sorted(maps.Keys(route.Body.Arms))
	arm := arms[0]
	for _, name := range arms {
		if !gated[name] {
			arm = name
			break
		}
	}
	members := map[string]any{}
	written, err := json.Marshal(route.Body.Arms[arm])
	if err == nil {
		err = json.Unmarshal(written, &members)
	}
	if err != nil {
		t.Fatalf("%s %s: the arm %s writes no JSON object: %v", route.Method, route.Pattern, arm, err)
	}
	members[discriminator] = arm
	members["actor"] = actor
	return members
}

// heldWalkNewRoutes are main's run report routes, which the walk names in its log.
var heldWalkNewRoutes = []string{
	"PUT /api/v2/issues/{key}/runs/{run}/launches/{number}",
	"DELETE /api/v2/issues/{key}/runs/{run}/launches/{number}",
	"PUT /api/v2/issues/{key}/runs/{run}/report-applications/{receipt}",
	"PUT /api/v2/issues/{key}/runs/{run}/report-returns/{receipt}",
	"GET /api/v2/issues/{key}/runs/{run}/report",
	"PUT /api/v2/issues/{key}/runs/{run}/reports",
	"GET /api/v2/issues/{key}/runs/{run}/reports/{receipt}",
}

func heldWalkServiceTokenRefusal(route string) (int, string) {
	switch route {
	case "GET /api/v2/access/projects/{key}/repositories":
		return http.StatusForbidden, apicode.ProjectRepositoryReaderRequired.Name()
	case "GET /api/v2/projects/{key}/membership", "GET /api/v2/access/person":
		return http.StatusForbidden, apicode.AccessAccountRequired.Name()
	default:
		return http.StatusUnauthorized, apicode.Unauthorized.Name()
	}
}

func checkHeldWalkConfinement(t *testing.T, name string, listed map[string]any, response *httptest.ResponseRecorder) {
	t.Helper()
	wantStatus, wantCode := heldWalkServiceTokenRefusal(name)
	gotCode := apitest.RefusalCode(response.Body.Bytes())
	if response.Code != wantStatus || gotCode != wantCode {
		t.Errorf("%s with a verified unlisted service account answered %d %s, want %d %s",
			name, response.Code, heldWalkBody(response), wantStatus, wantCode)
	}
	for _, code := range []apicode.Code{apicode.Unauthorized, apicode.AccessAccountRequired, apicode.ProjectRepositoryReaderRequired} {
		// A route that answers a list-specific 403 can also document 401 for other credentials.
		if code == apicode.Unauthorized && wantStatus == http.StatusForbidden {
			continue
		}
		status, documented := listed[code.Name()]
		produced := response.Code == code.Status() && gotCode == code.Name()
		switch {
		case documented && (!produced || status != float64(response.Code)):
			t.Errorf("document check: %s lists %v %s, and the verified unlisted service account got %d %s (listed, never produced)",
				name, status, code.Name(), response.Code, gotCode)
		case produced && !documented:
			t.Errorf("document check: %s does not list %d %s, and the verified unlisted service account got it (produced, not listed)",
				name, response.Code, gotCode)
		}
	}
}

// The OpenAPI document lists 401 MEMBERSHIP_HELD and 503 IDENTITY_UNAVAILABLE among an /api/v2
// operation's x-refusal-codes (RefusalCodes, CallerCodes). The walk holds that list to what
// the server answers. It takes each /api/v2 route of the registered server that the document gives
// x-refusal-codes, public routes included, and presents every credential naming a person
// (heldWalkPresented) twice: for a held person and for a person whose hold cannot be read.
//
// Two checks read the answers:
//
//   - A token the route accepts (heldWalkAccepted) is refused: 401 MEMBERSHIP_HELD for the held
//     person and 503 IDENTITY_UNAVAILABLE for the other, on every route.
//   - The document check, per operation and per code, in both directions: the document lists the
//     code exactly where at least one presented credential, accepted or not, gets it. A code
//     listed that no credential gets fails, and so does a code a credential gets that is not
//     listed.
//
// Each operation also receives a verified projected token whose subject is absent from the
// four service-account lists. The walk compares its confinement refusal with the checked-in
// OpenAPI entry in both directions.
//
// A cookie session is not held (INFRA-4143): the held person's cookie is live while another
// Google account's sign-in holds their tokens (R3's sixth event), and only the credential-write
// guard refuses it, 401 MEMBERSHIP_HELD; the walk sends a request that reaches the guard on each of
// its routes (heldWalkGuardRoutes) and holds the cookie to that refusal there.
//
// The server is a Google deployment's: the browser's sign-in is the signed session cookie
// (identity.CookieIdentity with its Membership), Standing holds people, and a secrets broker that
// answers every relay is configured, so a decision on a credential request reaches the guard. The
// held person signed in, and their row then recorded the hold another Google account's sign-in
// records (held_earlier_sub). The other person's confirmation is two hours old, Standing cannot
// answer for them, and every read of their row that carries the hold fails (unreadableHoldRead).
//
// The walk counts the pairs it probed and holds the count to the one the route rows give
// (heldWalkPairsOfTheRows), so a walk that reaches fewer routes, or none, fails.
func TestEveryRouteRefusesAHeldCallerAndOneWhoseHoldCannotBeRead(t *testing.T) {
	t.Parallel()
	testserver.RequireHoldDatabase(t)
	const held, unreadable = "held@example.com", "unreadable@example.com"
	ctx := t.Context()
	unread := &unreadableHoldRead{person: unreadable}
	database := storetest.TracedStore(t, storetest.Open(t), unread)
	cache := identity.NewCache(clocktest.New(time.Now()))
	people := peoplestore.NewPgPeopleStore(database.Pool, apitest.TestSigningKey, nil)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	membership := &identity.Membership{People: people, Rule: identity.DomainRule{Domain: "example.com"}, Cache: cache}
	broker := ciphertokentest.NewStubBroker(t)
	secrets := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "{}")
	}))
	testcleanup.Add(t, secrets.Close)
	issuer := apitest.NewServiceTokenIssuer(t)
	projected := issuer.MintMethod(t, apitest.ServiceTokenAudience)
	listedSubject := core.ServiceSubject{Subject: "system:serviceaccount:dispatch:hold-walk-reader"}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store:         database,
		Identity:      identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: sessions, Membership: membership, Cache: cache},
		IdentityCache: cache,
		Standing:      testserver.HoldStandingAnswers{},
		IdentityTestOptions: testserver.IdentityTestOptions{
			Oidc:            issuer.Verifier(t),
			BrokerTokens:    apitest.StubBrokerTokens(t, broker),
			AgentSecretsURL: secrets.URL,
		},
		ProjectsTestOptions: testserver.ProjectsTestOptions{
			AccessAccounts:           []core.ServiceSubject{listedSubject},
			ProjectRepositoryReaders: []core.ServiceSubject{listedSubject},
			PrivacyStores:            core.PrivacyStores{listedSubject: "hold-walk"},
			SessionMoveConsumers:     []core.ServiceSubject{listedSubject},
		},
	})
	presenter := testserver.NewBrokerCaller(t)
	callerOf := func(person, state string, want apicode.Code) heldWalkCaller {
		t.Helper()
		if _, err := people.SignInSubject(ctx, person, "g-"+person, "refresh-"+person, "", "example.com", nil); err != nil {
			t.Fatalf("sign %s in: %v", person, err)
		}
		generation, err := sessions.EnsureSession(ctx, person)
		if err != nil {
			t.Fatalf("open a session of %s: %v", person, err)
		}
		cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(person, generation, apitest.TestSigningKey, false))
		if err != nil {
			t.Fatalf("read the session cookie of %s: %v", person, err)
		}
		token := "a-broker-token-of-" + person
		answer := apitest.LiveNamedToken(presenter.Jkt)
		answer.Person = person
		broker.Says(token, answer)
		personal := testserver.PersonalTokenOwnedBy(t, database, person, model.ScopePerson, model.ScopeApprove)
		var tokenID string
		if err := database.Pool.QueryRow(ctx, `select id::text from agent_tokens where owner = $1`, person).Scan(&tokenID); err != nil {
			t.Fatalf("read the id of %s's personal token: %v", person, err)
		}
		return heldWalkCaller{state: state, want: want, cookie: cookie, broker: token, personal: personal, tokenID: tokenID}
	}
	sixthEvent := callerOf(held, "under the sixth event's hold", apicode.MembershipHeld)
	sixthEvent.sixthEvent = true
	callers := []heldWalkCaller{
		sixthEvent,
		callerOf(unreadable, "whose hold cannot be read", apicode.IdentityUnavailable),
	}
	holdPerson(t, database, held, "g-earlier-account")
	var heldAfterSignIn, earlierAccount bool
	if err := database.Pool.QueryRow(ctx, `select coalesce(held_since > signed_in_at, false), coalesce(held_earlier_sub, '') <> ''
		from people where email = $1`, held).Scan(&heldAfterSignIn, &earlierAccount); err != nil || !heldAfterSignIn || !earlierAccount {
		t.Fatalf("the row of %s records held_since later than signed_in_at: %t, and held_earlier_sub: %t (%v); want both, the hold R3's sixth event records",
			held, heldAfterSignIn, earlierAccount, err)
	}
	if _, err := database.Pool.Exec(ctx, `update people set confirmed_at = now() - interval '2 hours' where email = $1`, unreadable); err != nil {
		t.Fatalf("date the confirmation of %s two hours back: %v", unreadable, err)
	}
	unread.armed.Store(true)

	var keys atomic.Int64
	probe := func(t *testing.T, route core.ApiRoute, credential heldWalkCredential, caller heldWalkCaller) *httptest.ResponseRecorder {
		t.Helper()
		path := heldWalkProbePath(route.Pattern)
		var body any
		if route.Method != http.MethodGet && route.Body.Kind != core.BodyNone {
			body = heldWalkProbePayload(t, route)
		}
		if guard, guarded := heldWalkGuardRoutes[route.Method+" "+route.Pattern]; guarded {
			path, body = guard.path(caller), json.RawMessage(guard.body)
		}
		var request *http.Request
		switch credential {
		case heldWalkCookie:
			request = apitest.BrokerRequest(t, route.Method, path, body, "", "")
			request.AddCookie(caller.cookie)
		case heldWalkPersonal:
			request = apitest.BrokerRequest(t, route.Method, path, body, "Bearer "+caller.personal, "")
		case heldWalkBroker:
			request = presenter.Presenting(t, route.Method, path, caller.broker, body)
		default:
			t.Fatalf("the walk presents no credential %q", credential)
		}
		if route.Method != http.MethodGet {
			request.Header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("held-walk-%d", keys.Add(1)))
		}
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			answered <- response
		}()
		return testwait.Receive(t, fmt.Sprintf("the %s of the person %s on %s %s to answer", credential, caller.state, route.Method, route.Pattern), answered)
	}

	document := testserver.CommittedOpenAPIOf(t, core.ApiV2ForTest)
	var committed struct {
		Paths map[string]map[string]struct {
			RefusalCodes map[string]any `json:"x-refusal-codes"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(document, &committed); err != nil {
		t.Fatalf("read the committed /api/v2 refusal codes: %v", err)
	}

	routes := api.ServerRoutesForTest(served)
	var probed, tokenProbed, projectedUnauthorized, projectedForbidden atomic.Int64
	var mu sync.Mutex
	answers := map[string][]heldWalkAnswer{}
	logged := map[string]string{}
	guardsWalked := map[string]bool{}
	listedOn := map[string]int{}
	producedByAccepted := map[string]int{}
	producedOnlyPresented := map[string]int{}
	walkedRoutes := 0
	cells := map[string]int{}
	t.Run("walk", func(t *testing.T) {
		for _, route := range routes {
			if route.Version != core.ApiV2 || !route.Decoded() {
				continue
			}
			name := route.Method + " " + route.Pattern
			cell := requestkit.CallerRuleAuthForTest(route.Caller)
			gated := len(requestkit.CallerRuleScopesForTest(route.Caller)) > 0 || len(route.Authorities) > 0
			accepted, known := heldWalkAccepted(cell, gated)
			if !known {
				t.Errorf("%s is %q, an auth cell the walk names no credential for", name, cell)
				continue
			}
			listed := api.RefusalCodes(api.MountedPolicyForTest(route), api.RouteFactsOfForTest(route))
			walkedRoutes++
			if gated {
				cell += " (gated)"
			}
			cells[cell]++
			_, guarded := heldWalkGuardRoutes[name]
			if guarded {
				guardsWalked[name] = true
			}
			switch {
			case guarded:
				logged[name] = "behind the credential-write guard, " + cell
			case requestkit.CallerRuleAuthForTest(route.Caller) == "browser" || requestkit.CallerRuleAuthForTest(route.Caller) == "sign-in" || requestkit.CallerRuleAuthForTest(route.Caller) == "public" || name == "GET /api/v2/me":
				logged[name] = cell
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				operation := committed.Paths[route.Pattern][strings.ToLower(route.Method)]
				if operation.RefusalCodes == nil {
					t.Errorf("document check: %s has no x-refusal-codes in the committed OpenAPI document", name)
				}
				response := apitest.AgentRequest(t, handler, route.Method, heldWalkProjectedTarget(route.Pattern), nil, projected)
				checkHeldWalkConfinement(t, name, operation.RefusalCodes, response)
				switch response.Code {
				case http.StatusUnauthorized:
					projectedUnauthorized.Add(1)
				case http.StatusForbidden:
					projectedForbidden.Add(1)
				}
				var seen []heldWalkAnswer
				for _, credential := range heldWalkPresented {
					for _, caller := range callers {
						response := probe(t, route, credential, caller)
						probed.Add(1)
						answer := heldWalkAnswer{
							credential: credential, accepted: accepted[credential], caller: caller.state,
							status: response.Code, code: apitest.RefusalCode(response.Body.Bytes()),
						}
						seen = append(seen, answer)
						switch {
						case answer.accepted && credential != heldWalkCookie:
							tokenProbed.Add(1)
							if response.Code != caller.want.Status() || answer.code != caller.want.Name() {
								t.Errorf("%s with the %s of the person %s answered %d %s, want %d %s",
									name, credential, caller.state, response.Code, heldWalkBody(response), caller.want.Status(), caller.want.Name())
							}
						case guarded && credential == heldWalkCookie && caller.sixthEvent:
							if response.Code != apicode.MembershipHeld.Status() || answer.code != apicode.MembershipHeld.Name() {
								t.Errorf("%s with the cookie session of the person %s answered %d %s, want %d %s from the credential-write guard",
									name, caller.state, response.Code, heldWalkBody(response), apicode.MembershipHeld.Status(), apicode.MembershipHeld.Name())
							}
						}
					}
				}
				for _, code := range heldWalkDocumentCodes {
					_, lists := listed[code.Name()]
					var producers []heldWalkAnswer
					byAccepted := false
					for _, answer := range seen {
						if answer.status == code.Status() && answer.code == code.Name() {
							producers = append(producers, answer)
							byAccepted = byAccepted || answer.accepted
						}
					}
					switch {
					case lists && len(producers) == 0:
						t.Errorf("document check: %s lists %s, and no credential the walk presented got it (listed, never produced); the answers: %s",
							name, code.Name(), heldWalkAnswers(seen))
					case !lists && len(producers) > 0:
						t.Errorf("document check: %s does not list %s, and %s got it (produced, not listed); the answers: %s",
							name, code.Name(), heldWalkAnswers(producers), heldWalkAnswers(seen))
					}
					mu.Lock()
					if lists {
						listedOn[code.Name()]++
					}
					switch {
					case byAccepted:
						producedByAccepted[code.Name()]++
					case len(producers) > 0:
						producedOnlyPresented[code.Name()]++
					}
					mu.Unlock()
				}
				mu.Lock()
				answers[name] = seen
				mu.Unlock()
			})
		}
	})

	wantPairs, wantTokenPairs, wantRoutes := heldWalkPairsOfTheRows(t, served)
	byCell := make([]string, 0, len(cells))
	for cell, count := range cells {
		byCell = append(byCell, fmt.Sprintf("%s: %d", cell, count))
	}
	sort.Strings(byCell)
	t.Logf("the walk probed %d (route, caller) pairs over %d routes (%s), %d of them a token the route accepts; the route rows give %d pairs over %d routes, %d of them a token the route accepts",
		probed.Load(), walkedRoutes, strings.Join(byCell, ", "), tokenProbed.Load(), wantPairs, wantRoutes, wantTokenPairs)
	if probed.Load() == 0 {
		t.Fatalf("count guard: the walk probed no (route, caller) pair, and the route rows give %d pairs over %d routes", wantPairs, wantRoutes)
	}
	if got := probed.Load(); got != int64(wantPairs) || walkedRoutes != wantRoutes || tokenProbed.Load() != int64(wantTokenPairs) {
		t.Fatalf("count guard: the walk probed %d (route, caller) pairs over %d routes, %d of them an accepted token, and the route rows give %d pairs over %d routes, %d of them an accepted token",
			got, walkedRoutes, tokenProbed.Load(), wantPairs, wantRoutes, wantTokenPairs)
	}
	unauthorized, forbidden := projectedUnauthorized.Load(), projectedForbidden.Load()
	t.Logf("the walk probed %d additional (route, caller) pairs with a verified unlisted service account: %d answered 401, %d answered 403",
		unauthorized+forbidden, unauthorized, forbidden)
	if unauthorized+forbidden != int64(wantRoutes) {
		t.Errorf("the unlisted service account got %d confinement refusals, want one on each of %d routes", unauthorized+forbidden, wantRoutes)
	}
	for _, code := range heldWalkDocumentCodes {
		t.Logf("document check, %s: listed on %d of %d operations; got by an accepted credential on %d, and only by a credential presented but not accepted on %d",
			code.Name(), listedOn[code.Name()], walkedRoutes, producedByAccepted[code.Name()], producedOnlyPresented[code.Name()])
	}
	if unread.failed.Load() == 0 {
		t.Errorf("no read of %s's hold failed: the walk never made a hold read fail", unreadable)
	}
	for name := range heldWalkGuardRoutes {
		if !guardsWalked[name] {
			t.Errorf("the walk did not walk %s, a route behind the credential-write guard", name)
		}
	}
	names := make([]string, 0, len(logged))
	for name := range logged {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		t.Logf("answers on %s (%s): %s", name, logged[name], heldWalkAnswers(answers[name]))
	}
	for _, name := range heldWalkNewRoutes {
		got := answers[name]
		if len(got) == 0 {
			t.Errorf("the walk did not walk %s, a run report route main added", name)
			continue
		}
		t.Logf("walked %s (a run report route main added): %s", name, heldWalkAnswers(got))
	}
}

var heldWalkProjectedWildcard = regexp.MustCompile(`\{[^}]*\}`)

func heldWalkProjectedTarget(pattern string) string {
	return heldWalkProjectedWildcard.ReplaceAllStringFunc(pattern, func(wildcard string) string {
		if wildcard == "{$}" {
			return ""
		}
		return "zz-walk"
	})
}
