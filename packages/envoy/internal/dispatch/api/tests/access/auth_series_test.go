//go:build testhooks

package access_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const whoamiTarget = "/api/v1/whoami"

func authCounts(t *testing.T, registry *metrics.Registry) map[core.AuthCredentialForTest]int64 {
	t.Helper()
	counts := map[core.AuthCredentialForTest]int64{}
	prefix := api.AuthSecondsMetricForTest + `_count{credential="`
	for line := range strings.Lines(apitest.Scrape(t, registry)) {
		rest, ok := strings.CutPrefix(line, prefix)
		if !ok {
			continue
		}
		label, count, ok := strings.Cut(strings.TrimSpace(rest), `"} `)
		if !ok {
			t.Fatalf("read the series' count line %q: it is not %s<label>\"} <count>", line, prefix)
		}
		value, err := strconv.ParseInt(count, 10, 64)
		if err != nil {
			t.Fatalf("read the series' count line %q: %v", line, err)
		}
		counts[core.AuthCredentialForTest(label)] = value
	}
	return counts
}

func authSum(t *testing.T, registry *metrics.Registry, label core.AuthCredentialForTest) float64 {
	t.Helper()
	prefix := api.AuthSecondsMetricForTest + `_sum{credential="` + string(label) + `"} `
	for line := range strings.Lines(apitest.Scrape(t, registry)) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), prefix); ok {
			sum, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatalf("read the series' sum line %q: %v", line, err)
			}
			return sum
		}
	}
	return 0
}

func requireAuthMoved(t *testing.T, what string, before, after, want map[core.AuthCredentialForTest]int64) {
	t.Helper()
	moved := map[core.AuthCredentialForTest]int64{}
	for label, count := range after {
		if by := count - before[label]; by != 0 {
			moved[label] = by
		}
	}
	if !maps.Equal(moved, want) {
		t.Errorf("%s moved the series' counts by %v, want %v", what, moved, want)
	}
}

type authRow struct {
	name   string
	want   core.AuthCredentialForTest
	status int
	send   func() *httptest.ResponseRecorder
}

func (row authRow) requireTimedOnce(t *testing.T, registry *metrics.Registry) {
	t.Helper()
	before := authCounts(t, registry)
	if response := row.send(); response.Code != row.status {
		t.Errorf("%s: status %d, want %d: %s", row.name, response.Code, row.status, response.Body.String())
	}
	requireAuthMoved(t, row.name, before, authCounts(t, registry), map[core.AuthCredentialForTest]int64{row.want: 1})
}

func TestEachRequestIsTimedOnceUnderItsCredential(t *testing.T) {
	t.Parallel()
	t.Run("on a header server", func(t *testing.T) {
		t.Parallel()
		registry := metrics.New()
		issuer := apitest.NewServiceTokenIssuer(t)
		handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Metrics: registry, Oidc: issuer.Verifier(t)})
		personal := apitest.MintAgentToken(t, handler).Token
		serviceAccount := issuer.MintMethod(t, apitest.ServiceTokenAudience)
		for _, row := range []authRow{
			{"header identity", core.AuthHeaderForTest, http.StatusOK, func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, http.MethodGet, whoamiTarget, nil, "alice")
			}},
			{"a personal token", core.AuthPersonalTokenForTest, http.StatusOK, func() *httptest.ResponseRecorder {
				return apitest.AgentRequest(t, handler, http.MethodGet, whoamiTarget, nil, personal)
			}},
			{"the shared token", core.AuthSharedTokenForTest, http.StatusOK, func() *httptest.ResponseRecorder {
				return apitest.AgentRequest(t, handler, http.MethodGet, whoamiTarget, nil, "agent-token")
			}},
			{"a service-account token", core.AuthServiceTokenForTest, http.StatusOK, func() *httptest.ResponseRecorder {
				return apitest.AgentRequest(t, handler, http.MethodGet, whoamiTarget, nil, serviceAccount)
			}},
			{"no credential", core.AuthNoneForTest, http.StatusUnauthorized, func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, http.MethodGet, whoamiTarget, nil, "")
			}},
		} {
			row.requireTimedOnce(t, registry)
		}
	})
	t.Run("on a cookie server", func(t *testing.T) {
		t.Parallel()
		registry := metrics.New()
		database := storetest.Open(t)
		sessions := peoplestore.NewPgSessionStore(database.Pool)
		logins := &apitest.CountedLogins{Identity: identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: sessions}}
		handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, Metrics: registry, Identity: logins})
		const person = "alice@d.example"
		apitest.SeedPeople(t, database, person)
		generation, err := sessions.EnsureSession(context.Background(), person)
		if err != nil {
			t.Fatalf("establish the session: %v", err)
		}
		cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(person, generation, apitest.TestSigningKey, false))
		if err != nil {
			t.Fatalf("parse the session cookie: %v", err)
		}
		send := func(to http.Handler, method, target string, body any) *httptest.ResponseRecorder {
			request := apitest.NewDispatchRequest(t, method, target, body, "")
			request.AddCookie(cookie)
			response := httptest.NewRecorder()
			to.ServeHTTP(response, request)
			return response
		}
		signedIn := func(method, target string, body any) *httptest.ResponseRecorder {
			return send(handler, method, target, body)
		}

		authRow{"a sign-in cookie", core.AuthCookieForTest, http.StatusOK, func() *httptest.ResponseRecorder {
			return signedIn(http.MethodGet, whoamiTarget, nil)
		}}.requireTimedOnce(t, registry)

		if created := signedIn(http.MethodPost, "/api/v1/projects", map[string]string{"key": "TEST", "name": "Test"}); created.Code != http.StatusCreated {
			t.Fatalf("create the project: status=%d body=%s", created.Code, created.Body.String())
		}
		looked := logins.Looked.Load()
		authRow{"an issue create", core.AuthCookieForTest, http.StatusCreated, func() *httptest.ResponseRecorder {
			return signedIn(http.MethodPost, "/api/v1/issues", map[string]string{"project": "TEST", "title": "Timed once"})
		}}.requireTimedOnce(t, registry)
		if resolved := logins.Looked.Load() - looked; resolved != 1 {
			t.Errorf("the issue create resolved its caller %d times, want once: the caller gate decides it for the request", resolved)
		}
		twice := api.ServerTimeAuthForTest(served, func(w http.ResponseWriter, r *http.Request) {
			for range 2 {
				if _, _, err := api.ServerOptionalActorForTest(served, r); err != nil {
					t.Errorf("resolve the signed-in caller: %v", err)
				}
			}
			w.WriteHeader(http.StatusNoContent)
		})
		looked = logins.Looked.Load()
		authRow{"a request that resolves its caller twice", core.AuthCookieForTest, http.StatusNoContent, func() *httptest.ResponseRecorder {
			return send(twice, http.MethodGet, whoamiTarget, nil)
		}}.requireTimedOnce(t, registry)
		if resolved := logins.Looked.Load() - looked; resolved != 2 {
			t.Errorf("the request resolved its caller %d times, want 2: the row shows one observation of several resolutions", resolved)
		}
	})
	t.Run("on a server whose agents present the broker's tokens", func(t *testing.T) {
		t.Parallel()
		registry := metrics.New()
		rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Metrics: registry})
		caller := testserver.NewBrokerCaller(t)
		const presented = "a-token-the-broker-holds-live"
		rig.Broker.Says(presented, apitest.LiveNamedToken(caller.Jkt))
		authRow{"a broker-issued token", core.AuthBrokerTokenForTest, http.StatusOK, func() *httptest.ResponseRecorder {
			return rig.Serve(caller.Presenting(t, http.MethodGet, whoamiTarget, presented, nil))
		}}.requireTimedOnce(t, registry)
	})
	t.Run("on an IAP server", func(t *testing.T) {
		t.Parallel()
		registry := metrics.New()
		database := storetest.Open(t)
		keys := apitest.NewIAPSocketKeys(t, database, clock.Real())
		handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database, Metrics: registry, Identity: keys.Identity})
		assertion := keys.Assertion(t, time.Now().Add(9*time.Minute))
		authRow{"an IAP assertion", core.AuthIAPForTest, http.StatusOK, func() *httptest.ResponseRecorder {
			request := apitest.NewDispatchRequest(t, http.MethodGet, whoamiTarget, nil, "")
			maps.Copy(request.Header, assertion)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			return response
		}}.requireTimedOnce(t, registry)
	})
}

// sign-in (refuseDocumentSocketCredential). The API's Identity is the cookie identity counting its
func newAuthSocketRig(t *testing.T, check time.Duration, fake *clocktest.Fake, registry *metrics.Registry, verifier ...func(*ciphertoken.Options)) *testserver.DocumentSocketTokenRig {
	t.Helper()
	database := storetest.Open(t)
	rig := &testserver.DocumentSocketTokenRig{Sessions: peoplestore.NewPgSessionStore(database.Pool), Broker: ciphertokentest.NewStubBroker(t)}
	rig.Verifier = apitest.StubBrokerTokens(t, rig.Broker, append([]func(*ciphertoken.Options){func(o *ciphertoken.Options) { o.Now = fake.Now }}, verifier...)...)(database)
	person := identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: rig.Sessions}
	rig.Logins = &apitest.CountedLogins{Identity: person}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker, Identity: person, Settle: time.Hour})
	testcleanup.Add(t, func() { _ = documents.Shutdown(context.Background()) })
	deps, err := api.NewDeps(api.DepsInput{
		Store: database, Identity: rig.Logins, AgentTokens: apitest.SharedAgentTokens(t, "agent-token"),
		ServerURL: apitest.TestServerURL, Docs: documents, Events: broker, BrokerTokens: rig.Verifier, CredentialCheck: check, Clock: fake,
		Metrics: registry,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	deps.LiveSocketClock = clocktest.Held()
	deps.LiveSocketPingClock = clocktest.Held()
	mux := http.NewServeMux()
	rig.Served = api.RegisterForTest(mux, t.Context(), deps)
	testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, rig.Served) })
	rig.Api = mux
	rig.Sockets = &apitest.ServedSockets{Finished: make(map[string]chan struct{})}
	rig.Server = httptest.NewServer(rig.Sockets.Serve(mux.ServeHTTP))
	testcleanup.Add(t, rig.Server.Close)

	apitest.SeedPeople(t, database, apitest.DocumentSocketPerson)
	generation, err := rig.Sessions.EnsureSession(context.Background(), apitest.DocumentSocketPerson)
	if err != nil {
		t.Fatalf("establish the session: %v", err)
	}
	if rig.Cookie, err = http.ParseSetCookie(auth.IssueSessionCookie(apitest.DocumentSocketPerson, generation, apitest.TestSigningKey, false)); err != nil {
		t.Fatalf("parse the session cookie: %v", err)
	}
	return rig
}

func TestASocketUpgradeIsTimedOnceAndItsChecksAreNot(t *testing.T) {
	t.Parallel()
	const check = 250 * time.Millisecond
	for _, socket := range []struct {
		name    string
		prepare func(*testing.T, *testserver.DocumentSocketTokenRig)
		open    func(*testing.T, *testserver.DocumentSocketTokenRig)
	}{
		{
			name:    "the live socket",
			prepare: func(*testing.T, *testserver.DocumentSocketTokenRig) {},
			open: func(t *testing.T, rig *testserver.DocumentSocketTokenRig) {
				testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.Server.URL, "http")+core.LiveSocketPatternForTest+"?"+contracts.LiveSocketWebBuildParam+"=dev",
					http.Header{"Cookie": {rig.Cookie.Name + "=" + rig.Cookie.Value}})
			},
		},
		{
			name:    "the document socket",
			prepare: func(t *testing.T, rig *testserver.DocumentSocketTokenRig) { rig.CreateSpec(t) },
			open: func(t *testing.T, rig *testserver.DocumentSocketTokenRig) {
				rig.OpenDocument(t, rig.ArtifactID, true, nil)
			},
		},
	} {
		t.Run(socket.name, func(t *testing.T) {
			t.Parallel()
			registry := metrics.New()
			fake := clocktest.New(time.Now())
			opened := fake.Now()
			rig := newAuthSocketRig(t, check, fake, registry)
			socket.prepare(t, rig)

			before := authCounts(t, registry)
			socket.open(t, rig)
			upgraded := authCounts(t, registry)
			requireAuthMoved(t, socket.name+"'s upgrade", before, upgraded, map[core.AuthCredentialForTest]int64{core.AuthCookieForTest: 1})

			apitest.ResolvedThrough(t, fake, opened.Add(check), 20, check, rig.Logins)
			requireAuthMoved(t, fmt.Sprintf("20 checks of %s", socket.name), upgraded, authCounts(t, registry), map[core.AuthCredentialForTest]int64{})
		})
	}
}

// A broker token's socket upgrade whose kept answer ended while it spent its proof waits for the
// broker's fresh answer (ciphertoken.Verifier.VerifyHeld), and its one observation holds that
// wait: the live socket's and the document socket's upgrade spends its proof while the server's
// clock moves half a check past the end of the answer its verification read (heldProofStore),
// then asks the broker again, and the broker holds that ask for half a second of the real clock,
// which authTime reads (slowIntrospectTransport). The upgrade is answered 101 and observed once,
// under broker_token, with at least that half second.
//
// Control: decideBrokerToken ending its span before the verification (brokerTokenActor) runs
// leaves the held ask out of both upgrades' observations, and both subtests fail at the observed
// time.
func TestABrokerUpgradesFreshAskIsInItsObservedAuthTime(t *testing.T) {
	t.Parallel()
	const check, hold = time.Second, 500 * time.Millisecond
	for _, socket := range []struct {
		name     string
		document bool
	}{{"the live socket", false}, {"the document socket", true}} {
		t.Run(socket.name, func(t *testing.T) {
			t.Parallel()
			registry := metrics.New()
			fake := clocktest.New(time.Now())
			opened := fake.Now()
			spends, transport := newHeldProofStore(), &slowIntrospectTransport{}
			rig := newAuthSocketRig(t, check, fake, registry, func(o *ciphertoken.Options) {
				o.Replay = spends
				o.HTTP = &http.Client{Transport: transport}
			})
			(*api.ServerSocketCheckBoundForTest(rig.Served)) = time.Hour
			caller := testserver.NewBrokerCaller(t)
			const token = "a-token-whose-upgrade-asks-the-broker-afresh"
			answer, path := apitest.LiveNamedTokenAt(caller.Jkt, opened), core.LiveSocketPatternForTest
			if socket.document {
				rig.CreateSpec(t)
				answer.ProjectScope, answer.Projects = cipheroauth.ProjectScopePerson, nil
				path = "/ws/doc/" + rig.ArtifactID
			}
			rig.Broker.Says(token, answer)
			before, spent := authCounts(t, registry), authSum(t, registry, core.AuthBrokerTokenForTest)
			releaseSpend := spends.holdNext(t)
			upgrade := dialHeld(t, "ws"+strings.TrimPrefix(rig.Server.URL, "http")+path,
				apitest.PresentedHeaders(caller.Presenting(t, http.MethodGet, path, token, nil)))
			testwait.Receive(t, "the upgrade's spend of its proof", spends.entered)
			fake.Set(opened.Add(apitest.BrokerAnswerHolds() + check/2))
			started, release := transport.Hold(t)
			releaseSpend()
			testwait.Receive(t, "the upgrade's fresh ask of the broker", started)
			testwait.Span(t, hold, "authTime reads the real clock, which no fake clock moves, so the broker holds its fresh ask that long on it for the upgrade's observation to show the ask")
			release()
			testwait.Receive(t, "the upgrade's answer once the broker answered its fresh ask", upgrade.answered)
			if upgrade.err != nil {
				t.Fatalf("%s's upgrade that asked the broker afresh was answered %s (%v), want 101", socket.name, upgrade.Answer(), upgrade.err)
			}
			requireAuthMoved(t, socket.name+"'s upgrade", before, authCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthBrokerTokenForTest: 1})
			if observed := authSum(t, registry, core.AuthBrokerTokenForTest) - spent; observed < hold.Seconds() {
				t.Errorf("%s's upgrade was observed with %.3f s on authentication, want at least the %s the broker held its fresh ask", socket.name, observed, hold)
			}
		})
	}
}

func TestARouteThatResolvesNoCallerRecordsNoAuthTime(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Metrics: registry})
	for _, target := range []string{"/api/v1", "/api/v1/schema/blocks", "/api/v2", "/api/v2/block-schema"} {
		for _, login := range []string{"alice", ""} {
			if response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login); response.Code != http.StatusOK {
				t.Errorf("GET %s as %q: status %d, want 200: %s", target, login, response.Code, response.Body.String())
			}
		}
	}
	if counts := authCounts(t, registry); len(counts) != 0 {
		t.Errorf("the routes that resolve no caller were observed %v, want never", counts)
	}
}

func TestTimeAuthAndTimeSignInTimeNonTableMounts(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	database := storetest.Open(t)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	const person = "alice@d.example"
	apitest.SeedPeople(t, database, person)
	generation, err := sessions.EnsureSession(context.Background(), person)
	if err != nil {
		t.Fatalf("establish the session: %v", err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(person, generation, apitest.TestSigningKey, false))
	if err != nil {
		t.Fatalf("parse the session cookie: %v", err)
	}
	cookieIdentity := identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: sessions}
	headerIdentity := identity.HeaderIdentity{People: peoplestore.NewPgPeopleStore(database.Pool, apitest.TestSigningKey, nil)}

	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker, Settle: time.Hour})
	testcleanup.Add(t, func() { _ = documents.Shutdown(context.Background()) })
	deps, err := api.NewDeps(api.DepsInput{Store: database, Docs: documents, Events: broker, Identity: cookieIdentity, Metrics: registry})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	background := api.Register(mux, t.Context(), deps)
	testcleanup.Add(t, background.Wait)

	serve := func(signIn identity.Identity, r *http.Request) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		background.TimeAuth(func(w http.ResponseWriter, req *http.Request) {
			if _, err := access.TimeSignIn(signIn, req); err != nil {
				identity.WriteError(w, err)
				return
			}
			w.WriteHeader(http.StatusOK)
		})(response, r)
		return response
	}

	for _, row := range []authRow{
		{"cookie through TimeSignIn", core.AuthCookieForTest, http.StatusOK, func() *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, "/auth/whoami", nil)
			req.AddCookie(cookie)
			return serve(cookieIdentity, req)
		}},
		{"no cookie through TimeSignIn", core.AuthNoneForTest, http.StatusUnauthorized, func() *httptest.ResponseRecorder {
			return serve(cookieIdentity, httptest.NewRequest(http.MethodGet, "/auth/whoami", nil))
		}},
		{"header through TimeSignIn", core.AuthHeaderForTest, http.StatusOK, func() *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, "/auth/whoami", nil)
			req.Header.Set(identity.UserHeader, person)
			return serve(headerIdentity, req)
		}},
		{"no header through TimeSignIn", core.AuthNoneForTest, http.StatusUnauthorized, func() *httptest.ResponseRecorder {
			return serve(headerIdentity, httptest.NewRequest(http.MethodGet, "/auth/whoami", nil))
		}},
	} {
		row.requireTimedOnce(t, registry)
	}

	before := authCounts(t, registry)
	unlabelled := httptest.NewRecorder()
	background.TimeAuth(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})(unlabelled, httptest.NewRequest(http.MethodGet, "/auth/start", nil))
	if unlabelled.Code != http.StatusNoContent {
		t.Fatalf("unlabelled handler: status %d, want 204", unlabelled.Code)
	}
	requireAuthMoved(t, "a TimeAuth handler that resolves no credential", before, authCounts(t, registry), map[core.AuthCredentialForTest]int64{})

	unwrapped := httptest.NewRequest(http.MethodGet, "/auth/whoami", nil)
	unwrapped.AddCookie(cookie)
	got, err := access.TimeSignIn(cookieIdentity, unwrapped)
	if err != nil || got != person {
		t.Fatalf("TimeSignIn on an unwrapped request = %q, %v; want %q, nil", got, err, person)
	}
	requireAuthMoved(t, "TimeSignIn without TimeAuth", before, authCounts(t, registry), map[core.AuthCredentialForTest]int64{})
}

func authSpent(timed *core.AuthTimeForTest) (time.Duration, int, core.AuthCredentialForTest) {
	core.AuthTimeMuForTest(timed).Lock()
	defer core.AuthTimeMuForTest(timed).Unlock()
	return core.AuthTimeSpentForTest(timed), core.AuthTimeOpenForTest(timed), core.AuthTimeCredentialForTest(timed)
}

func sessionCookie(t testing.TB, person string) *http.Cookie {
	t.Helper()
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(person, 1, apitest.TestSigningKey, false))
	if err != nil {
		t.Fatalf("parse the session cookie: %v", err)
	}
	return cookie
}

func passTime(t testing.TB, d time.Duration) {
	t.Helper()
	testwait.Idle(t, d, "authTime's spans read time.Now and arm no timer of their own, so this span is the only time that passes")
}

// A span of authentication work that starts while another is open adds nothing of its own: the
// outer span's time holds it, counted once when the outer span stops, and a span after them adds
// its own. The spans read the real clock, which only a testwait.Bubble's own clock moves here.
//
// Control: a stop that adds its span's time whether or not another is still open fails at the
// inner span's stop.
func TestAnAuthSpanInsideAnotherAddsNothingOfItsOwn(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		timed := &core.AuthTimeForTest{}
		core.AuthTimeStartForTest(timed)
		passTime(t, time.Second)
		core.AuthTimeStartForTest(timed)
		passTime(t, 2*time.Second)
		core.AuthTimeStopForTest(timed)
		if spent, open, _ := authSpent(timed); spent != 0 || open != 1 {
			t.Fatalf("after the inner span's stop the request had spent %s with %d spans open, want nothing until the outer span stops, and that one open", spent, open)
		}
		passTime(t, 4*time.Second)
		core.AuthTimeStopForTest(timed)
		if spent, open, _ := authSpent(timed); spent != 7*time.Second || open != 0 {
			t.Fatalf("after the outer span's stop the request had spent %s with %d spans open, want 7s, the outer span's whole time, and none open", spent, open)
		}
		core.AuthTimeStartForTest(timed)
		passTime(t, time.Second)
		core.AuthTimeStopForTest(timed)
		if spent, _, _ := authSpent(timed); spent != 8*time.Second {
			t.Fatalf("after a later span of 1s the request had spent %s, want 8s", spent)
		}
	})
}

// A request's time is observed under the credential its first resolution named: a later
// resolution that names another, as a sign-in read after a shared token's names a cookie, leaves
// the label as it was.
//
// Control: a name that labels the request whatever named it before counts it under cookie.
func TestTheFirstResolutionNamesTheAuthCredential(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	timed := core.NewAuthTimeForTest(core.AuthTimeFieldsForTest{Seconds: api.RegisterAuthSecondsForTest(registry)})
	signedIn := httptest.NewRequest(http.MethodGet, whoamiTarget, nil)
	signedIn.AddCookie(sessionCookie(t, apitest.DocumentSocketPerson))
	before := authCounts(t, registry)
	core.AuthTimeNameForTest(timed, core.CredentialSharedTokenForTest, nil, nil)
	core.AuthTimeNameForTest(timed, core.CredentialSignInForTest, identity.CookieIdentity{}, signedIn)
	core.AuthTimeObserveForTest(timed)
	requireAuthMoved(t, "a request named a shared token's, then a sign-in's", before, authCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthSharedTokenForTest: 1})
}

// Every method of a nil *authTime does nothing, which the socket checks rest on: the request a
// check resolves carries none, or a nil one (observeUpgradeAuth), and the reads it shares with a
// request, signInLogin among them, open, name and close their span on whatever it carries.
//
// Control: start without its nil guard panics.
func TestANilAuthTimeDoesNothing(t *testing.T) {
	t.Parallel()
	var carried *core.AuthTimeForTest
	core.AuthTimeStartForTest(carried)
	core.AuthTimeNameForTest(carried, core.CredentialSharedTokenForTest, nil, nil)
	core.AuthTimeStopForTest(carried)
	core.AuthTimeObserveForTest(carried)
}

type sleepingSignIn struct {
	person string
	t      testing.TB
}

func (s *sleepingSignIn) Login(*http.Request) (string, error) {
	passTime(s.t, 2*time.Second)
	return s.person, nil
}

// signInLogin times its own read of the sign-in, so each of its callers is timed without a span of
// its own: a request's resolution (optionalActor, inside its span), the document socket's
// credential rule (refuseDocumentSocketCredential), and the socket checks, whose request carries a
// nil *authTime. The sign-in takes two seconds of a testwait.Bubble's clock. (a) A request with a
// session cookie and a fresh authTime spends those two seconds, labelled cookie. (b) Inside an
// outer span already named shared_token, with a second before and one after, it spends four,
// still labelled shared_token. (c) A request carrying a nil *authTime is answered.
//
// Control: signInLogin that names no credential leaves (a) labelled with none, so it is never
// observed.
func TestSignInLoginTimesItsReadOnceWhereverItIsCalled(t *testing.T) {
	t.Parallel()
	const person = "alice@d.example"
	signIn := &sleepingSignIn{person: person}
	served := testserver.DirectServer(core.Deps{Identity: signIn})
	cookie := sessionCookie(t, person)
	signedIn := func(timed *core.AuthTimeForTest) *http.Request {
		r := httptest.NewRequest(http.MethodGet, whoamiTarget, nil)
		r.AddCookie(cookie)
		return r.WithContext(context.WithValue(r.Context(), core.AuthTimeKeyForTest{}, timed))
	}
	testwait.Bubble(t, func(t testing.TB) {
		signIn.t = t
		alone := &core.AuthTimeForTest{}
		if login, err := api.ServerSignInLoginForTest(served, signedIn(alone)); err != nil || login != person {
			t.Fatalf("signInLogin of a request with a fresh authTime = %q, %v; want %q", login, err, person)
		}
		if spent, open, credential := authSpent(alone); spent != 2*time.Second || open != 0 || credential != core.AuthCookieForTest {
			t.Fatalf("(a) a sign-in read alone spent %s with %d spans open, labelled %q, want 2s, none open, labelled %q", spent, open, credential, core.AuthCookieForTest)
		}

		nested := &core.AuthTimeForTest{}
		r := signedIn(nested)
		core.AuthTimeStartForTest(nested)
		core.AuthTimeNameForTest(nested, core.CredentialSharedTokenForTest, nil, r)
		passTime(t, time.Second)
		if login, err := api.ServerSignInLoginForTest(served, r); err != nil || login != person {
			t.Fatalf("signInLogin inside an outer span = %q, %v; want %q", login, err, person)
		}
		passTime(t, time.Second)
		core.AuthTimeStopForTest(nested)
		if spent, open, credential := authSpent(nested); spent != 4*time.Second || open != 0 || credential != core.AuthSharedTokenForTest {
			t.Fatalf("(b) an outer span around a sign-in read spent %s with %d spans open, labelled %q, want 4s, none open, labelled %q", spent, open, credential, core.AuthSharedTokenForTest)
		}

		if login, err := api.ServerSignInLoginForTest(served, signedIn(nil)); err != nil || login != person {
			t.Fatalf("(c) signInLogin of a request carrying a nil *authTime = %q, %v; want %q", login, err, person)
		}
	})
}
