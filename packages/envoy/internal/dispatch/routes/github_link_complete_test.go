package routes

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/oauth2"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/callerheadertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/github"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githuboauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/commitfaulttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const linkServedOrigin = "https://b.dispatch.example"

const (
	linkGitHubAccess       = "ghu_linkrows_access_not_a_secret"
	linkGitHubLinkedAccess = "ghu_linkrows_linked_not_a_secret"
)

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
		if form.Get("grant_type") == "refresh_token" {
			_, _ = io.WriteString(w, `{"error":"bad_refresh_token"}`)
			return
		}
		if g.refusal != "" {
			_, _ = fmt.Fprintf(w, `{"error":%q}`, g.refusal)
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
	served      *store.Store
	handler     http.Handler
	cookies     []*http.Cookie
	sessions    *memorySessionStore
	database    *store.Store
	connections *github.Connections
	github      *linkGitHub
	clock       *clocktest.Fake
	principals  *answeredPrincipals
}

type answeredPrincipals struct {
	auth.PrincipalStore
	answered func()
}

func (s *answeredPrincipals) BoundPrincipal(ctx context.Context, email, run string) (auth.Principal, bool, error) {
	principal, bound, err := s.PrincipalStore.BoundPrincipal(ctx, email, run)
	if s.answered != nil {
		s.answered()
	}
	return principal, bound, err
}

func newLinkCompletionRig(t *testing.T, github *linkGitHub) linkCompletionRig {
	t.Helper()
	return newLinkCompletionRigOn(t, github, nil, nil)
}

func newLinkCompletionRigOn(t *testing.T, fake *linkGitHub, wire func(*pgxpool.Config), principalErr error, configure ...func(*AppContext)) linkCompletionRig {
	t.Helper()
	server := httptest.NewServer(fake)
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
			Principals: linkPrincipals{email: linkEmail, run: linkRun, principal: linkPrincipal, err: principalErr}},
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
	for _, apply := range configure {
		apply(ctx)
	}
	handler, background := New(ctx, api.Register, roles.All)
	cleanupRouterBackground(t, background)
	return linkCompletionRig{
		served:      served,
		handler:     handler,
		cookies:     signedInAt(t, linkGeneration),
		sessions:    sessions,
		database:    database,
		connections: github.NewConnections(database.Pool, testSigningKey),
		github:      fake,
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

func linkStartRequest(origin string, cookies []*http.Cookie) *http.Request {
	request := httptest.NewRequest(http.MethodPost, origin+githubLinkStartPath, nil)
	request.Header.Set("Origin", origin)
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	return request
}

func (r linkCompletionRig) startAt(t *testing.T, origin string, cookies []*http.Cookie) startedFlow {
	t.Helper()
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, linkStartRequest(origin, cookies))
	_, host, _ := strings.Cut(origin, "://")
	location := onwardAddress(t, response, host)
	cookie := flowCookieOf(response)
	if cookie == nil {
		t.Fatalf("the link start at %s sets no flow cookie", origin)
	}
	return startedFlow{cookie: cookie, state: location.Query().Get("state"), challenge: location.Query().Get("code_challenge")}
}

func (r linkCompletionRig) callback(query url.Values) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, linkCallback+"?"+query.Encode(), nil))
	return response
}

func (r linkCompletionRig) complete(origin string, cookies []*http.Cookie, code, state string) *httptest.ResponseRecorder {
	return r.completeWith(origin, cookies, strings.NewReader(url.Values{"code": {code}, "state": {state}}.Encode()))
}

func (r linkCompletionRig) completeWith(origin string, cookies []*http.Cookie, form io.Reader) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, linkCompleteRequest(origin, cookies, form))
	return response
}

func linkCompleteRequest(origin string, cookies []*http.Cookie, form io.Reader) *http.Request {
	request := httptest.NewRequest(http.MethodPost, origin+githubLinkCompletePath, form)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", origin)
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	return request
}

// TestAnAbortedLinkStartKeepsItsPooledConnection: the link start, mounted beside the route table,
// marks no transaction for the nested-acquire check and takes no step before a commit, and a client
// that ends its request while the transaction waits for a lock still costs the pool no connection.
func TestAnAbortedLinkStartKeepsItsPooledConnection(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var closed sync.Map
	rig := newLinkCompletionRigOn(t, &linkGitHub{}, func(config *pgxpool.Config) {
		config.BeforeClose = func(conn *pgx.Conn) { closed.Store(conn.PgConn().PID(), true) }
	}, nil)
	holder, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the pending links: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `lock table github_pending_links in exclusive mode`); err != nil {
		t.Fatalf("hold the pending links: %v", err)
	}
	client, endClient := context.WithCancel(ctx)
	defer endClient()
	served := make(chan struct{})
	go func() {
		defer close(served)
		rig.handler.ServeHTTP(httptest.NewRecorder(), linkStartRequest(linkOrigin, rig.cookies).WithContext(client))
	}()
	backend := testwait.Until(t, "the link start to wait for the pending links", func() (uint32, bool) {
		var pid uint32
		err := holder.QueryRow(ctx, `select coalesce((select pid from pg_locks
			where not granted and pg_backend_pid() = any(pg_blocking_pids(pid)) limit 1), 0)`).Scan(&pid)
		if err != nil {
			t.Fatalf("read what waits for the pending links: %v", err)
		}
		return pid, pid != 0
	})
	endClient()
	testwait.Receive(t, "the link start's handler to return", served)
	testwait.Until(t, "the aborted link start's connection to be idle in the pool", func() (bool, bool) {
		if _, gone := closed.Load(backend); gone {
			t.Fatalf("the pool closed backend %d, which ran the aborted link start, want it kept", backend)
		}
		idle := false
		for _, conn := range storetest.IdleConnections(t, ctx, rig.served.Pool) {
			idle = idle || conn.Conn().PgConn().PID() == backend
			conn.Release()
		}
		return idle, idle
	})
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
	if completed.Code != http.StatusOK || completed.Body.String() != "{\"ok\":true}\n" {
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
	linked, err := rig.connections.Account(t.Context(), linkPrincipal)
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

// A link is recorded for a person who is signed in when it is: a completion whose form ends after
// their sign-in did asks GitHub for nothing, and one whose sign-in ends while GitHub answers, or
// while the record waits for another transaction, or right after the last answer about the person,
// keeps nothing and gives the token it was handed back. A relink refused there leaves the account it would have replaced linked, with
// its token. The same waits under a live sign-in link the account once.
//
// Controls: the person read before the form alone links the account in the first row, the person
// not read again before the record links it in the second, a record that asks nothing before its
// commit links it in the two after that, and one whose person counts as read once the answer is there
// links it in the row whose last answer is slow.
func TestAGitHubLinkWhoseSignInEndsBeforeItIsRecordedIsNot(t *testing.T) {
	t.Parallel()
	held := func() *linkGitHub { return &linkGitHub{arrived: make(chan struct{}, 1), release: make(chan struct{})} }
	recordHeld := func(t *testing.T, rig linkCompletionRig, cookies []*http.Cookie, form string, signOut func()) *httptest.ResponseRecorder {
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- rig.completeWith(linkOrigin, cookies, strings.NewReader(form)) }()
		testwait.Receive(t, "GitHub to be asked for the token", rig.github.arrived)
		holder, err := rig.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("begin the holding transaction: %v", err)
		}
		t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
		if _, err := holder.Exec(t.Context(), `lock table github_pending_links, github_connections in exclusive mode`); err != nil {
			t.Fatalf("hold the links: %v", err)
		}
		close(rig.github.release)
		storetest.WaitForLockWaiters(t, holder, 1)
		signOut()
		rig.clock.Advance(10 * time.Second)
		if err := holder.Rollback(t.Context()); err != nil {
			t.Fatalf("release the links: %v", err)
		}
		return testwait.Receive(t, "the completion's answer", done)
	}
	slowlyAnswered := func(_ *testing.T, rig linkCompletionRig, cookies []*http.Cookie, form string, signOut func()) *httptest.ResponseRecorder {
		rig.principals.answered = func() {
			if len(rig.github.seen(http.MethodGet, "/user")) != 0 {
				signOut()
				rig.clock.Advance(10 * time.Second)
			}
		}
		return rig.completeWith(linkOrigin, cookies, strings.NewReader(form))
	}
	for _, row := range []struct {
		name      string
		github    *linkGitHub
		complete  func(t *testing.T, rig linkCompletionRig, cookies []*http.Cookie, form string, signOut func()) *httptest.ResponseRecorder
		exchanged int
		linked    bool
		lives     bool
	}{
		{"its form is late", &linkGitHub{}, func(_ *testing.T, rig linkCompletionRig, cookies []*http.Cookie, form string, signOut func()) *httptest.ResponseRecorder {
			return rig.completeWith(linkOrigin, cookies, io.MultiReader(strings.NewReader(form[:len(form)-1]), meanwhile(signOut), strings.NewReader(form[len(form)-1:])))
		}, 0, false, false},
		{"GitHub's answer is", held(), func(t *testing.T, rig linkCompletionRig, cookies []*http.Cookie, form string, signOut func()) *httptest.ResponseRecorder {
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- rig.completeWith(linkOrigin, cookies, strings.NewReader(form)) }()
			testwait.Receive(t, "GitHub to be asked for the token", rig.github.arrived)
			signOut()
			close(rig.github.release)
			return testwait.Receive(t, "the completion's answer", done)
		}, 1, false, false},
		{"its record, held by another transaction, is", held(), recordHeld, 1, false, false},
		{"its relink's record, held by another transaction, is", held(), recordHeld, 1, true, false},
		{"its held record is and the sign-in lives", held(), recordHeld, 1, false, true},
		{"its relink's held record is and the sign-in lives", held(), recordHeld, 1, true, true},
		{"its last answer about the person is slow, and the sign-in", &linkGitHub{}, slowlyAnswered, 1, false, false},
		{"its last answer about the person is slow and the sign-in lives", &linkGitHub{}, slowlyAnswered, 1, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake, principals := clocktest.New(time.Now()), &answeredPrincipals{}
			rig := newLinkCompletionRigOn(t, row.github, nil, nil, func(ctx *AppContext) {
				ctx.apiDeps.Clock = fake
				people := ctx.Identity.(identity.CookieIdentity)
				principals.PrincipalStore, people.Principals = people.Principals, principals
				ctx.Identity = people
			})
			rig.clock, rig.principals = fake, principals
			wantReturned, wantGeneration := []string{}, int64(0)
			if row.linked {
				linkAccount(t, rig.connections)
				wantGeneration = 1
			}
			flow := rig.startAt(t, linkOrigin, rig.cookies)
			form := url.Values{"code": {"the-code"}, "state": {flow.state}}.Encode()
			completed := row.complete(t, rig, append([]*http.Cookie{flow.cookie}, rig.cookies...), form, func() {
				if row.lives {
					return
				}
				if err := rig.sessions.RevokeSessions(context.Background(), linkEmail); err != nil {
					t.Error(err)
				}
			})
			switch {
			case row.lives:
				if completed.Code != http.StatusOK {
					t.Fatalf("the live sign-in's completion: %d %s, want 200", completed.Code, completed.Body)
				}
				wantGeneration++
				if row.linked {
					wantReturned = append(wantReturned, linkGitHubLinkedAccess)
				}
			default:
				requireCodedRefusal(t, "the completion", completed, http.StatusUnauthorized, "NO_IDENTITY")
				if named := completed.Header().Values(callerheadertest.Header); len(named) != 0 {
					t.Errorf("the completion's refusal names the caller %v, want none once the sign-in ended", named)
				}
				if row.exchanged != 0 {
					wantReturned = append(wantReturned, linkGitHubAccess)
				}
			}
			linked, err := rig.connections.Account(t.Context(), linkPrincipal)
			if err != nil || (linked.State == "connected") != (wantGeneration != 0) || linked.ConnectionGeneration != wantGeneration {
				t.Errorf("the account after the completion: %+v, %v, want it at generation %d, where 0 is not linked", linked, err, wantGeneration)
			}
			if exchanged := rig.github.seen(http.MethodPost, "/login/oauth/access_token"); len(exchanged) != row.exchanged {
				t.Errorf("GitHub handed out %d tokens, want %d", len(exchanged), row.exchanged)
			}
			returned := []string{}
			for _, request := range rig.github.seen(http.MethodDelete, "/applications/"+linkClientID+"/token") {
				var given struct {
					AccessToken string `json:"access_token"`
				}
				if err := json.Unmarshal([]byte(request.body), &given); err != nil {
					t.Fatalf("read a revocation GitHub was sent: %v", err)
				}
				returned = append(returned, given.AccessToken)
			}
			if !slices.Equal(returned, wantReturned) {
				t.Errorf("GitHub was given back %v, want %v", returned, wantReturned)
			}
		})
	}
}

func linkAccount(t *testing.T, connections *github.Connections) {
	t.Helper()
	if err := connections.StartLink(t.Context(), "the-first-flow", linkEmail, linkPrincipal, githubLinkTTL); err != nil {
		t.Fatalf("start the first link: %v", err)
	}
	claim, err := connections.ClaimLink(t.Context(), "the-first-flow", linkEmail, linkPrincipal, githubLinkTTL)
	if err != nil {
		t.Fatalf("take the first link's flow: %v", err)
	}
	if err := connections.CompleteLink(t.Context(), claim, githuboauth.User{ID: 7100001, Login: "octo-alice"},
		githuboauth.Tokens{AccessToken: linkGitHubLinkedAccess}, nil); err != nil {
		t.Fatalf("complete the first link: %v", err)
	}
}

// The token of a link that was not kept is given back to GitHub although the link's own time is up,
// as it is when judging the person a second time took the rest of it.
//
// Control: a revocation bounded by the link's context alone is never sent.
func TestAnUnkeptGitHubTokenIsRevokedPastItsLinksTime(t *testing.T) {
	t.Parallel()
	github := &linkGitHub{}
	server := httptest.NewServer(github)
	t.Cleanup(server.Close)
	spent, cancel := context.WithCancel(t.Context())
	cancel()
	revokeUnkeptGitHubToken(spent, githuboauth.New(linkClientID, linkClientSecret, server.URL, server.URL), linkGitHubAccess)
	revoked := github.seen(http.MethodDelete, "/applications/"+linkClientID+"/token")
	if len(revoked) != 1 || !strings.Contains(revoked[0].body, linkGitHubAccess) {
		t.Errorf("GitHub was sent the revocations %+v, want the one of the unkept token", revoked)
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
	if completed.Code != http.StatusConflict || errorCodeOf(t, completed) != apicode.GitHubLinkEnded.ServerName() {
		t.Errorf("the completion an unlink overtook: %d %s, want 409 %s", completed.Code, completed.Body.String(), apicode.GitHubLinkEnded.ServerName())
	}
	if after, err := rig.connections.Account(t.Context(), linkPrincipal); err != nil || after.State != "unlinked" {
		t.Errorf("the account after the defeated completion: %+v, %v", after, err)
	}
	revocations := github.seen(http.MethodDelete, "/applications/"+linkClientID+"/token")
	if len(revocations) != 1 || !strings.Contains(revocations[0].body, linkGitHubAccess) {
		t.Errorf("revocations: %+v, want the one exchanged token", revocations)
	}
}

func TestACompletionWhoseOutcomeIsUnknownRevokesNothing(t *testing.T) {
	t.Parallel()
	fault := commitfaulttest.New()
	github := &linkGitHub{}
	rig := newLinkCompletionRigOn(t, github, func(config *pgxpool.Config) {
		config.ConnConfig.DialFunc = fault.Wrap(config.ConnConfig.DialFunc)
	}, nil)
	flow := rig.startAt(t, linkOrigin, rig.cookies)
	fault.Arm(commitfaulttest.Cut, "insert into github_connections")
	completed := rig.complete(linkOrigin, append([]*http.Cookie{flow.cookie}, rig.cookies...), "the-code", flow.state)
	if completed.Code != http.StatusInternalServerError || errorCodeOf(t, completed) != apicode.GitHubLinkOutcomeUnknown.ServerName() {
		t.Fatalf("a completion whose outcome is unknown: %d %s, want 500 %s", completed.Code, completed.Body.String(), apicode.GitHubLinkOutcomeUnknown.ServerName())
	}
	if revocations := github.seen(http.MethodDelete, "/applications/"+linkClientID+"/token"); len(revocations) != 0 {
		t.Fatalf("revocations of a token the connection may hold: %+v", revocations)
	}
	connection, err := rig.connections.Account(t.Context(), linkPrincipal)
	if err != nil || connection.State != "connected" {
		t.Fatalf("the account the lost COMMIT linked: %+v, %v", connection, err)
	}
	if token, err := rig.connections.AccessToken(t.Context(), connection); err != nil || token != linkGitHubAccess {
		t.Fatalf("the connection's token: %q, %v, want the exchanged one", token, err)
	}
}
