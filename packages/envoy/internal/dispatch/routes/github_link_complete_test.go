package routes

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/commitfaulttest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const linkServedOrigin = "https://b.dispatch.example"

const linkGitHubAccess = "ghu_linkrows_access_not_a_secret"

type linkGitHub struct {
	mu       sync.Mutex
	requests []linkGitHubRequest
	arrived  chan struct{}
	release  chan struct{}
	readUser func()
}

type linkGitHubRequest struct {
	method, path string
	form         url.Values
	body         string
}

func (g *linkGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	form, _ := url.ParseQuery(string(body))
	g.mu.Lock()
	g.requests = append(g.requests, linkGitHubRequest{method: r.Method, path: r.URL.Path, form: form, body: string(body)})
	g.mu.Unlock()
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/login/oauth/access_token":
		if g.arrived != nil {
			g.arrived <- struct{}{}
			<-g.release
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if form.Get("grant_type") == "refresh_token" {
			_, _ = io.WriteString(w, `{"error":"bad_refresh_token"}`)
			return
		}
		_, _ = fmt.Fprintf(w, `{"access_token":%q,"expires_in":28800,"refresh_token":"ghr_linkrows_refresh_not_a_secret",`+
			`"refresh_token_expires_in":15897600,"scope":"","token_type":"bearer"}`, linkGitHubAccess)
	case r.Method == http.MethodGet && r.URL.Path == "/user":
		if r.Header.Get("Authorization") != "Bearer "+linkGitHubAccess {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"message":"Bad credentials"}`)
			return
		}
		if g.readUser != nil {
			g.readUser()
		}
		_, _ = io.WriteString(w, `{"login":"octo-alice","id":7100001}`)
	case r.Method == http.MethodDelete && r.URL.Path == "/applications/"+linkClientID+"/token":
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

func (g *linkGitHub) seen(method, path string) []linkGitHubRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	var matching []linkGitHubRequest
	for _, request := range g.requests {
		if request.method == method && request.path == path {
			matching = append(matching, request)
		}
	}
	return matching
}

type linkCompletionRig struct {
	handler     http.Handler
	cookies     []*http.Cookie
	sessions    *memorySessionStore
	database    *store.Store
	connections *store.GitHubConnections
	github      *linkGitHub
}

func newLinkCompletionRig(t *testing.T, github *linkGitHub) linkCompletionRig {
	t.Helper()
	return newLinkCompletionRigOn(t, github, nil)
}

func newLinkCompletionRigOn(t *testing.T, github *linkGitHub, wire func(*pgxpool.Config), prepare ...func(*AppContext)) linkCompletionRig {
	t.Helper()
	server := httptest.NewServer(github)
	t.Cleanup(server.Close)
	database := storetest.Open(t)
	served := database
	if wire != nil {
		served = storetest.Reopened(t, database, wire)
	}
	sessions := &memorySessionStore{generations: map[string]int64{linkEmail: linkGeneration}}
	ctx, err := BuildAppContext(withDocuments(t, AppContextOptions{
		SigningKey: testSigningKey,
		People:     newMemoryPeople(),
		Sessions:   sessions,
		Identity: identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions,
			Principals: linkPrincipals{email: linkEmail, run: linkRun, principal: linkPrincipal}},
		ServerURL:     linkOrigin,
		ServedOrigins: []string{linkServedOrigin},
		GitHubLink:    GitHubLink{ClientID: linkClientID, ClientSecret: linkClientSecret, WebOrigin: server.URL, CallbackURL: linkCallback},
		GitHubAPIBase: server.URL,
		Store:         served,
		Lifetime:      t.Context(),
	}))
	if err != nil {
		t.Fatalf("build context: %v", err)
	}
	for _, change := range prepare {
		change(ctx)
	}
	handler, background := New(ctx, api.Register, roles.All)
	cleanupRouterBackground(t, background)
	return linkCompletionRig{
		handler:     handler,
		cookies:     signedInAt(t, linkGeneration),
		sessions:    sessions,
		database:    database,
		connections: store.NewGitHubConnections(database.Pool, testSigningKey),
		github:      github,
	}
}

func signedInAt(t *testing.T, generation int64) []*http.Cookie {
	t.Helper()
	var cookies []*http.Cookie
	session, principal := auth.IssuePrincipalSession(linkEmail, generation, linkRun, testSigningKey, true)
	for _, header := range []string{session, principal} {
		cookie, err := http.ParseSetCookie(header)
		if err != nil {
			t.Fatal(err)
		}
		cookies = append(cookies, cookie)
	}
	return cookies
}

type startedFlow struct {
	cookie           *http.Cookie
	state, challenge string
}

func (r linkCompletionRig) startAt(t *testing.T, origin string, cookies []*http.Cookie) startedFlow {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, origin+githubLinkStartPath, nil)
	request.Header.Set("Origin", origin)
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, request)
	location, err := url.Parse(response.Header().Get("Location"))
	cookie := flowCookieOf(response)
	if response.Code != http.StatusSeeOther || err != nil || cookie == nil {
		t.Fatalf("the link start at %s: %d %s", origin, response.Code, response.Body.String())
	}
	return startedFlow{cookie: cookie, state: location.Query().Get("state"), challenge: location.Query().Get("code_challenge")}
}

func (r linkCompletionRig) callback(query url.Values) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, linkCallback+"?"+query.Encode(), nil))
	return response
}

func (r linkCompletionRig) complete(origin string, cookies []*http.Cookie, code, state string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, origin+githubLinkCompletePath, strings.NewReader(url.Values{"code": {code}, "state": {state}}.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", origin)
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, request)
	return response
}

func TestTheGitHubLinkCallbackRelaysOnlyASignedStateToAServedOrigin(t *testing.T) {
	t.Parallel()
	rig := newLinkCompletionRig(t, &linkGitHub{})
	for _, origin := range []string{linkOrigin, linkServedOrigin} {
		flow := rig.startAt(t, origin, rig.cookies)
		response := rig.callback(url.Values{"code": {"the-code"}, "state": {flow.state}})
		relay, err := url.Parse(response.Header().Get("Location"))
		if response.Code != http.StatusSeeOther || err != nil {
			t.Fatalf("the callback of a start at %s: %d %s", origin, response.Code, response.Body.String())
		}
		fragment, _ := url.ParseQuery(relay.Fragment)
		if relay.Scheme+"://"+relay.Host != origin || relay.Path != githubLinkCompletePath || relay.RawQuery != "" ||
			fragment.Get("code") != "the-code" || fragment.Get("state") != flow.state {
			t.Errorf("the callback of a start at %s relayed to %q, want %s%s with the code and state in the fragment alone", origin, relay, origin, githubLinkCompletePath)
		}
		if response.Header().Get("Referrer-Policy") != "no-referrer" || response.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("the callback's headers: %v, want Referrer-Policy: no-referrer and Cache-Control: no-store", response.Header())
		}
	}
	sign := func(state githubLinkState) string {
		t.Helper()
		signed, err := signValue(testSigningKey, githubLinkStateFormat, githubLinkStatePurpose, state)
		if err != nil {
			t.Fatal(err)
		}
		return signed
	}
	signIn, err := signOAuthState(testSigningKey, oauthState{State: "s", Nonce: "n", Next: "/", Exp: time.Now().Add(time.Minute).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	good := rig.startAt(t, linkOrigin, rig.cookies).state
	altered := []byte(good)
	if at := len(altered) - 1; altered[at] == '0' {
		altered[at] = '1'
	} else {
		altered[at] = '0'
	}
	macAt := strings.LastIndexByte(good, '.') + 1
	for name, state := range map[string]string{
		"a state altered by one byte":              string(altered),
		"the same state with its MAC in uppercase": good[:macAt] + strings.ToUpper(good[macAt:]),
		"a lapsed state":                           sign(githubLinkState{Nonce: "n", Origin: linkOrigin, Exp: time.Now().Add(-time.Second).Unix()}),
		"a state naming an origin not served":      sign(githubLinkState{Nonce: "n", Origin: "https://elsewhere.example", Exp: time.Now().Add(time.Minute).Unix()}),
		"a sign-in state, signed for another":      signIn,
		"a state of no format the link writes":     "gs1.e30." + strings.Repeat("A", 43),
	} {
		response := rig.callback(url.Values{"code": {"the-code"}, "state": {state}})
		if response.Code != http.StatusBadRequest || errorCodeOf(t, response) != codeGitHubLinkStateInvalid || response.Header().Get("Location") != "" {
			t.Errorf("%s: %d %s (Location %q), want 400 %s and no relay", name, response.Code, response.Body.String(), response.Header().Get("Location"), codeGitHubLinkStateInvalid)
		}
	}
	cancelled := rig.callback(url.Values{"error": {"access_denied"}, "state": {good}})
	if cancelled.Code != http.StatusBadRequest || errorCodeOf(t, cancelled) != codeGitHubLinkParamsInvalid || cancelled.Header().Get("Location") != "" {
		t.Errorf("GitHub's access_denied: %d %s, want 400 %s and no relay", cancelled.Code, cancelled.Body.String(), codeGitHubLinkParamsInvalid)
	}
	if exchanges := rig.github.seen(http.MethodPost, "/login/oauth/access_token"); len(exchanges) != 0 {
		t.Errorf("the callbacks exchanged %d codes, want none", len(exchanges))
	}
}

func TestTheGitHubLinkCompletesOnlyItsOwnFlowOnceAtItsOrigin(t *testing.T) {
	t.Parallel()
	rig := newLinkCompletionRig(t, &linkGitHub{})
	flow := rig.startAt(t, linkOrigin, rig.cookies)
	withFlow := append([]*http.Cookie{flow.cookie}, rig.cookies...)
	for name, refused := range map[string]struct {
		response *httptest.ResponseRecorder
		code     string
	}{
		"a browser with no flow cookie":          {rig.complete(linkOrigin, rig.cookies, "the-code", flow.state), codeGitHubLinkStateInvalid},
		"the flow cookie at the other hostname":  {rig.complete(linkServedOrigin, withFlow, "the-code", flow.state), codeGitHubLinkStateInvalid},
		"a completion without the code":          {rig.complete(linkOrigin, withFlow, "", flow.state), codeGitHubLinkParamsInvalid},
		"a completion with another flow's state": {rig.complete(linkOrigin, withFlow, "the-code", rig.startAt(t, linkServedOrigin, rig.cookies).state), codeGitHubLinkStateInvalid},
	} {
		if refused.response.Code != http.StatusBadRequest || errorCodeOf(t, refused.response) != refused.code {
			t.Errorf("%s: %d %s, want 400 %s", name, refused.response.Code, refused.response.Body.String(), refused.code)
		}
	}
	if exchanges := rig.github.seen(http.MethodPost, "/login/oauth/access_token"); len(exchanges) != 0 {
		t.Fatalf("the refused completions exchanged %d codes, want none", len(exchanges))
	}

	completed := rig.complete(linkOrigin, withFlow, "the-code", flow.state)
	if completed.Code != http.StatusOK || !strings.Contains(completed.Body.String(), `"ok":true`) {
		t.Fatalf("the flow's own completion: %d %s", completed.Code, completed.Body.String())
	}
	if cleared := flowCookieOf(completed); cleared == nil || cleared.MaxAge >= 0 {
		t.Errorf("the completion's flow cookie: %+v, want it cleared", cleared)
	}
	exchanges := rig.github.seen(http.MethodPost, "/login/oauth/access_token")
	if len(exchanges) != 1 {
		t.Fatalf("codes exchanged: %d, want 1", len(exchanges))
	}
	form := exchanges[0].form
	if form.Get("code") != "the-code" || form.Get("redirect_uri") != linkCallback || form.Get("client_id") != linkClientID ||
		form.Get("client_secret") != linkClientSecret || oauth2.S256ChallengeFromVerifier(form.Get("code_verifier")) != flow.challenge {
		t.Errorf("the exchange sent code %q, redirect_uri %q, client_id %q and a verifier whose challenge matches: %t",
			form.Get("code"), form.Get("redirect_uri"), form.Get("client_id"), oauth2.S256ChallengeFromVerifier(form.Get("code_verifier")) == flow.challenge)
	}
	linked, err := rig.connections.Get(t.Context(), linkPrincipal)
	if err != nil || linked.State != "connected" || linked.GitHubUserID != 7100001 || linked.Login != "octo-alice" || linked.ConnectionGeneration != 1 {
		t.Fatalf("the connection the completion wrote: %+v, %v", linked, err)
	}

	replay := rig.complete(linkOrigin, withFlow, "the-code", flow.state)
	if replay.Code != http.StatusBadRequest || errorCodeOf(t, replay) != codeGitHubLinkStateInvalid {
		t.Errorf("the replayed completion: %d %s, want 400 %s", replay.Code, replay.Body.String(), codeGitHubLinkStateInvalid)
	}

	stale := rig.startAt(t, linkOrigin, rig.cookies)
	if err := rig.sessions.RevokeSessions(t.Context(), linkEmail); err != nil {
		t.Fatal(err)
	}
	again := append([]*http.Cookie{stale.cookie}, signedInAt(t, linkGeneration+1)...)
	switched := rig.complete(linkOrigin, again, "the-code", stale.state)
	if switched.Code != http.StatusForbidden || errorCodeOf(t, switched) != codeGitHubLinkPersonChanged {
		t.Errorf("a completion after another sign-in: %d %s, want 403 %s", switched.Code, switched.Body.String(), codeGitHubLinkPersonChanged)
	}
	if exchanges := rig.github.seen(http.MethodPost, "/login/oauth/access_token"); len(exchanges) != 1 {
		t.Errorf("codes exchanged after the replay and the other session: %d, want the one", len(exchanges))
	}
}

func TestAnUnlinkDefeatsACompletionWhoseCodeExchangeIsHeld(t *testing.T) {
	t.Parallel()
	github := &linkGitHub{arrived: make(chan struct{}, 1), release: make(chan struct{})}
	rig := newLinkCompletionRig(t, github)
	flow := rig.startAt(t, linkOrigin, rig.cookies)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- rig.complete(linkOrigin, append([]*http.Cookie{flow.cookie}, rig.cookies...), "the-code", flow.state)
	}()
	<-github.arrived
	if _, err := rig.connections.Unlink(t.Context(), linkPrincipal, nil); err != nil {
		t.Fatal(err)
	}
	close(github.release)
	completed := <-done
	if completed.Code != http.StatusConflict || errorCodeOf(t, completed) != codeGitHubLinkEnded {
		t.Errorf("the completion an unlink overtook: %d %s, want 409 %s", completed.Code, completed.Body.String(), codeGitHubLinkEnded)
	}
	if after, err := rig.connections.Get(t.Context(), linkPrincipal); err != nil || after.State != "unlinked" {
		t.Errorf("the account after the defeated completion: %+v, %v", after, err)
	}
	revocations := github.seen(http.MethodDelete, "/applications/"+linkClientID+"/token")
	if len(revocations) != 1 || !strings.Contains(revocations[0].body, linkGitHubAccess) {
		t.Errorf("revocations: %+v, want the one exchanged token", revocations)
	}
}

func TestACompletionThatPassesItsRequestsLimitRevokesTheExchangedToken(t *testing.T) {
	t.Parallel()
	arrived := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	runs := clocktest.New(arrived)
	github := &linkGitHub{readUser: func() { runs.Set(arrived.Add(contracts.IdempotencyRunLimit)) }}
	rig := newLinkCompletionRigOn(t, github, nil, func(ctx *AppContext) { ctx.apiDeps.RunLimitClock = runs })
	flow := rig.startAt(t, linkOrigin, rig.cookies)
	completed := rig.complete(linkOrigin, append([]*http.Cookie{flow.cookie}, rig.cookies...), "the-code", flow.state)
	if completed.Code < http.StatusInternalServerError || errorCodeOf(t, completed) != codeGitHubLinkFailed {
		t.Errorf("a completion past its request's limit: %d %s, want a server's error with %s", completed.Code, completed.Body.String(), codeGitHubLinkFailed)
	}
	if after, err := rig.connections.Get(t.Context(), linkPrincipal); err != nil || after.State != "unlinked" {
		t.Errorf("the account after a completion past its request's limit: %+v, %v, want it unlinked", after, err)
	}
	revocations := github.seen(http.MethodDelete, "/applications/"+linkClientID+"/token")
	if len(revocations) != 1 || !strings.Contains(revocations[0].body, linkGitHubAccess) {
		t.Errorf("revocations: %+v, want the one exchanged token", revocations)
	}
}

func TestACompletionWhoseCommitMeetsItsRequestsLimitKeepsOrRevokesTheExchangedToken(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		committed   bool
		status      int
		revocations int
	}{
		{name: "committed", committed: true, status: http.StatusOK},
		{name: "not committed", status: http.StatusInternalServerError, revocations: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			arrived := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
			runs := clocktest.New(arrived)
			passLimit := func() { runs.Set(arrived.Add(contracts.IdempotencyRunLimit)) }
			fault := commitfaulttest.New()
			fault.AfterCommit = passLimit
			github := &linkGitHub{}
			rig := newLinkCompletionRigOn(t, github, func(config *pgxpool.Config) {
				config.ConnConfig.DialFunc = fault.Wrap(config.ConnConfig.DialFunc)
			}, func(ctx *AppContext) { ctx.apiDeps.RunLimitClock = runs })
			flow := rig.startAt(t, linkOrigin, rig.cookies)
			if row.committed {
				fault.Arm(commitfaulttest.LostAnswer, "insert into github_connections")
			} else {
				served := rig.handler
				rig.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					served.ServeHTTP(w, r.WithContext(store.WithBeforeCommit(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
						var linked bool
						err := tx.QueryRow(ctx, `select exists (select 1 from github_connections where state = 'connected')`).Scan(&linked)
						if linked {
							passLimit()
						}
						return err
					})))
				})
			}
			completed := rig.complete(linkOrigin, append([]*http.Cookie{flow.cookie}, rig.cookies...), "the-code", flow.state)
			if now := runs.Now(); !now.Equal(arrived.Add(contracts.IdempotencyRunLimit)) {
				t.Fatalf("the completion ended at %v and never met its request's limit: %d %s", now, completed.Code, completed.Body.String())
			}
			if completed.Code != row.status || !row.committed && errorCodeOf(t, completed) != codeGitHubLinkFailed {
				t.Errorf("the completion answered %d %s, want %d", completed.Code, completed.Body.String(), row.status)
			}
			connection, err := rig.connections.Get(t.Context(), linkPrincipal)
			if err != nil || (connection.State == "connected") != row.committed {
				t.Fatalf("the account: %+v, %v; want it connected: %t", connection, err, row.committed)
			}
			if row.committed {
				if token, err := rig.connections.AccessToken(t.Context(), connection); err != nil || token != linkGitHubAccess {
					t.Errorf("the connection's token: %q, %v, want the exchanged one", token, err)
				}
			}
			revocations := github.seen(http.MethodDelete, "/applications/"+linkClientID+"/token")
			if len(revocations) != row.revocations || len(revocations) != 0 && !strings.Contains(revocations[0].body, linkGitHubAccess) {
				t.Errorf("revocations: %+v, want %d of the exchanged token", revocations, row.revocations)
			}
		})
	}
}

func TestACompletionWhoseOutcomeIsUnknownRevokesNothing(t *testing.T) {
	t.Parallel()
	fault := commitfaulttest.New()
	github := &linkGitHub{}
	rig := newLinkCompletionRigOn(t, github, func(config *pgxpool.Config) {
		config.ConnConfig.DialFunc = fault.Wrap(config.ConnConfig.DialFunc)
	})
	flow := rig.startAt(t, linkOrigin, rig.cookies)
	fault.Arm(commitfaulttest.Cut, "insert into github_connections")
	completed := rig.complete(linkOrigin, append([]*http.Cookie{flow.cookie}, rig.cookies...), "the-code", flow.state)
	if completed.Code != http.StatusInternalServerError || errorCodeOf(t, completed) != codeGitHubLinkOutcomeUnknown {
		t.Fatalf("a completion whose outcome is unknown: %d %s, want 500 %s", completed.Code, completed.Body.String(), codeGitHubLinkOutcomeUnknown)
	}
	if revocations := github.seen(http.MethodDelete, "/applications/"+linkClientID+"/token"); len(revocations) != 0 {
		t.Fatalf("revocations of a token the connection may hold: %+v", revocations)
	}
	connection, err := rig.connections.Get(t.Context(), linkPrincipal)
	if err != nil || connection.State != "connected" {
		t.Fatalf("the account the lost COMMIT linked: %+v, %v", connection, err)
	}
	if token, err := rig.connections.AccessToken(t.Context(), connection); err != nil || token != linkGitHubAccess {
		t.Fatalf("the connection's token: %q, %v, want the exchanged one", token, err)
	}
}
