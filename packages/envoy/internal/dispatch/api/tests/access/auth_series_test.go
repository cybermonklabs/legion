//go:build testhooks

package access_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type authRow struct {
	name   string
	want   core.AuthCredentialForTest
	status int
	send   func() *httptest.ResponseRecorder
}

func (row authRow) requireTimedOnce(t *testing.T, registry *metrics.Registry) {
	t.Helper()
	before := testserver.AuthCounts(t, registry)
	if response := row.send(); response.Code != row.status {
		t.Errorf("%s: status %d, want %d: %s", row.name, response.Code, row.status, response.Body.String())
	}
	testserver.RequireAuthMoved(t, row.name, before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{row.want: 1})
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
				return apitest.DispatchRequest(t, handler, http.MethodGet, apitest.WhoamiTarget, nil, "alice")
			}},
			{"a personal token", core.AuthPersonalTokenForTest, http.StatusOK, func() *httptest.ResponseRecorder {
				return apitest.AgentRequest(t, handler, http.MethodGet, apitest.WhoamiTarget, nil, personal)
			}},
			{"the shared token", core.AuthSharedTokenForTest, http.StatusOK, func() *httptest.ResponseRecorder {
				return apitest.AgentRequest(t, handler, http.MethodGet, apitest.WhoamiTarget, nil, "agent-token")
			}},
			{"a service-account token", core.AuthServiceTokenForTest, http.StatusOK, func() *httptest.ResponseRecorder {
				return apitest.AgentRequest(t, handler, http.MethodGet, apitest.WhoamiTarget, nil, serviceAccount)
			}},
			{"no credential", core.AuthNoneForTest, http.StatusUnauthorized, func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, http.MethodGet, apitest.WhoamiTarget, nil, "")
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
			return signedIn(http.MethodGet, apitest.WhoamiTarget, nil)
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
			return send(twice, http.MethodGet, apitest.WhoamiTarget, nil)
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
			return rig.Serve(caller.Presenting(t, http.MethodGet, apitest.WhoamiTarget, presented, nil))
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
			request := apitest.NewDispatchRequest(t, http.MethodGet, apitest.WhoamiTarget, nil, "")
			maps.Copy(request.Header, assertion)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			return response
		}}.requireTimedOnce(t, registry)
	})
}

// sign-in (refuseDocumentSocketCredential). The API's Identity is the cookie identity counting its
func newAuthSocketRig(t *testing.T, check time.Duration, fake *clocktest.Fake, registry *metrics.Registry, tracer pgx.QueryTracer, verifier ...func(*ciphertoken.Options)) *testserver.DocumentSocketTokenRig {
	t.Helper()
	database := storetest.Open(t)
	if tracer != nil {
		database = storetest.TracedStore(t, database, tracer)
	}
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
			rig := newAuthSocketRig(t, check, fake, registry, nil)
			socket.prepare(t, rig)

			before := testserver.AuthCounts(t, registry)
			socket.open(t, rig)
			upgraded := testserver.AuthCounts(t, registry)
			upgradedSum := testserver.AuthSum(t, registry, core.AuthCookieForTest)
			testserver.RequireAuthMoved(t, socket.name+"'s upgrade", before, upgraded, map[core.AuthCredentialForTest]int64{core.AuthCookieForTest: 1})

			apitest.ResolvedThrough(t, fake, opened.Add(check), 20, check, rig.Logins)
			testserver.RequireAuthMoved(t, fmt.Sprintf("20 checks of %s", socket.name), upgraded, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{})
			if afterSum := testserver.AuthSum(t, registry, core.AuthCookieForTest); afterSum != upgradedSum {
				t.Errorf("20 checks of %s changed observed sum from %.6fs to %.6fs, want unchanged", socket.name, upgradedSum, afterSum)
			}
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
			rig := newAuthSocketRig(t, check, fake, registry, nil, func(o *ciphertoken.Options) {
				o.Replay = spends
				o.HTTP = &http.Client{Transport: transport}
			})
			(*api.ServerSocketCheckBoundForTest(rig.Served)) = time.Hour
			caller := testserver.NewBrokerCaller(t)
			const token = "a-token-whose-upgrade-asks-the-broker-afresh"
			answer, path := apitest.LiveNamedTokenAt(caller.Jkt, opened), core.LiveSocketPatternForTest
			if socket.document {
				rig.CreateSpec(t)
				answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopePerson, nil
				path = "/ws/doc/" + rig.ArtifactID
			}
			rig.Broker.Says(token, answer)
			before, spent := testserver.AuthCounts(t, registry), testserver.AuthSum(t, registry, core.AuthBrokerTokenForTest)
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
			testserver.RequireAuthMoved(t, socket.name+"'s upgrade", before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthBrokerTokenForTest: 1})
			if observed := testserver.AuthSum(t, registry, core.AuthBrokerTokenForTest) - spent; observed < hold.Seconds() {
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
	if counts := testserver.AuthCounts(t, registry); len(counts) != 0 {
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
			if _, err := api.TimeSignIn(signIn, req); err != nil {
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

	before := testserver.AuthCounts(t, registry)
	unlabelled := httptest.NewRecorder()
	background.TimeAuth(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})(unlabelled, httptest.NewRequest(http.MethodGet, "/auth/start", nil))
	if unlabelled.Code != http.StatusNoContent {
		t.Fatalf("unlabelled handler: status %d, want 204", unlabelled.Code)
	}
	testserver.RequireAuthMoved(t, "a TimeAuth handler that resolves no credential", before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{})

	unwrapped := httptest.NewRequest(http.MethodGet, "/auth/whoami", nil)
	unwrapped.AddCookie(cookie)
	got, err := api.TimeSignIn(cookieIdentity, unwrapped)
	if err != nil || got != person {
		t.Fatalf("TimeSignIn on an unwrapped request = %q, %v; want %q, nil", got, err, person)
	}
	testserver.RequireAuthMoved(t, "TimeSignIn without TimeAuth", before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{})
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
	signedIn := httptest.NewRequest(http.MethodGet, apitest.WhoamiTarget, nil)
	signedIn.AddCookie(sessionCookie(t, apitest.DocumentSocketPerson))
	before := testserver.AuthCounts(t, registry)
	core.AuthTimeNameForTest(timed, core.CredentialSharedTokenForTest, nil, nil)
	core.AuthTimeNameForTest(timed, core.CredentialSignInForTest, identity.CookieIdentity{}, signedIn)
	core.AuthTimeObserveForTest(timed)
	testserver.RequireAuthMoved(t, "a request named a shared token's, then a sign-in's", before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthSharedTokenForTest: 1})
}

// Every method of a nil *authTime does nothing, which the socket checks rest on: the request a
// check resolves carries a nil one (whileCallerResolves), and the reads it shares with a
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
// still labelled shared_token. (c) A request carrying a nil *authTime is answered. (d) TimeSignIn,
// which the mounts outside the route table call, spends the two seconds too.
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
		r := httptest.NewRequest(http.MethodGet, apitest.WhoamiTarget, nil)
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

		mounted := &core.AuthTimeForTest{}
		if login, err := api.TimeSignIn(signIn, signedIn(mounted)); err != nil || login != person {
			t.Fatalf("TimeSignIn of a request with a fresh authTime = %q, %v; want %q", login, err, person)
		}
		if spent, open, credential := authSpent(mounted); spent != 2*time.Second || open != 0 || credential != core.AuthCookieForTest {
			t.Fatalf("(d) a mount's sign-in read spent %s with %d spans open, labelled %q, want 2s, none open, labelled %q", spent, open, credential, core.AuthCookieForTest)
		}
	})
}

// A request's one observation holds the access work it started, whole, however its handler
// returned: timeAuth ends the request's context once the handler returns, waits for the spans still
// open, and only then observes. The handler works for 4 s with no span open, then returns 2 s into
// a read that ends a second after its context does, so the request is answered at 7 s with 3 s
// spent. A span on work detached from the request (detachedFrom) stays open past the answer and is
// in neither, and a span opened after the observation adds nothing.
//
// Controls: timeAuth observing before it waits (authTime.join) spends 2 s; detachedFrom keeping the
// request's timer never answers, since the wait is then for the detached span too.
func TestARequestsObservationWaitsForItsAccessWorkAndNoDetachedWork(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	served := testserver.DirectServer(core.Deps{})
	(*api.ServerAuthSecondsForTest(served)) = api.RegisterAuthSecondsForTest(registry)
	testwait.Bubble(t, func(t testing.TB) {
		var timed *core.AuthTimeForTest
		var workers sync.WaitGroup
		endDetached := make(chan struct{})
		began := time.Now()
		api.ServerTimeAuthForTest(served, func(_ http.ResponseWriter, r *http.Request) {
			timed = core.AuthTimeOfForTest(r.Context())
			core.AuthTimeNameForTest(timed, core.CredentialSharedTokenForTest, nil, r)
			passTime(t, 4*time.Second)
			endRead, endOther := core.AuthTimeSpanForTest(timed), core.AuthTimeSpanForTest(core.AuthTimeOfForTest(core.DetachedFromForTest(r.Context())))
			workers.Go(func() {
				<-r.Context().Done()
				passTime(t, time.Second)
				endRead()
			})
			workers.Go(func() {
				<-endDetached
				endOther()
			})
			passTime(t, 2*time.Second)
		})(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, apitest.WhoamiTarget, nil))
		if answered := time.Since(began); answered != 7*time.Second {
			t.Errorf("the request was answered after %s, want 7s: its handler's 6s and the second its read took to end", answered)
		}
		close(endDetached)
		workers.Wait()
		endLate := core.AuthTimeSpanForTest(timed)
		passTime(t, 8*time.Second)
		endLate()
		if spent, open, _ := authSpent(timed); spent != 3*time.Second || open != 0 {
			t.Errorf("a span after the observation left the timer at %s with %d open, want the observed 3s and none", spent, open)
		}
	})
	testserver.RequireAuthMoved(t, "the request", nil, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthSharedTokenForTest: 1})
	if spent := testserver.AuthSum(t, registry, core.AuthSharedTokenForTest); spent != 3 {
		t.Errorf("the request was observed with %v s, want 3", spent)
	}
}

type refusingGrants struct {
	store.Queryer
	t testing.TB
}

type refusedGrants struct{ t testing.TB }

var errGrantsRefused = errors.New("the store refused the grants' read")

func (q refusingGrants) WithOwnerReads(_ context.Context, _ store.OwnerRule, read func(store.Queryer) error) error {
	return read(q)
}

func (q refusingGrants) QueryRow(context.Context, string, ...any) pgx.Row { return refusedGrants{q.t} }

func (r refusedGrants) Scan(...any) error {
	passTime(r.t, 2*time.Second)
	return errGrantsRefused
}

// A read of a caller's grants (access.Resolve) is timed by the context it is given, and a read that
// fails is timed as one that answers. Two reads of 2 s each run in one request whose timer is open:
// one under a context that dropped the timer, as a socket's checks and an agent's run do
// (withoutAuthTime), and one under the request's own. The request spends 2 s.
//
// Controls: a hook that holds the timer it was installed with spends 4 s; Resolve that calls no hook
// spends none.
func TestAReadOfACallersGrantsIsTimedByTheContextItIsGiven(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	served := testserver.DirectServer(core.Deps{})
	(*api.ServerAuthSecondsForTest(served)) = api.RegisterAuthSecondsForTest(registry)
	testwait.Bubble(t, func(t testing.TB) {
		api.ServerTimeAuthForTest(served, func(_ http.ResponseWriter, r *http.Request) {
			core.AuthTimeNameForTest(core.AuthTimeOfForTest(r.Context()), core.CredentialSharedTokenForTest, nil, r)
			for _, ctx := range []context.Context{core.WithoutAuthTimeForTest(r.Context()), r.Context()} {
				if _, err := access.Resolve(ctx, refusingGrants{t: t}, model.Actor{Kind: "user", ID: "alice", Credential: core.PersonCredentialForTest}); !errors.Is(err, errGrantsRefused) {
					t.Fatalf("the grants' read answered %v, want the store's refusal of it", err)
				}
			}
		})(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, apitest.WhoamiTarget, nil))
	})
	if spent := testserver.AuthSum(t, registry, core.AuthSharedTokenForTest); spent != 2 {
		t.Errorf("the request was observed with %v s, want 2, its own read's", spent)
	}
}

func inARequest(ctx context.Context, _ *pgx.Conn) bool {
	_, taken := ctx.Value(core.AuthTimeKeyForTest{}).(*core.AuthTimeForTest)
	return taken
}

// The one observation of a request, and of each socket's upgrade, holds the reads that decide what
// its caller may see, and none of the work behind them. Each row holds one statement as its own
// request sends it, found by the timer the request's context carries, which none of the server's
// own refreshes of the same tables does. An access read's row is observed with at least the time the
// test held it. Another read's row is observed with no more than the time it took less that hold,
// since no access read runs while the read that the test holds waits.
//
// Controls, each a planted edit: access.Resolve without its hook fails the three viewer rows;
// callerReadsRoom without its span fails the room row; the live socket observing before its viewer
// read (liveSocketViewer), or the document socket before its gate, fails that socket's access rows;
// timeAuth holding a span open over its handler fails the route's other row; a socket observed only
// as it ends, with no observeAndClearAuthTime before it is served, fails its other row's count.
func TestAnObservedAuthTimeHoldsTheAccessReadsAndNoOther(t *testing.T) {
	t.Parallel()
	const entry = "/assets/index-live.js"
	comments := func(t *testing.T, rig *testserver.DocumentSocketTokenRig) func() string {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/TEST-1/comments", nil)
		request.AddCookie(rig.Cookie)
		answered := apitest.StartResultRequest(rig.Api, request)
		return func() string {
			if response := testwait.Receive(t, "the route's answer", answered); response.Code != http.StatusOK {
				return fmt.Sprintf("%d %s, want 200", response.Code, response.Body.String())
			}
			return ""
		}
	}
	upgrade := func(t *testing.T, rig *testserver.DocumentSocketTokenRig, path string) func() string {
		held := dialHeld(t, "ws"+strings.TrimPrefix(rig.Server.URL, "http")+path,
			http.Header{"Cookie": {rig.Cookie.Name + "=" + rig.Cookie.Value}})
		return func() string {
			testwait.Receive(t, "the upgrade's answer", held.answered)
			if held.err != nil {
				return fmt.Sprintf("%s (%v), want 101", held.Answer(), held.err)
			}
			return ""
		}
	}
	live := func(t *testing.T, rig *testserver.DocumentSocketTokenRig) func() string {
		return upgrade(t, rig, core.LiveSocketPatternForTest+"?"+contracts.LiveSocketWebBuildParam+"="+entry)
	}
	document := func(t *testing.T, rig *testserver.DocumentSocketTokenRig) func() string {
		return upgrade(t, rig, "/ws/doc/"+rig.ArtifactID+"?schema_version="+strconv.Itoa(pmdoc.SchemaVersion()))
	}
	for _, row := range []struct {
		name, statement string
		access          bool
		send            func(*testing.T, *testserver.DocumentSocketTokenRig) func() string
	}{
		{"a route's viewer read", access.VisibleProjectsSQL, true, comments},
		{"a route's read of what it answers", "pg_postmaster_start_time()", false, comments},
		{"the live socket's viewer read", access.VisibleProjectsSQL, true, live},
		{"the live socket's read of its page's build", "from dashboard_builds", false, live},
		{"the document socket's viewer read", access.VisibleProjectsSQL, true, document},
		{"the document socket's room read", "coalesce(a.project_key, '')", true, document},
		{"the document service's read of the room it opens", "artifact_retirements", false, document},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			registry := metrics.New()
			held := apitest.NewHeldStatement(t, row.statement)
			held.When = inARequest
			rig := newAuthSocketRig(t, time.Hour, clocktest.New(time.Now()), registry, held)
			rig.CreateSpec(t)
			apitest.PublishBuild(t, api.ServerDepsForTest(rig.Served).System, "build-live", entry)
			apitest.RegisterProcess(t, api.ServerDepsForTest(rig.Served).System, "build-live", 0)
			before, spent := testserver.AuthCounts(t, registry), testserver.AuthSum(t, registry, core.AuthCookieForTest)

			held.Armed.Store(true)
			began := time.Now()
			refused := row.send(t, rig)
			testwait.Receive(t, "the request to send "+row.statement, held.Reached)
			testwait.Span(t, apitest.AccessHeld, apitest.WhyAccessIsHeld)
			held.Let()
			if answer := refused(); answer != "" {
				t.Fatalf("it was answered %s", answer)
			}
			took := time.Since(began)

			testserver.RequireAuthMoved(t, row.name, before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthCookieForTest: 1})
			observed := testserver.AuthSum(t, registry, core.AuthCookieForTest) - spent
			if row.access && observed < apitest.AccessHeld.Seconds() {
				t.Errorf("observed %.3f s, want at least the %s the test held its access read", observed, apitest.AccessHeld)
			}
			if !row.access && observed > (took-apitest.AccessHeld).Seconds() {
				t.Errorf("observed %.3f s, want no more than the %s it took without the read the test held", observed, took-apitest.AccessHeld)
			}
		})
	}
}

// The single reads one GET /api/v2/reference-reads answers run beside each other on that request's
// timer, so its observation is the time they took together and never their sum. Four reads wait at
// once on the table their sight gates read, for as long as the test holds it, and a request cannot
// have spent longer on access than it took. A private project of another person's is there so that
// the caller's gates read the store at all (access.SeesEveryRow).
//
// Control: a stop that adds each span's own time observes four times the hold, longer than the
// request took.
func TestReadsBesideEachOtherAreObservedForTheTimeTheyTookTogether(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Metrics: registry})
	apitest.CreateReferenceAPIProject(t, handler, "HIDE")
	apitest.SeedExec(t, database, "a project of another person's made private", `update projects set owner = 'bob', visibility = 'private' where key = 'HIDE'`)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	query := url.Values{}
	for _, title := range []string{"Lamp oil stock", "Harbour pilot rota", "Fog signal repair", "Chart room keys"} {
		issue := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{"project": "CORE", "title": title, "spec": "Spec."}))
		query.Add("read", "/api/v1/issues/"+issue.Key+"/summary")
	}
	reads := len(query["read"])
	request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/reference-reads?"+query.Encode(), nil, "alice")
	before, spent := testserver.AuthCounts(t, registry), testserver.AuthSum(t, registry, core.AuthHeaderForTest)

	release := apitest.HoldLock(t, database, "lock table issues in access exclusive mode")
	began := time.Now()
	answered := apitest.StartResultRequest(handler, request)
	apitest.AwaitLockWaiters(t, database, reads)
	testwait.Span(t, apitest.AccessHeld, apitest.WhyAccessIsHeld)
	release()
	response := testwait.Receive(t, "the read of several records' answer", answered)
	took := time.Since(began)
	if response.Code != http.StatusOK {
		t.Fatalf("the read of several records: %d %s, want 200", response.Code, response.Body.String())
	}
	testserver.RequireAuthMoved(t, "the read of several records", before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthHeaderForTest: 1})
	if observed := testserver.AuthSum(t, registry, core.AuthHeaderForTest) - spent; observed < apitest.AccessHeld.Seconds() || observed > took.Seconds() {
		t.Errorf("observed %.3f s, want at least the %s its %d reads waited together and at most the %s it took", observed, apitest.AccessHeld, reads, took)
	}
}

// The roster's visibility read is in the observation of the request that asks for it, and the same
// read by an agent inside its open run is sent on no timer: the run's synthetic request
// (AgentListener.serveRead) carries none, and gets none. The row reads the timer each send of the
// statement carries.
//
// Controls: projectVisibleSessions without its span leaves the request's observation under the
// hold; serveRead keeping the run's context as it is gives the agent's read a timer of its own.
func TestARostersVisibilityReadIsObservedForItsRequestAndNotForAnAgentsRun(t *testing.T) {
	t.Parallel()
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`[{"session_id":"ses-first","title":"First fixture","last_seen":100}]`))
	}))
	testcleanup.Add(t, envoy.Close)
	registry := metrics.New()
	timers := make(chan *core.AuthTimeForTest, 8)
	held := apitest.NewHeldStatement(t, access.RosterSessionsSQL)
	held.When = func(ctx context.Context, _ *pgx.Conn) bool {
		timers <- core.AuthTimeOfForTest(ctx)
		return true
	}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: envoy.URL, Metrics: registry, Tracer: held})
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	apitest.CreateReferenceAPIProject(t, handler, "ROST")
	apitest.CreateReferenceAPIProject(t, handler, "HIDE")
	apitest.SeedExec(t, database, "a project of another person's made private", `update projects set owner = 'bob', visibility = 'private' where key = 'HIDE'`)
	apitest.SeedExec(t, database, "the sessions' projects marked filled", `insert into session_projects_filled default values on conflict do nothing`)
	apitest.SeedExec(t, database, "the session's project", `insert into session_projects (session_id, project_key) values ('ses-first', 'ROST')`)
	run := apitest.StartCommandBarRun(t, handler, "alice")
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "roster"})
	if err != nil || claim.Run == nil || claim.Run.ID != run {
		t.Fatalf("claim the run %s: %+v %v", run, claim, err)
	}
	before, spent := testserver.AuthCounts(t, registry), testserver.AuthSum(t, registry, core.AuthHeaderForTest)
	held.Armed.Store(true)
	answered := apitest.StartResultRequest(handler, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/agents", nil, "alice"))
	testwait.Receive(t, "the roster to read which sessions its caller sees", held.Reached)
	testwait.Span(t, apitest.AccessHeld, apitest.WhyAccessIsHeld)
	held.Let()
	response := testwait.Receive(t, "the roster's answer", answered)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "First fixture") {
		t.Fatalf("the roster: %d %s, want 200 with the session", response.Code, response.Body.String())
	}
	if testwait.Receive(t, "the timer of the request's read", timers) == nil {
		t.Fatal("the request's read was sent on no timer, so the row shows nothing of the agent's")
	}
	testserver.RequireAuthMoved(t, "the roster's request", before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthHeaderForTest: 1})
	if observed := testserver.AuthSum(t, registry, core.AuthHeaderForTest) - spent; observed < apitest.AccessHeld.Seconds() {
		t.Errorf("the roster's request was observed with %.3f s, want at least the %s the test held its visibility read", observed, apitest.AccessHeld)
	}

	answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: run, LeaseToken: claim.Run.LeaseToken, Kind: agentwire.KindRoute, Tool: agentwire.ReadRoster})
	if err != nil || answer.Status != http.StatusOK || !strings.Contains(string(answer.Body), "First fixture") {
		t.Fatalf("the agent's roster read = %+v, %v; want 200 with the session", answer, err)
	}
	if timer := testwait.Receive(t, "the timer of the agent's read", timers); timer != nil {
		t.Error("the agent's read of which sessions its person sees was sent on a timer, want none inside its run")
	}
}

type slowPodReader struct {
	*apitest.FakePodReader
	wait func()
}

func (r slowPodReader) Bindings(ctx context.Context) (map[string]podview.Binding, error) {
	r.wait()
	return r.FakePodReader.Bindings(ctx)
}

// The wait for the pods' bindings is in a request's observation where the request asks for them only
// to decide whose a hidden session is. It is not where the caller sees a named session already, on the
// pods' list, whose answer holds the bindings whoever asks.
//
// Controls: agentRosterVisibility with no span around the wait fails the first two rows, and with one
// on every route the last.
func TestTheWaitForThePodsBindingsIsObservedWhereItOnlyDecidesWhatItsCallerSees(t *testing.T) {
	t.Parallel()
	const bindingsHeld = time.Second
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"session_id":"ses-of-a-pod","title":"Hidden","last_seen":100},{"session_id":"ses-seen","title":"Seen","last_seen":100}]`))
	}))
	testcleanup.Add(t, envoy.Close)
	registry := metrics.New()
	pods := slowPodReader{
		FakePodReader: &apitest.FakePodReader{BindingsField: map[string]podview.Binding{"ses-of-a-pod": {Owner: "alice"}, "ses-seen": {Owner: "bob"}}},
		wait:          func() { testwait.Span(t, bindingsHeld, apitest.WhyAccessIsHeld) },
	}
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: envoy.URL, Metrics: registry, PodView: pods})
	apitest.CreateReferenceAPIProject(t, handler, "ROST")
	apitest.CreateReferenceAPIProject(t, handler, "HIDE")
	apitest.SeedExec(t, database, "a project of another person's made private", `update projects set owner = 'bob', visibility = 'private' where key = 'HIDE'`)
	apitest.SeedExec(t, database, "the sessions' projects marked filled", `insert into session_projects_filled default values on conflict do nothing`)
	apitest.SeedExec(t, database, "the seen session's project", `insert into session_projects (session_id, project_key) values ('ses-seen', 'ROST')`)
	for _, row := range []struct {
		name, target string
		access       bool
		answers      []string
	}{
		{"the roster, with a session hidden from its caller", "/api/v2/agents", true, []string{"ses-of-a-pod", "ses-seen"}},
		{"the pods of a session hidden from their caller", "/api/v2/agents/pods?id=ses-of-a-pod", true, []string{"ses-of-a-pod"}},
		{"the pods of a session their caller sees and a hidden one", "/api/v2/agents/pods?id=ses-of-a-pod&id=ses-seen", false, []string{"ses-of-a-pod", "ses-seen"}},
	} {
		before, spent, began := testserver.AuthCounts(t, registry), testserver.AuthSum(t, registry, core.AuthHeaderForTest), time.Now()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, row.target, nil, "alice")
		took := time.Since(began)
		for _, session := range row.answers {
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), session) {
				t.Errorf("%s: %d %s, want 200 with %s", row.name, response.Code, response.Body.String(), session)
			}
		}
		if took < bindingsHeld {
			t.Errorf("%s took %s, so it read no bindings", row.name, took)
		}
		testserver.RequireAuthMoved(t, row.name, before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthHeaderForTest: 1})
		observed := testserver.AuthSum(t, registry, core.AuthHeaderForTest) - spent
		if row.access && observed < bindingsHeld.Seconds() {
			t.Errorf("%s was observed with %.3f s, want at least the %s it waited for the bindings", row.name, observed, bindingsHeld)
		}
		if !row.access && observed > (took-bindingsHeld).Seconds() {
			t.Errorf("%s was observed with %.3f s of the %s it took, want none of the %s it waited for the bindings", row.name, observed, took, bindingsHeld)
		}
	}
}

// A definition's stream is observed at its admission, while it is still open, with the read that
// decides its reader sees the definition (checkDefinitionAccess). The polls behind it read that
// again and the definition's own run goes on beside it, and neither adds to an observation or makes
// one. The model's reply is held, so the stream cannot end before the test has read the series.
//
// Controls: checkDefinitionAccess without its span is observed under the hold; streamDefinition
// leaving its timer to timeAuth is observed only as the stream ends, once the held call has timed
// out and failed the run, and the row finds the run over.
func TestADefinitionsStreamIsObservedAtItsAdmissionAlone(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	hold, reply := apitest.HeldReply(t)
	admission := apitest.NewHeldStatement(t, "select exists (select 1 from definitions where id")
	rig := testserver.NewRewriteRigWith(t, nil, apitest.RewriteRigOptions{Metrics: registry, Tracer: admission, Rules: []modeltest.Rule{{Contains: apitest.DefineMarker, Reply: modeltest.Reply{
		Text: `{"definitions":[{"words":"store","meaning":"The database.","links":[]}]}`, Hold: hold,
	}}}})
	created := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/definitions",
		map[string]any{"ask_id": rig.Ask("The store keeps the deploy record."), "words": []string{"store"}}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("Define POST = %d %s, want 201", created.Code, created.Body)
	}
	definition := apitest.DecodeBody[core.DefinitionReadForTest](t, created)
	request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/definitions/"+definition.ID+"/stream", nil, "alice")
	apitest.WaitUntil(t, "the definition's run to reach the model, past its own read of the definition", func() bool { return len(rig.Stand.Requests()) == 1 })
	before, spent := testserver.AuthCounts(t, registry), testserver.AuthSum(t, registry, core.AuthHeaderForTest)

	admission.Armed.Store(true)
	streamed := apitest.StartResultRequest(rig.Handler, request)
	testwait.Receive(t, "the stream's read of whether its reader sees the definition", admission.Reached)
	testwait.Span(t, apitest.AccessHeld, apitest.WhyAccessIsHeld)
	admission.Let()
	apitest.WaitUntil(t, "the stream's observation", func() bool {
		return testserver.AuthCounts(t, registry)[core.AuthHeaderForTest] > before[core.AuthHeaderForTest]
	})
	var running bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `select finished_at is null from definitions where id = $1`, definition.ID).Scan(&running); err != nil || !running {
		t.Fatalf("the definition's run is going = %t (%v) once its stream was observed, want it going, and the stream open", running, err)
	}
	admitted := testserver.AuthSum(t, registry, core.AuthHeaderForTest)
	if admitted-spent < apitest.AccessHeld.Seconds() {
		t.Errorf("the stream was observed with %.3f s, want at least the %s the test held its access read", admitted-spent, apitest.AccessHeld)
	}

	reply()
	if own := testwait.Receive(t, "the stream to end once its definition did", streamed); own.Code != http.StatusOK || !strings.Contains(own.Body.String(), "event: end") {
		t.Fatalf("the stream = %d %s, want 200 and its end frame", own.Code, own.Body)
	}
	testserver.RequireAuthMoved(t, "the stream, its polls and the definition's run", before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthHeaderForTest: 1})
	if ended := testserver.AuthSum(t, registry, core.AuthHeaderForTest); ended != admitted {
		t.Errorf("the series' sum went from %v to %v after the stream's admission, want it unchanged", admitted, ended)
	}
}

// A Rewrite's stream is observed while it is open, as a definition's is, and its end adds nothing.
//
// Control: AskKit.Stream leaving its timer to timeAuth is observed only as the stream ends, and
// the row finds the run over.
func TestARewritesStreamIsObservedWhileItIsOpen(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	hold, reply := apitest.HeldReply(t)
	rig := testserver.NewRewriteRigWith(t, []string{"steer"}, apitest.RewriteRigOptions{Metrics: registry, Rules: []modeltest.Rule{
		{Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: apitest.KeptRewrite(t), Hold: hold}},
	}})
	id := rig.Ask(apitest.RewriteQuestion)
	rig.Rewrite(id)
	before := testserver.AuthCounts(t, registry)
	streamed := apitest.StartResultRequest(rig.Handler, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/asks/"+id+"/rewrites/stream", nil, "alice"))
	apitest.WaitUntil(t, "the stream's observation", func() bool {
		return testserver.AuthCounts(t, registry)[core.AuthHeaderForTest] > before[core.AuthHeaderForTest]
	})
	if run := rig.RunRow(id); run.FinishedAt != nil {
		t.Fatalf("the rewrite's run ended at %s before its stream was observed, want it going, and the stream open", run.FinishedAt)
	}
	admitted := testserver.AuthSum(t, registry, core.AuthHeaderForTest)
	reply()
	if own := testwait.Receive(t, "the stream to end once its rewrite did", streamed); own.Code != http.StatusOK || !strings.Contains(own.Body.String(), "event: end") {
		t.Fatalf("the stream = %d %s, want 200 and its end frame", own.Code, own.Body)
	}
	testserver.RequireAuthMoved(t, "the stream", before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthHeaderForTest: 1})
	if ended := testserver.AuthSum(t, registry, core.AuthHeaderForTest); ended != admitted {
		t.Errorf("the series' sum went from %v to %v after the stream's admission, want it unchanged", admitted, ended)
	}
}

// A stream of an answer or of a command run is observed before its response starts, and once. Each
// poll of an answer that cites an item reads its reader's grants again (canReplayShortCard), and the
// row holds that read, by which time the observation is made and after which it is unchanged. The
// stream's admission reads the grants once too, on the request's timer, so the row holds the first
// read on no timer.
//
// Controls: a stream that leaves its timer to timeAuth, and a poll that goes by the grants its
// admission read, each end with no read held.
func TestAGoingStreamIsObservedAtItsAdmissionAlone(t *testing.T) {
	t.Parallel()
	open := func(handler http.Handler, path string) (*apitest.GoingStreamSink, <-chan struct{}) {
		sink := &apitest.GoingStreamSink{HeaderField: http.Header{}, Flushed: make(chan struct{}, 4)}
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("X-Dispatch-User", "alice")
		served := make(chan struct{})
		go func() {
			defer close(served)
			handler.ServeHTTP(sink, request)
		}()
		return sink, served
	}

	t.Run("an answer's", func(t *testing.T) {
		t.Parallel()
		registry := metrics.New()
		held := apitest.NewHeldStatement(t, access.VisibleProjectsSQL)
		var admission atomic.Int32
		held.When = func(ctx context.Context, _ *pgx.Conn) bool {
			if core.AuthTimeOfForTest(ctx) == nil {
				return true
			}
			if held.Armed.Load() {
				admission.Add(1)
			}
			return false
		}
		handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held(), Metrics: registry, Tracer: held})
		issue := apitest.CreateInteractionIssue(t, handler, "GSO", "Where the answer reads", "The issue the comment is on.")
		const phrase = "zarquonobservedcomment"
		comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "The " + phrase + " drifted."}, "alice")
		run, err := api.ServerRecordGoingRequestForTest(testserver.DirectServer(deps), t.Context(), apitest.GoingAsker, "GSO", "what drifted?")
		if err != nil {
			t.Fatalf("record the run: %v", err)
		}
		frames := apitest.QuotingFrames("comment", comment.ID, phrase)
		for _, frame := range frames[:2] {
			if _, err := api.AppendGoingEventForTest(t.Context(), database.Pool, run.ID, frame); err != nil {
				t.Fatalf("append %s: %v", frame.Name, err)
			}
		}
		if _, err := api.EndGoingRunForTest(t.Context(), database.Pool, run.ID, frames[2]); err != nil {
			t.Fatalf("end the run: %v", err)
		}
		before := testserver.AuthCounts(t, registry)

		held.Armed.Store(true)
		sink, served := open(handler, "/api/v2/going-requests/"+run.ID+"/stream")
		select {
		case <-held.Reached:
		case <-served:
			t.Fatalf("the stream ended before a poll read its reader's grants: it wrote\n%q", sink.Text())
		}
		if reads := admission.Load(); reads != 1 {
			t.Errorf("the stream's admission read its reader's grants %d times, want once, before the poll's own read", reads)
		}
		testserver.RequireAuthMoved(t, "the stream, while its poll reads", before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthHeaderForTest: 1})
		admitted := testserver.AuthSum(t, registry, core.AuthHeaderForTest)
		held.Let()
		testwait.Receive(t, "the end of the answer's stream", served)
		if got, want := sink.Text(), apitest.QuotingStream("comment", comment.ID, phrase); got != want {
			t.Fatalf("the stream wrote\n%q\nwant\n%q", got, want)
		}
		testserver.RequireAuthMoved(t, "the stream and its poll", before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthHeaderForTest: 1})
		if ended := testserver.AuthSum(t, registry, core.AuthHeaderForTest); ended != admitted {
			t.Errorf("the series' sum went from %v to %v after the stream's admission, want it unchanged", admitted, ended)
		}
	})

	t.Run("a command run's", func(t *testing.T) {
		t.Parallel()
		registry := metrics.New()
		handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Metrics: registry})
		run := apitest.StartCommandBarRun(t, handler, "alice")
		before := testserver.AuthCounts(t, registry)

		sink, served := open(handler, apitest.CommandBarRuns+"/"+run+"/events")
		testwait.Receive(t, "the start of the run's stream", sink.Flushed)
		testserver.RequireAuthMoved(t, "the stream, while it is open", before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthHeaderForTest: 1})
		if stopped := apitest.DispatchRequest(t, handler, http.MethodPut, apitest.CommandBarRuns+"/"+run+"/state", map[string]string{"state": "stopped"}, "alice"); stopped.Code != http.StatusOK {
			t.Fatalf("stop the run: %d %s", stopped.Code, stopped.Body)
		}
		testwait.Receive(t, "the end of the run's stream", served)
		testserver.RequireAuthMoved(t, "the stream and the stop", before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthHeaderForTest: 2})
	})
}

// A person's Undo writes back through the write routes' own handlers inside the person's request
// (serveGoingWrite), so what those handlers read of the person's grants is in that request's one
// observation, unlike the same write inside an agent's run (callApprovedRow). The row holds the
// first such read, found by the mutation its context carries.
//
// Control: serveGoingWrite dropping the timer for each of its callers is observed under the hold.
func TestAnUndosWriteReadsItsPersonsGrantsInItsObservedAuthTime(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	held := apitest.NewHeldStatement(t, access.VisibleProjectsSQL)
	held.When = func(ctx context.Context, _ *pgx.Conn) bool { return core.GoingMutationForTest(ctx) != nil }
	w := testserver.NewHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{Metrics: registry, Tracer: held})
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Unpublished chart")
	path, client := w.Propose(t, "Publish the chart title", apitest.E4Rename(t, issue, "Published chart"))
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the row", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	before, spent := testserver.AuthCounts(t, registry), testserver.AuthSum(t, registry, core.AuthHeaderForTest)

	held.Armed.Store(true)
	answered := apitest.StartResultRequest(w.Alice, httptest.NewRequest(http.MethodPut, path+"/reversal", nil))
	testwait.Receive(t, "the reversal's write to read its person's grants", held.Reached)
	testwait.Span(t, apitest.AccessHeld, apitest.WhyAccessIsHeld)
	held.Let()
	apitest.RequireCommandStatus(t, "the reversal", testwait.Receive(t, "the reversal's answer", answered), http.StatusOK)
	testserver.RequireAuthMoved(t, "the reversal", before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthHeaderForTest: 1})
	if observed := testserver.AuthSum(t, registry, core.AuthHeaderForTest) - spent; observed < apitest.AccessHeld.Seconds() {
		t.Errorf("the reversal was observed with %.3f s, want at least the %s the test held its write's read", observed, apitest.AccessHeld)
	}
	apitest.E4IssueTitle(t, w.Alice, issue, "", "Unpublished chart")
}

// Three gates are answered by Envoy and send no statement: whether a session took over a direct
// conversation it asks to read, whether one took over the delivery it answers, and whether a session's own credential is bound to the key its live
// registration was made with. Envoy's answer to each is in its request's one observation.
//
// Control: each call without its span is observed under the hold, and still once.
func TestAGateThatEnvoyAnswersIsInItsRequestsObservedAuthTime(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, path string
		label      core.AuthCredentialForTest
		status     int
		envoy      func(*testing.T) http.Handler
		request    func(*testing.T, testserver.TestServerOptions) (http.Handler, *http.Request)
	}{
		{"a session's read of a direct conversation it is not in", "/v1/sessions/s1/successors", core.AuthSharedTokenForTest, http.StatusForbidden,
			func(t *testing.T) http.Handler {
				live, sent := true, []map[string]any{}
				return apitest.SessionListenerHandler(t, &live, &sent)
			},
			func(t *testing.T, options testserver.TestServerOptions) (http.Handler, *http.Request) {
				handler, database, _ := testserver.NewTestServer(t, options)
				created := apitest.PostAgentMessage(t, handler, "s1", map[string]any{"body": "Where is the dashboard?", "delivery": "aside"}, "alice")
				if created.Code != http.StatusCreated {
					t.Fatalf("direct message: status=%d body=%s", created.Code, created.Body.String())
				}
				root := apitest.DecodeBody[model.Message](t, created).ID
				testserver.AwaitIntentsSettled(t, database, root)
				request := httptest.NewRequest(http.MethodGet, "/api/v1/messages/"+root+"?session=s2", nil)
				request.Header.Set("Authorization", "Bearer agent-token")
				return handler, request
			}},
		{"a box's reservation of its session's move", "/v1/registry/" + apitest.BrokerTestSession, core.AuthBrokerTokenForTest, http.StatusForbidden,
			func(*testing.T) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					core.WriteJSON(w, http.StatusOK, map[string]string{
						"session_id": apitest.BrokerTestSession, "registration_principal": "person:" + apitest.BrokerTestPerson, "key_thumbprint": "another-key",
					})
				})
			},
			func(t *testing.T, options testserver.TestServerOptions) (http.Handler, *http.Request) {
				options.Oidc = apitest.NewServiceTokenIssuer(t).Verifier(t)
				options.SessionMoveConsumers = []core.ServiceSubject{{Subject: apitest.SessionMoveWatch}}
				rig, box := testserver.NewBrokerTokenRigOn(t, options), testserver.NewBrokerCaller(t)
				answer := apitest.PersonScopedTokenAnswer(box.Jkt)
				answer.Machine = "box@project.iam.gserviceaccount.com"
				rig.Broker.Says("a-box-token", answer)
				return rig.Handler, box.Presenting(t, http.MethodPost, "/api/v2/session-moves", "a-box-token",
					map[string]string{"sandbox_uid": "019a0000-1234-7000-8000-000000000003", "registration_proof": "a-proof"})
			}},
		{"a delegated token's reply to a delivery of another session", "/v1/sessions/s1/successors", core.AuthBrokerTokenForTest, http.StatusForbidden,
			func(t *testing.T) http.Handler {
				live, sent := true, []map[string]any{}
				return apitest.SessionListenerHandler(t, &live, &sent)
			},
			func(t *testing.T, options testserver.TestServerOptions) (http.Handler, *http.Request) {
				rig, caller := testserver.NewBrokerTokenRigOn(t, options, apitest.ServeDelegationForTest), testserver.NewBrokerCaller(t)
				rig.Broker.SaysRaw("a-delegated-token", apitest.DelegationWireAnswer(t, caller.Jkt, "s2"))
				created := apitest.PostAgentMessage(t, rig.Handler, "s1", map[string]any{"body": "Where is the dashboard?", "delivery": "aside"}, "alice")
				if created.Code != http.StatusCreated {
					t.Fatalf("direct message: status=%d body=%s", created.Code, created.Body.String())
				}
				root := apitest.DecodeBody[model.Message](t, created).ID
				testserver.AwaitIntentsSettled(t, rig.Database, root)
				return rig.Handler, caller.Presenting(t, http.MethodPost, "/api/v1/messages/"+root+"/reply", "a-delegated-token", map[string]any{"attempt": 1, "body": "It is here."})
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			answers := row.envoy(t)
			asked, release := make(chan struct{}, 1), make(chan struct{})
			var holding atomic.Bool
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if holding.Load() && r.URL.Path == row.path {
					asked <- struct{}{}
					<-release
				}
				answers.ServeHTTP(w, r)
			}))
			testcleanup.Add(t, listener.Close)
			registry := metrics.New()
			handler, request := row.request(t, testserver.TestServerOptions{Metrics: registry, EnvoyURL: listener.URL})
			before, sum := testserver.AuthCounts(t, registry), testserver.AuthSum(t, registry, row.label)
			holding.Store(true)
			answered := apitest.StartResultRequest(handler, request)
			testwait.Receive(t, "the request's question to Envoy", asked)
			testwait.Span(t, apitest.AccessHeld, "the series reads the real clock, which no fake clock moves, so the test holds Envoy's answer that long on it for the observation to show the wait")
			close(release)
			if response := testwait.Receive(t, "the answer once Envoy answered", answered); response.Code != row.status {
				t.Fatalf("%s: %d %s, want %d", row.name, response.Code, response.Body.String(), row.status)
			}
			testserver.RequireAuthMoved(t, row.name, before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{row.label: 1})
			if observed := testserver.AuthSum(t, registry, row.label) - sum; observed < apitest.AccessHeld.Seconds() {
				t.Errorf("%s was observed with %.3f s, want at least the %s the test held Envoy's answer", row.name, observed, apitest.AccessHeld)
			}
		})
	}
}

// A run report that waited for GitHub asks the broker again whether its writer's credential stands,
// and the broker's answer is in the request's one observation.
//
// Control: recheckBrokerWriter without its span is observed under the hold.
func TestABrokerWritersFreshAuthorityIsInItsRequestsObservedAuthTime(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	var holding atomic.Bool
	asked, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	let := func() { once.Do(func() { close(release) }) }
	defer let()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Metrics: registry}, func(options *ciphertoken.Options) {
		options.HTTP = &http.Client{Transport: apitest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if holding.Load() && r.URL.Path == ciphertoken.IntrospectPath {
				close(asked)
				select {
				case <-release:
				case <-t.Context().Done():
					return nil, t.Context().Err()
				}
			}
			return http.DefaultTransport.RoundTrip(r)
		})}
	})
	caller := testserver.NewBrokerCaller(t)
	const token = "a-broker-writer-with-fresh-authority"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	request := caller.Presenting(t, http.MethodPut, "/api/v2/issues/TEST-1/plans/a-plan", token, nil)
	prior, _, err := api.ServerOptionalActorForTest(rig.Served, request)
	if err != nil {
		t.Fatalf("resolve the original credential: %v", err)
	}
	handler := api.ServerTimeAuthForTest(rig.Served, func(w http.ResponseWriter, r *http.Request) {
		core.AuthTimeNameForTest(core.AuthTimeOfForTest(r.Context()), core.CredentialBrokerTokenForTest, nil, r)
		if err := api.ServerRecheckBrokerWriterForTest(rig.Served, r, rig.Database.Pool, prior); err != nil {
			api.ServerWriteHandlerErrorForTest(rig.Served, w, r, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, map[string]bool{"accepted": true})
	})
	before, sum := testserver.AuthCounts(t, registry), testserver.AuthSum(t, registry, core.AuthBrokerTokenForTest)
	holding.Store(true)
	answered := apitest.StartResultRequest(handler, request)
	testwait.Receive(t, "the fresh broker authority read", asked)
	testwait.Span(t, apitest.AccessHeld, apitest.WhyAccessIsHeld)
	let()
	if response := testwait.Receive(t, "the broker writer's answer", answered); response.Code != http.StatusOK {
		t.Fatalf("the writer's authority check: %d %s", response.Code, response.Body.String())
	}
	testserver.RequireAuthMoved(t, "the fresh broker writer check", before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthBrokerTokenForTest: 1})
	if observed := testserver.AuthSum(t, registry, core.AuthBrokerTokenForTest) - sum; observed < apitest.AccessHeld.Seconds() {
		t.Errorf("the fresh writer check was observed with %.3f s, want at least %s", observed, apitest.AccessHeld)
	}
}
