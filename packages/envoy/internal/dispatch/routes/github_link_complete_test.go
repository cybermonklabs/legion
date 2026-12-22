package routes

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/commitfaulttest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// linkServedOrigin is the second address the completion rows' server answers at, beside
// linkOrigin, as a deployment serves its second hostname through the one callback.
const linkServedOrigin = "https://b.dispatch.example"

// linkGitHubAccess is the access token the rows' GitHub issues, a throwaway value.
const linkGitHubAccess = "ghu_linkrows_access_not_a_secret"

// linkGitHub is the GitHub a completion row's server exchanges codes at: the token endpoint, which
// answers every exchange the expiring pair (oauth-expiring's shape) and holds it until release
// closes where arrived is set, or refuses it as GitHub refuses a bad code, with refusal as its
// description, where refusal is set; /user, which names octo-alice for linkGitHubAccess; and the
// revocation of one token. A path that answers names is answered with that status alone and no
// body, in place of all of this. It records every request.
type linkGitHub struct {
	mu       sync.Mutex
	requests []linkGitHubRequest
	arrived  chan struct{}
	release  chan struct{}
	refusal  string
	answers  map[string]int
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
	if status, ok := g.answers[r.URL.Path]; ok {
		w.WriteHeader(status)
		return
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/login/oauth/access_token":
		if g.arrived != nil {
			g.arrived <- struct{}{}
			<-g.release
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if g.refusal != "" {
			_, _ = fmt.Fprintf(w, `{"error":"bad_verification_code","error_description":%q}`, g.refusal)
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
		_, _ = io.WriteString(w, `{"login":"octo-alice","id":7100001}`)
	case r.Method == http.MethodDelete && r.URL.Path == "/applications/"+linkClientID+"/token":
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

// seen is every request of the method and path given that GitHub received.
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

// linkCompletionRig is a cookie-identity server at linkOrigin and linkServedOrigin over a database
// of its own, whose people store binds linkPrincipal to linkEmail at linkRun, with alice's sessions
// at linkGeneration, linking accounts at github; and the cookies a verified sign-in left alice's
// browser.
type linkCompletionRig struct {
	handler     http.Handler
	cookies     []*http.Cookie
	sessions    *memorySessionStore
	connections *store.GitHubConnections
	github      *linkGitHub
}

func newLinkCompletionRig(t *testing.T, github *linkGitHub) linkCompletionRig {
	t.Helper()
	return newLinkCompletionRigOn(t, github, nil)
}

// newLinkCompletionRigOn is newLinkCompletionRig with the server's pool configured by wire, where
// it is not nil; the rig's own connections read the database past it.
func newLinkCompletionRigOn(t *testing.T, github *linkGitHub, wire func(*pgxpool.Config)) linkCompletionRig {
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
	handler, background := New(ctx)
	cleanupRouterBackground(t, background)
	return linkCompletionRig{
		handler:     handler,
		cookies:     signedInAt(t, linkGeneration),
		sessions:    sessions,
		connections: store.NewGitHubConnections(database.Pool, testSigningKey),
		github:      github,
	}
}

// signedInAt is the cookies a verified sign-in of alice at session generation generation leaves.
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

// startedFlow is a link start's flow cookie and the state and S256 challenge its authorization
// named.
type startedFlow struct {
	cookie           *http.Cookie
	state, challenge string
}

// startAt starts alice's link at origin with cookies, which must succeed.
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

// callback answers GitHub's return to the one callback with query.
func (r linkCompletionRig) callback(query url.Values) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, linkCallback+"?"+query.Encode(), nil))
	return response
}

// complete answers the relay document's POST of code and state at origin, from a page of origin,
// for a browser holding cookies.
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

// The one callback exchanges nothing: it relays the code and the signed state, in the fragment and
// never the query, to the relay document at the origin the start wrote into the state - the
// canonical origin or a served address - with no Referer and no cache. A state altered by a byte,
// the same state with its MAC in uppercase, a lapsed one, one naming an origin the server does not
// serve and a value signed for another purpose relay nothing, and neither does GitHub's error.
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
	// The MAC's last hex digit changed to another digit, so the MAC's bytes change.
	altered := []byte(good)
	if at := len(altered) - 1; altered[at] == '0' {
		altered[at] = '1'
	} else {
		altered[at] = '0'
	}
	// The MAC, the state's third dot-separated part, spelled in uppercase: the same bytes in a
	// spelling no signer writes.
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
		if response.Code != http.StatusBadRequest || errorCodeOf(t, response) != apicode.GitHubLinkStateInvalid.ServerName() || response.Header().Get("Location") != "" {
			t.Errorf("%s: %d %s (Location %q), want 400 %s and no relay", name, response.Code, response.Body.String(), response.Header().Get("Location"), apicode.GitHubLinkStateInvalid.ServerName())
		}
	}
	cancelled := rig.callback(url.Values{"error": {"access_denied"}, "state": {good}})
	if cancelled.Code != http.StatusBadRequest || errorCodeOf(t, cancelled) != apicode.GitHubLinkParamsInvalid.ServerName() || cancelled.Header().Get("Location") != "" {
		t.Errorf("GitHub's access_denied: %d %s, want 400 %s and no relay", cancelled.Code, cancelled.Body.String(), apicode.GitHubLinkParamsInvalid.ServerName())
	}
	if exchanges := rig.github.seen(http.MethodPost, "/login/oauth/access_token"); len(exchanges) != 0 {
		t.Errorf("the callbacks exchanged %d codes, want none", len(exchanges))
	}
}

// A completion links only the flow its own browser started at its own origin, as the person and
// session that started it, once: a browser holding no flow cookie, the flow cookie posted at the
// other hostname, and a completion missing its code exchange nothing and link nothing; the
// completion of the flow exchanges its code once, with the flow's verifier and the one callback,
// and writes the connection GitHub's /user names; a replay of it is refused before GitHub is
// asked; and a flow completed after its person signed in again (another session generation) is
// refused before GitHub is asked.
func TestTheGitHubLinkCompletesOnlyItsOwnFlowOnceAtItsOrigin(t *testing.T) {
	t.Parallel()
	rig := newLinkCompletionRig(t, &linkGitHub{})
	flow := rig.startAt(t, linkOrigin, rig.cookies)
	withFlow := append([]*http.Cookie{flow.cookie}, rig.cookies...)
	for name, refused := range map[string]struct {
		response *httptest.ResponseRecorder
		code     string
	}{
		"a browser with no flow cookie":          {rig.complete(linkOrigin, rig.cookies, "the-code", flow.state), apicode.GitHubLinkStateInvalid.ServerName()},
		"the flow cookie at the other hostname":  {rig.complete(linkServedOrigin, withFlow, "the-code", flow.state), apicode.GitHubLinkStateInvalid.ServerName()},
		"a completion without the code":          {rig.complete(linkOrigin, withFlow, "", flow.state), apicode.GitHubLinkParamsInvalid.ServerName()},
		"a completion with another flow's state": {rig.complete(linkOrigin, withFlow, "the-code", rig.startAt(t, linkServedOrigin, rig.cookies).state), apicode.GitHubLinkStateInvalid.ServerName()},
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
	if replay.Code != http.StatusBadRequest || errorCodeOf(t, replay) != apicode.GitHubLinkStateInvalid.ServerName() {
		t.Errorf("the replayed completion: %d %s, want 400 %s", replay.Code, replay.Body.String(), apicode.GitHubLinkStateInvalid.ServerName())
	}

	stale := rig.startAt(t, linkOrigin, rig.cookies)
	if err := rig.sessions.RevokeSessions(t.Context(), linkEmail); err != nil {
		t.Fatal(err)
	}
	again := append([]*http.Cookie{stale.cookie}, signedInAt(t, linkGeneration+1)...)
	switched := rig.complete(linkOrigin, again, "the-code", stale.state)
	if switched.Code != http.StatusForbidden || errorCodeOf(t, switched) != apicode.GitHubLinkPersonChanged.ServerName() {
		t.Errorf("a completion after another sign-in: %d %s, want 403 %s", switched.Code, switched.Body.String(), apicode.GitHubLinkPersonChanged.ServerName())
	}
	if exchanges := rig.github.seen(http.MethodPost, "/login/oauth/access_token"); len(exchanges) != 1 {
		t.Errorf("codes exchanged after the replay and the other session: %d, want the one", len(exchanges))
	}
}

// An unlink while a completion's code exchange is held ends the flow the completion took, so the
// exchanged token is written nowhere: the completion answers 409 GITHUB_LINK_ENDED, the account
// stays unlinked, and the token is revoked at GitHub.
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
	if completed.Code != http.StatusConflict || errorCodeOf(t, completed) != apicode.GitHubLinkEnded.ServerName() {
		t.Errorf("the completion an unlink overtook: %d %s, want 409 %s", completed.Code, completed.Body.String(), apicode.GitHubLinkEnded.ServerName())
	}
	if after, err := rig.connections.Get(t.Context(), linkPrincipal); err != nil || after.State != "unlinked" {
		t.Errorf("the account after the defeated completion: %+v, %v", after, err)
	}
	revocations := github.seen(http.MethodDelete, "/applications/"+linkClientID+"/token")
	if len(revocations) != 1 || !strings.Contains(revocations[0].body, linkGitHubAccess) {
		t.Errorf("revocations: %+v, want the one exchanged token", revocations)
	}
}

// A completion whose COMMIT Postgres committed and whose answer was lost, after which the database
// cannot be reached, cannot learn whether its connection was written: it answers 500
// GITHUB_LINK_OUTCOME_UNKNOWN and revokes nothing at GitHub, so the token the committed connection
// holds stays live. The database is cut at once, while GitHub can still be reached, so a
// completion that revoked would be seen doing it.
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
	if completed.Code != http.StatusInternalServerError || errorCodeOf(t, completed) != apicode.GitHubLinkOutcomeUnknown.ServerName() {
		t.Fatalf("a completion whose outcome is unknown: %d %s, want 500 %s", completed.Code, completed.Body.String(), apicode.GitHubLinkOutcomeUnknown.ServerName())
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
