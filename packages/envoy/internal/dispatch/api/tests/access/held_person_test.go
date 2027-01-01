//go:build testhooks

package access_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func holdPerson(t *testing.T, database *store.Store, email, earlier string) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(), `
		update people set held_since = clock_timestamp(), held_earlier_sub = nullif($2, '')
		where email = $1
	`, email, earlier)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hold %s: %v (%d rows)", email, err, tag.RowsAffected())
	}
}

func releasePerson(t *testing.T, database *store.Store, email string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `update people set held_since = null, held_earlier_sub = null where email = $1`, email); err != nil {
		t.Fatalf("release %s: %v", email, err)
	}
}

func requireHeldRefusal(t *testing.T, response *httptest.ResponseRecorder, what string) apitest.RefusalAnswer {
	t.Helper()
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("%s = %d %s, want 401 MEMBERSHIP_HELD", what, response.Code, response.Body.String())
	}
	refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
	if refusal.Code != "MEMBERSHIP_HELD" {
		t.Fatalf("%s = 401 %s, want MEMBERSHIP_HELD", what, response.Body.String())
	}
	return refusal
}

func TestAPersonalTokenOfASpelledOwnerIsHeld(t *testing.T) {
	const erin, bob = "erin@" + testserver.HoldTestDomain, "bob@" + testserver.HoldTestDomain
	for _, owner := range []string{"Erin@Other.Example", "  erin@other.example  "} {
		t.Run("an owner stored as "+strconv.Quote(owner), func(t *testing.T) {
			hold := testserver.NewGoogleHold(t)
			handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: hold.Database, Standing: hold.Membership})
			hold.SignIn(erin, "g-erin")
			hold.SignIn(bob, "g-bob")
			erinsToken := testserver.PersonalTokenOwnedBy(t, hold.Database, owner, model.ScopePerson)
			bobsToken := testserver.PersonalTokenOwnedBy(t, hold.Database, "Bob@Other.Example", model.ScopePerson)
			hold.Google.RefuseRefreshOf(erin)
			hold.ConfirmedAgo(erin, 2*time.Hour)
			hold.ConfirmedAgo(bob, 2*time.Hour)

			if response := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, bobsToken); response.Code != http.StatusOK {
				t.Fatalf("bob's token, owner spelled Bob@Other.Example, whom Google confirms: GET /api/v1/whoami = %d %s, want 200", response.Code, response.Body.String())
			}
			requireHeldRefusal(t, apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, erinsToken),
				"erin's token, owner stored as "+strconv.Quote(owner)+", at its first request after Google refused her: GET /api/v1/whoami")
			if !hold.RecordsAHold(erin) {
				t.Fatalf("erin's row records no hold after her token's request was refused: the refusal did not come from the refresh it made")
			}
		})
	}
}

func TestAHoldDropsCachedCredentialsOnTheWritingProcess(t *testing.T) {
	hold := testserver.NewGoogleHold(t)
	const person = "ada@" + testserver.HoldTestDomain
	hold.SignIn(person, "g-ada")
	token := testserver.PersonalTokenOwnedBy(t, hold.Database, person, model.ScopePerson)
	generation, err := hold.Sessions.EnsureSession(t.Context(), person)
	if err != nil {
		t.Fatalf("ensure the signed-in generation: %v", err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(person, generation, apitest.TestSigningKey, false))
	if err != nil {
		t.Fatal(err)
	}
	fake := clocktest.New(time.Now())
	first, second := identity.NewCache(fake), identity.NewCache(fake)
	hold.Membership.Cache = first
	build := func(cache *identity.Cache) (http.Handler, identity.CookieIdentity) {
		membership := &identity.Membership{
			People: hold.People, SignIn: hold.Flow, Rule: hold.Rule, Cache: cache,
		}
		handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: hold.Database, Standing: membership, IdentityCache: cache})
		return handler, identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: hold.Sessions, Membership: membership, Cache: cache}
	}
	writer, writerCookie := build(first)
	reader, readerCookie := build(second)
	askToken := func(server http.Handler) *httptest.ResponseRecorder {
		return apitest.AgentRequest(t, server, http.MethodGet, "/api/v1/whoami", nil, token)
	}
	askCookie := func(browser identity.CookieIdentity) (string, error) {
		r := httptest.NewRequest(http.MethodGet, "https://dispatch.example/", nil)
		r.AddCookie(cookie)
		return browser.Login(r)
	}
	requireLive := func(what string, server http.Handler, browser identity.CookieIdentity) {
		t.Helper()
		if response := askToken(server); response.Code != http.StatusOK {
			t.Fatalf("%s token = %d %s, want 200", what, response.Code, response.Body.String())
		}
		if who, err := askCookie(browser); err != nil || who != person {
			t.Fatalf("%s cookie = %q, %v, want %s", what, who, err, person)
		}
	}
	requireRefused := func(what string, server http.Handler, browser identity.CookieIdentity) {
		t.Helper()
		requireHeldRefusal(t, askToken(server), what+" personal token")
		if who, err := askCookie(browser); !errors.Is(err, identity.ErrNoIdentity) || who != "" {
			t.Fatalf("%s cookie = %q, %v, want no identity", what, who, err)
		}
	}
	requireLive("first process before the hold", writer, writerCookie)
	requireLive("second process before the hold", reader, readerCookie)
	hold.Google.RefuseRefreshOf(person)
	hold.ConfirmedAgo(person, 2*identity.MembershipMaxAge)
	if _, err := hold.Membership.Confirm(t.Context(), person); !errors.Is(err, identity.ErrEndedHeld) || !hold.RecordsAHold(person) {
		t.Fatalf("refresh did not commit the hold: %v", err)
	}
	requireRefused("writing process immediately after the hold", writer, writerCookie)
	fake.Advance(identity.IdentityCacheTTL - time.Nanosecond)
	requireLive("second process just before its entries expire", reader, readerCookie)
	fake.Advance(time.Nanosecond)
	requireRefused("second process at the cache deadline", reader, readerCookie)
	requireRefused("second process reusing its refreshed held entry", reader, readerCookie)
}

func TestARuleThatHoldsNobodyLeavesARecordedHoldUnread(t *testing.T) {
	t.Parallel()
	testserver.RequireHoldDatabase(t)
	for _, rule := range []struct {
		name string
		rule identity.SignInRule
		held bool
	}{
		{"the sign-in pool's rule", identity.GroupRule{Group: "dispatch-members"}, false},
		{"the Google rule", identity.DomainRule{Domain: testserver.HoldTestDomain}, true},
	} {
		t.Run(rule.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			people := peoplestore.NewPgPeopleStore(database.Pool, apitest.TestSigningKey, nil)
			membership := &identity.Membership{People: people, Rule: rule.rule}
			handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database, Standing: membership})
			token := testserver.PersonalTokenOwnedBy(t, database, "alice", model.ScopePerson)
			holdPerson(t, database, "alice", "")
			response := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, token)
			if !rule.held {
				if response.Code != http.StatusOK {
					t.Fatalf("alice's token under %s, her row recording a hold: GET /api/v1/whoami = %d %s, want 200", rule.name, response.Code, response.Body.String())
				}
				return
			}
			requireHeldRefusal(t, response, "alice's token under "+rule.name+", her row recording a hold: GET /api/v1/whoami")
		})
	}
}

func TestATokenWhoseHoldCannotBeReadIsRefusedUnavailable(t *testing.T) {
	t.Parallel()
	testserver.RequireHoldDatabase(t)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Standing: testserver.HoldStandingAnswers{}})
	token := testserver.PersonalTokenOwnedBy(t, database, "alice", model.ScopePerson)
	confirm := func(age string) {
		t.Helper()
		if _, err := database.Pool.Exec(context.Background(), `
			update people set refresh_token = 'sealed', confirmed_at = now() - $2::interval where email = $1
		`, "alice", age); err != nil {
			t.Fatalf("date alice's confirmation %s back: %v", age, err)
		}
		served.Deps.IdentityCache.ForgetLogin("alice")
	}

	confirm("2 hours")
	response := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, token)
	if response.Code != http.StatusServiceUnavailable || apitest.DecodeBody[apitest.RefusalAnswer](t, response).Code != "IDENTITY_UNAVAILABLE" {
		t.Fatalf("alice's token, her confirmation two hours old and Standing unable to answer: GET /api/v1/whoami = %d %s, want 503 IDENTITY_UNAVAILABLE", response.Code, response.Body.String())
	}
	confirm("0 seconds")
	if response := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, token); response.Code != http.StatusOK {
		t.Fatalf("alice's token, confirmed now, which the row decides without Standing: GET /api/v1/whoami = %d %s, want 200", response.Code, response.Body.String())
	}
}

func TestARefusedPersonalTokenRecordsNoUseUntilAdmitted(t *testing.T) {
	t.Parallel()
	testserver.RequireHoldDatabase(t)
	for _, row := range []struct {
		name   string
		cached bool
	}{
		{"recorded hold released at sign-in", false},
		{"standing released on a cache hit", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			const person = "alice"
			standing := testserver.HoldStandingAnswers{person: {Held: true}}
			cache := identity.NewCache(clocktest.New(time.Now()))
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Standing: standing, IdentityCache: cache})
			token := testserver.PersonalTokenOwnedBy(t, database, person, model.ScopePerson)
			hash := sha256.Sum256([]byte(token))
			ctx := t.Context()
			if _, err := database.Pool.Exec(ctx, `insert into people (email, signed_in_at) values ($1, now() - interval '3 hours')
				on conflict (email) do update set signed_in_at = excluded.signed_in_at`, person); err != nil {
				t.Fatal(err)
			}
			if row.cached {
				if _, err := database.Pool.Exec(ctx, `update people set refresh_token = 'sealed',
					confirmed_at = now() - interval '2 hours' where email = $1`, person); err != nil {
					t.Fatal(err)
				}
			} else {
				holdPerson(t, database, person, "")
			}
			used := func() *time.Time {
				t.Helper()
				var at *time.Time
				if err := database.Pool.QueryRow(ctx, `select last_used_at from agent_tokens where token_hash = $1`, hash[:]).Scan(&at); err != nil {
					t.Fatal(err)
				}
				return at
			}
			get := func() *httptest.ResponseRecorder {
				return apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, token)
			}
			if at := used(); at != nil {
				t.Fatalf("the newly minted token was already used at %v", at)
			}
			requireHeldRefusal(t, get(), "the never-used token during the hold")
			if at := used(); at != nil {
				t.Fatalf("the refused request wrote last_used_at %v, want null", at)
			}
			if row.cached {
				if _, kept := cache.Token(hash); !kept {
					t.Fatal("the refused request left no cached token for the release check")
				}
				standing[person] = identity.Standing{}
			} else {
				releasePerson(t, database, person)
				cache.ForgetLogin(person)
			}
			if got := get(); got.Code != http.StatusOK {
				t.Fatalf("the same token after release: %d %s, want 200", got.Code, got.Body)
			}
			first := used()
			if first == nil {
				t.Fatal("the first admitted request after release wrote no last_used_at")
			}
			if got := get(); got.Code != http.StatusOK {
				t.Fatalf("the next admitted request: %d %s, want 200", got.Code, got.Body)
			}
			if at := used(); at == nil || !at.Equal(*first) {
				t.Fatalf("the next admitted request changed last_used_at from %v to %v inside one minute", first, at)
			}
		})
	}
}

type heldDecisionRoute struct {
	name, method, path, body, relayed string
}

var heldDecisionRoutes = []heldDecisionRoute{
	{"the v1 approve", http.MethodPost, "/api/v1/credential-requests/rec1/approve", `{"code":"ABCD-1234"}`, "POST /v1/credential-requests/rec1/approve"},
	{"the v1 deny", http.MethodPost, "/api/v1/credential-requests/rec1/deny", `{"code":"ABCD-1234"}`, "POST /v1/credential-requests/rec1/deny"},
	{"the v2 state approved", http.MethodPut, "/api/v2/credential-requests/rec1/state", `{"state":"approved","code":"ABCD-1234"}`, "POST /v1/credential-requests/rec1/approve"},
	{"the v2 state denied", http.MethodPut, "/api/v2/credential-requests/rec1/state", `{"state":"denied","code":"ABCD-1234"}`, "POST /v1/credential-requests/rec1/deny"},
}

func decideWhileTheBodyArrives(t *testing.T, handler http.Handler, request *http.Request, body string, during func()) *httptest.ResponseRecorder {
	t.Helper()
	reader, writer := io.Pipe()
	request.Body, request.ContentLength = reader, int64(len(body))
	request.Header.Set("Content-Type", "application/json")
	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		_ = reader.CloseWithError(io.ErrUnexpectedEOF)
		responses <- response
	}()
	if _, err := writer.Write([]byte(body[:1])); err != nil {
		response := apitest.AwaitResponse(t, responses)
		t.Fatalf("the server answered %d %s before it read the body (%v)", response.Code, response.Body.String(), err)
	}
	during()
	if _, err := writer.Write([]byte(body[1:])); err != nil {
		t.Fatalf("send the rest of the body: %v", err)
	}
	_ = writer.Close()
	return apitest.AwaitResponse(t, responses)
}

func TestAHeldApproverRelaysNoApproval(t *testing.T) {
	t.Parallel()
	testserver.RequireHoldDatabase(t)
	broker := apitest.NewFakeBrokerRig(t)
	broker.BodyByRoute["POST /v1/machine-logins/lookup"] = `{"record_id":"rec1","kind":"launcher_credential","state":"pending"}`
	stub := ciphertokentest.NewStubBroker(t)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		IdentityTestOptions: testserver.IdentityTestOptions{AgentSecretsURL: broker.Server.URL, BrokerTokens: apitest.StubBrokerTokens(t, stub)},
		Standing:            testserver.HoldStandingAnswers{},
	})
	personal := testserver.PersonalTokenOwnedBy(t, database, "alice", model.ScopePerson, model.ScopeApprove)
	brokerCaller := testserver.NewBrokerCaller(t)
	const brokerToken, sessionToken = "alices-approve-only-token", "alices-session-token"
	stub.Says(brokerToken, apitest.ApproveOnlyAnswer(brokerCaller.Jkt))
	stub.Says(sessionToken, apitest.PersonScopedTokenAnswer(brokerCaller.Jkt))
	for _, credential := range []struct {
		name    string
		earlier string
		request func(route heldDecisionRoute) *http.Request
		whoami  func() *http.Request
	}{
		{"alice's personal token", "", func(route heldDecisionRoute) *http.Request {
			request := httptest.NewRequest(route.method, route.path, nil)
			request.Header.Set("Authorization", "Bearer "+personal)
			return request
		}, nil},
		{"alice's broker token", "", func(route heldDecisionRoute) *http.Request {
			return brokerCaller.Presenting(t, route.method, route.path, brokerToken, nil)
		}, func() *http.Request {
			return brokerCaller.Presenting(t, http.MethodGet, "/api/v1/whoami", sessionToken, nil)
		}},
		{"alice's browser", "g-alices-earlier-account", func(route heldDecisionRoute) *http.Request {
			request := httptest.NewRequest(route.method, route.path, nil)
			request.Header.Set("X-Dispatch-User", "alice")
			return request
		}, nil},
	} {
		for _, route := range heldDecisionRoutes {
			t.Run(credential.name+", "+route.name, func(t *testing.T) {
				priorRelays := broker.RelaysSince(0)
				if response := decideWhileTheBodyArrives(t, handler, credential.request(route), route.body, func() {}); response.Code != http.StatusOK {
					t.Fatalf("the decision while alice is not held = %d %s, want 200", response.Code, response.Body.String())
				}
				relayed := broker.RelaysSince(len(priorRelays))
				found := false
				for _, call := range relayed {
					found = found || call.Route == route.relayed
				}
				if !found {
					t.Fatalf("the decision while alice is not held reached the broker as %v, want %s among them", relayed, route.relayed)
				}
				if credential.whoami != nil {
					if response := serveHeldRequest(handler, credential.whoami()); response.Code != http.StatusOK {
						t.Fatalf("GET /api/v1/whoami with %s's session token while she is not held = %d %s, want 200", credential.name, response.Code, response.Body.String())
					}
				}

				before := len(broker.RelaysSince(0))
				defer func() {
					releasePerson(t, database, "alice")
					served.Deps.IdentityCache.ForgetLogin("alice")
				}()
				response := decideWhileTheBodyArrives(t, handler, credential.request(route), route.body, func() {
					holdPerson(t, database, "alice", credential.earlier)
					served.Deps.IdentityCache.ForgetLogin("alice")
				})
				refusal := requireHeldRefusal(t, response, "the decision whose body arrived once alice was held")
				if credential.earlier != "" && !strings.Contains(refusal.Error, "alice") {
					t.Fatalf("the refusal of a decision at the address another account signed in to says %q, want it to name the address alice", refusal.Error)
				}
				for _, relay := range broker.RelaysSince(before) {
					if strings.HasPrefix(relay.Route, "POST /v1/credential-requests/") {
						t.Fatalf("the decision whose body arrived once alice was held reached the broker as %s, want no decision relayed", relay.Route)
					}
				}
				if credential.whoami != nil {
					requireHeldRefusal(t, serveHeldRequest(handler, credential.whoami()), "GET /api/v1/whoami with "+credential.name+"'s session token while she is held")
				}
			})
		}
	}
	t.Run("alice's broker token, held by the broker's answer alone", func(t *testing.T) {
		const heldToken, heldSession = "alices-approve-only-token-the-broker-answers-held", "alices-session-token-the-broker-answers-held"
		held, heldSessionAnswer := apitest.ApproveOnlyAnswer(brokerCaller.Jkt), apitest.PersonScopedTokenAnswer(brokerCaller.Jkt)
		held.Held, heldSessionAnswer.Held = true, true
		stub.Says(heldToken, held)
		stub.Says(heldSession, heldSessionAnswer)
		const words = "Dispatch holds alice's credentials; they work again once Dispatch confirms them"
		if refusal := requireHeldRefusal(t, serveHeldRequest(handler, brokerCaller.Presenting(t, http.MethodGet, "/api/v1/whoami", heldSession, nil)),
			"GET /api/v1/whoami with a broker token the broker answers held, alice's row recording no hold"); refusal.Error != words {
			t.Fatalf("the refusal of a broker token the broker answers held says %q, want the Envoy listener's words %q", refusal.Error, words)
		}
		before := len(broker.RelaysSince(0))
		approve := heldDecisionRoutes[0]
		requireHeldRefusal(t, serveHeldRequest(handler, heldRequestWithBody(brokerCaller.Presenting(t, approve.method, approve.path, heldToken, nil), approve.body)),
			"the approve sent with a broker token the broker answers held")
		for _, relay := range broker.RelaysSince(before) {
			if strings.HasPrefix(relay.Route, "POST /v1/credential-requests/") {
				t.Fatalf("the approve sent with a broker token the broker answers held reached the broker as %s, want no decision relayed", relay.Route)
			}
		}
	})
}

func serveHeldRequest(handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func heldRequestWithBody(request *http.Request, body string) *http.Request {
	request.Body, request.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
	request.Header.Set("Content-Type", "application/json")
	return request
}

func TestAMintAtAnAddressAnotherAccountHoldsIsRefused(t *testing.T) {
	t.Parallel()
	testserver.RequireHoldDatabase(t)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Standing: testserver.HoldStandingAnswers{}})
	token := apitest.MintAgentToken(t, handler)
	countTokens := func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from agent_tokens where owner = 'alice' and scopes = '{person,approve}'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	holdPerson(t, database, "alice", "g-alices-earlier-account")
	before := countTokens()
	for _, write := range []struct {
		name, method, path string
		body               any
	}{
		{"the v1 mint", http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "after another account signed in"}},
		{"the v2 mint", http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{"name": "after another account signed in"}},
		{"the v1 scope change", http.MethodPatch, "/api/v1/me/agent-tokens/" + token.ID, map[string]any{"scopes": []string{"person", "approve", "p0"}}},
		{"the v2 scope change", http.MethodPatch, "/api/v2/me/agent-tokens/" + token.ID, map[string]any{"scopes": []string{"person", "approve", "p0"}}},
	} {
		refusal := requireHeldRefusal(t, apitest.DispatchRequest(t, handler, write.method, write.path, write.body, "alice"),
			write.name+" by alice's browser while another account's sign-in holds her address")
		if !strings.Contains(refusal.Error, "alice") {
			t.Fatalf("%s's refusal says %q, want it to name the address alice", write.name, refusal.Error)
		}
	}
	if after := countTokens(); after != before {
		t.Fatalf("alice holds %d tokens of person and approve after the refused writes, %d before: a refused mint or scope change wrote", after, before)
	}

	releasePerson(t, database, "alice")
	holdPerson(t, database, "alice", "")
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "under a hold Google's refusal records"}, "alice")
	requireHeldRefusal(t, response, "a mint while Google's recorded refusal stands")
	if after := countTokens(); after != before {
		t.Fatalf("a mint under Google's recorded refusal added a token: count=%d, before=%d", after, before)
	}
}
