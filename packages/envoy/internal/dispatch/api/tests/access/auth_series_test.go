//go:build testhooks

package access_test

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	apiMoveAccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
			if _, err := apiMoveAccess.TimeSignIn(signIn, req); err != nil {
				identity.WriteError(w, req, apirefusal.V1, err)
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
	got, err := apiMoveAccess.TimeSignIn(cookieIdentity, unwrapped)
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
		if login, err := apiMoveAccess.TimeSignIn(signIn, signedIn(mounted)); err != nil || login != person {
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
