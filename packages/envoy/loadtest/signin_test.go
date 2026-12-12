package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// signInStandIn is an httptest stand-in for the stack's cookie Dispatch and its dev-oidc-issuer,
// both over plain http as the stack serves them. The Dispatch sets its sign-in state cookie and
// its dsession cookie Secure, as Dispatch does without DISPATCH_INSECURE_COOKIE, and signs a
// callback in only when the state cookie its start set comes back with it; it takes no identity
// header. The issuer signs an authorization in as the claims queued at its POST
// /_dev/sign-in-as, and refuses one with none queued, as dev-oidc-issuer without --sign-in-as
// does. serve answers every other Dispatch route, given the login the request's session cookie
// names ("" for none).
type signInStandIn struct {
	dispatch, issuer *httptest.Server
	serve            func(w http.ResponseWriter, r *http.Request, login string)

	mu sync.Mutex
	// queued are the claims POST /_dev/sign-in-as queued that no authorization took yet; overlap
	// is set when a claim was queued while another waited, which a one-at-a-time sign-in never
	// does.
	queued  []map[string]any
	overlap bool
	codes   map[string]map[string]any
	// sessions are each dsession value's login; signedIn the login of each callback's session,
	// in order; stateSeen the callbacks whose state cookie matched their state.
	sessions  map[string]string
	signedIn  []string
	stateSeen int
	// issueAs, when set, is the login whose session every callback issues, whoever signed in:
	// another person's cookie. headerWhoami makes GET /auth/whoami answer 200 for the person a
	// request names in the identity header and carries no cookie for, as a header Dispatch does.
	issueAs      string
	headerWhoami bool
}

const standInStateCookie = "dispatch_oauth_state"

func newSignInStandIn(t *testing.T, serve func(w http.ResponseWriter, r *http.Request, login string)) *signInStandIn {
	t.Helper()
	s := &signInStandIn{serve: serve, codes: map[string]map[string]any{}, sessions: map[string]string{}}
	issuer := http.NewServeMux()
	issuer.HandleFunc("POST /_dev/sign-in-as", s.queueSignIn)
	issuer.HandleFunc("GET /authorize", s.authorize)
	s.issuer = httptest.NewServer(issuer)
	t.Cleanup(s.issuer.Close)
	dispatch := http.NewServeMux()
	dispatch.HandleFunc("GET /auth/start", s.start)
	dispatch.HandleFunc("GET /auth/callback", s.callback)
	dispatch.HandleFunc("GET /auth/whoami", s.whoami)
	dispatch.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if s.serve == nil {
			http.NotFound(w, r)
			return
		}
		s.serve(w, r, s.login(r))
	})
	s.dispatch = httptest.NewServer(dispatch)
	t.Cleanup(s.dispatch.Close)
	return s
}

func (s *signInStandIn) queueSignIn(w http.ResponseWriter, r *http.Request) {
	var claims map[string]any
	if err := json.NewDecoder(r.Body).Decode(&claims); err != nil || len(claims) == 0 {
		http.Error(w, "want a JSON object of the next sign-in's ID token claims", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.queued) > 0 {
		s.overlap = true
	}
	s.queued = append(s.queued, claims)
	w.WriteHeader(http.StatusNoContent)
}

func (s *signInStandIn) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("client_id") != "loadtest" || q.Get("redirect_uri") != s.dispatch.URL+"/auth/callback" {
		http.Error(w, "redirect_uri_mismatch", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.queued) == 0 {
		http.Error(w, "no sign-in queued", http.StatusBadRequest)
		return
	}
	code := fmt.Sprintf("code-%d", len(s.codes))
	s.codes[code], s.queued = s.queued[0], s.queued[1:]
	http.Redirect(w, r, q.Get("redirect_uri")+"?"+url.Values{"code": {code}, "state": {q.Get("state")}}.Encode(), http.StatusFound)
}

func (s *signInStandIn) start(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	state := fmt.Sprintf("state-%d", len(s.signedIn)+len(s.codes))
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: standInStateCookie, Value: state, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode, MaxAge: 600})
	authorize := url.Values{"client_id": {"loadtest"}, "response_type": {"code"}, "redirect_uri": {s.dispatch.URL + "/auth/callback"}, "state": {state}, "nonce": {"n-" + state}}
	http.Redirect(w, r, s.issuer.URL+"/authorize?"+authorize.Encode(), http.StatusFound)
}

func (s *signInStandIn) callback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	http.SetCookie(w, &http.Cookie{Name: standInStateCookie, Path: "/", HttpOnly: true, Secure: true, MaxAge: -1})
	state, err := r.Cookie(standInStateCookie)
	if err != nil || state.Value != q.Get("state") {
		http.Error(w, "invalid or expired state — start over at /auth/start", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stateSeen++
	claims, ok := s.codes[q.Get("code")]
	delete(s.codes, q.Get("code"))
	if !ok {
		http.Error(w, "sign-in failed: unknown code", http.StatusBadGateway)
		return
	}
	username, _ := claims["cognito:username"].(string)
	login, federated := strings.CutPrefix(username, signInProvider+"_")
	groups, _ := claims["cognito:groups"].([]any)
	if !federated || claims["email"] != login || !slices.Contains(groups, any(signInGroup)) {
		http.Error(w, "sign-in refused", http.StatusForbidden)
		return
	}
	if s.issueAs != "" {
		login = s.issueAs
	}
	value := fmt.Sprintf("session-%d", len(s.sessions))
	s.sessions[value] = login
	s.signedIn = append(s.signedIn, login)
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: value, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, MaxAge: 30 * 24 * 3600})
	http.Redirect(w, r, "/", http.StatusFound)
}

func (s *signInStandIn) whoami(w http.ResponseWriter, r *http.Request) {
	login := s.login(r)
	s.mu.Lock()
	header := s.headerWhoami
	s.mu.Unlock()
	if login == "" && header && r.Header.Get("X-Dispatch-User") != "" {
		login = r.Header.Get("X-Dispatch-User")
	}
	if login == "" {
		http.Error(w, `{"error":"sign in","code":"UNAUTHENTICATED"}`, http.StatusUnauthorized)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"event_head": "1", "kind": "user", "login": login})
}

// login is the login the request's dsession cookie names, "" for none.
func (s *signInStandIn) login(r *http.Request) string {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[c.Value]
}

// sessionOf is the login the Cookie header value cookie names at the stand-in, "" for none.
func (s *signInStandIn) sessionOf(cookie string) string {
	value, ok := strings.CutPrefix(cookie, sessionCookie+"=")
	if !ok {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[value]
}

// TestCookieSignInRefusesAnotherPersonsCookie: a sign-in of a name against the stand-in, whose
// cookies are Secure over plain http, carries the start's state cookie to the callback by hand and
// keeps the dsession cookie the callback set, which names the name's address; it queued the
// claims dev-oidc-issuer's person builds for that address in the pool group. A callback that
// issues another person's cookie fails the sign-in at its whoami, naming the address it got.
func TestCookieSignInRefusesAnotherPersonsCookie(t *testing.T) {
	ctx := context.Background()
	s := newSignInStandIn(t, nil)
	a := newAPI(s.dispatch.URL, "token", 4)

	cookie, at, err := signIn(ctx, a, "person-0")
	if err != nil {
		t.Fatalf("signIn: %v", err)
	}
	if got := s.sessionOf(cookie); got != "person-0@loadtest.test" {
		t.Fatalf("the sign-in kept %q, which names %q at the stand-in, want the session of person-0@loadtest.test", cookie, got)
	}
	if at.IsZero() {
		t.Fatal("the sign-in names no time")
	}
	s.mu.Lock()
	stateSeen, signedIn := s.stateSeen, slices.Clone(s.signedIn)
	s.mu.Unlock()
	if stateSeen != 1 || !slices.Equal(signedIn, []string{"person-0@loadtest.test"}) {
		t.Fatalf("the callback saw its state cookie %d times and signed in %q, want once and person-0@loadtest.test", stateSeen, signedIn)
	}
	claims := signInClaims("person-0@loadtest.test")
	if claims["cognito:username"] != "DevIdP_person-0@loadtest.test" || claims["email"] != "person-0@loadtest.test" || claims["sub"] != "person-0@loadtest.test" {
		t.Fatalf("claims %v are not dev-oidc-issuer's person(person-0@loadtest.test, %s)", claims, signInGroup)
	}

	t.Run("a callback that issues another person's cookie fails at whoami", func(t *testing.T) {
		s.mu.Lock()
		s.issueAs = "person-seed@loadtest.test"
		s.mu.Unlock()
		_, _, err := signIn(ctx, a, "person-1")
		if err == nil || !strings.Contains(err.Error(), `names "person-seed@loadtest.test"`) || !strings.Contains(err.Error(), "person-1@loadtest.test") {
			t.Fatalf("err = %v, want the sign-in of person-1@loadtest.test refused, naming the address its cookie names", err)
		}
	})
}

// sentRequest is what the recording server saw of one request: its route and the headers that
// name a person or an agent.
type sentRequest struct {
	method, path                       string
	cookie, user, origin, auth, accept string
	resumeSince                        string
	subscribed                         bool
}

// requestLog records what each request reached a recording server with.
type requestLog struct {
	mu   sync.Mutex
	reqs []sentRequest
}

func (l *requestLog) add(r sentRequest) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reqs = append(l.reqs, r)
}

func (l *requestLog) all() []sentRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.reqs)
}

// on is the requests to path seen so far.
func (l *requestLog) on(path string) []sentRequest {
	var out []sentRequest
	for _, r := range l.all() {
		if r.path == path {
			out = append(out, r)
		}
	}
	return out
}

func sentOf(r *http.Request) sentRequest {
	return sentRequest{method: r.Method, path: r.URL.Path, cookie: r.Header.Get("Cookie"), user: r.Header.Get("X-Dispatch-User"),
		origin: r.Header.Get("Origin"), auth: r.Header.Get("Authorization"), accept: r.Header.Get("Accept")}
}

// recordingDispatch serves what a step's people reach and records each request: /ws/live
// upgrades, reads the subscribe frame, answers events_start and event 41 and ends the socket, so a
// resuming socket reconnects; the SSE feed holds its stream open; a document socket reads until it
// ends; every other route answers {}.
func recordingDispatch(t *testing.T, sent *requestLog) *httptest.Server {
	t.Helper()
	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := sentOf(r)
		switch {
		case r.URL.Path == "/ws/live":
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				sent.add(rec)
				return
			}
			defer conn.Close()
			var sub struct {
				Resume *struct {
					Since string `json:"since"`
				} `json:"resume"`
			}
			if conn.ReadJSON(&sub) == nil {
				rec.subscribed = true
				if sub.Resume != nil {
					rec.resumeSince = sub.Resume.Since
				}
			}
			sent.add(rec)
			if rec.subscribed {
				_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"events_start","sub":"events","since":"`+rec.resumeSince+`","replay_complete":true}`))
				_ = conn.WriteMessage(websocket.TextMessage, []byte(liveFrameText(41)))
			}
		case r.URL.Path == ssePath:
			sent.add(rec)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, ": open\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		case strings.HasPrefix(r.URL.Path, "/ws/doc/"):
			sent.add(rec)
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		default:
			sent.add(rec)
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// standInPeople is a cookie step's people who signed in as names, each with the cookie
// dsession=c-<name>.
func standInPeople(origin string, names ...string) *personAuth {
	p := &personAuth{origin: origin, cookies: map[string]string{}}
	for _, name := range names {
		p.cookies[name] = sessionCookie + "=c-" + name
	}
	return p
}

// TestAPersonWithNoCookieIsNeverSentAsTheHeader: under cookie sign-in, a person request, the
// dashboard probe's live socket, a live socket without resume and its resumed reconnect, an SSE
// stream and a document socket of a signed-in name each carry its session cookie and no
// X-Dispatch-User; an unsafe request carries the server's own Origin besides; an agent request
// keeps the bearer. Each of them for a name never signed in fails without sending anything, and
// names that name. Under header sign-in a request still names its person in the header.
func TestAPersonWithNoCookieIsNeverSentAsTheHeader(t *testing.T) {
	var sent requestLog
	srv := recordingDispatch(t, &sent)
	liveURL, err := liveSocketURL(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	cookieOf := func(name string) string { return sessionCookie + "=c-" + name }
	carries := func(t *testing.T, r sentRequest, name string) {
		t.Helper()
		if r.cookie != cookieOf(name) || r.user != "" || r.auth != "" {
			t.Fatalf("%s %s reached the server with Cookie %q, X-Dispatch-User %q and Authorization %q, want %s's cookie alone", r.method, r.path, r.cookie, r.user, r.auth, name)
		}
	}
	refused := func(t *testing.T, people *personAuth, name string, before int, err error) {
		t.Helper()
		if !errors.Is(err, errNotSignedIn) && (err == nil || !strings.Contains(err.Error(), errNotSignedIn.Error())) {
			t.Fatalf("err = %v, want the refusal of a person never signed in", err)
		}
		if after := len(sent.all()); after != before {
			t.Fatalf("the server saw %d requests after the refusal, want none: %+v", after-before, sent.all()[before:])
		}
		if got := people.refusedName(); got != name {
			t.Fatalf("refusedName = %q, want %q", got, name)
		}
	}

	t.Run("a request", func(t *testing.T) {
		ctx := context.Background()
		people := standInPeople(srv.URL, "person-0")
		a := newAPI(srv.URL, "token", 4)
		a.people = people
		before := len(sent.all())
		if res := a.call(ctx, http.MethodGet, "/api/v1/issues/LGA-1", who{person: "person-0"}, nil); !res.ok() {
			t.Fatalf("GET as person-0: %d %v", res.status, res.err)
		}
		if res := a.call(ctx, http.MethodPost, "/api/v1/issues/LGA-1/comments", who{person: "person-0"}, map[string]any{"body": "x"}); !res.ok() {
			t.Fatalf("POST as person-0: %d %v", res.status, res.err)
		}
		if res := a.call(ctx, http.MethodGet, "/api/v1/projects", who{}, nil); !res.ok() {
			t.Fatalf("GET as the agent: %d %v", res.status, res.err)
		}
		got := sent.all()[before:]
		if len(got) != 3 {
			t.Fatalf("the server saw %d requests, want 3: %+v", len(got), got)
		}
		carries(t, got[0], "person-0")
		if got[0].origin != "" {
			t.Fatalf("the GET carried Origin %q, want none", got[0].origin)
		}
		carries(t, got[1], "person-0")
		if got[1].origin != srv.URL {
			t.Fatalf("the POST carried Origin %q, want the server's own %s", got[1].origin, srv.URL)
		}
		if got[2].auth != "Bearer token" || got[2].cookie != "" || got[2].user != "" {
			t.Fatalf("the agent request carried Authorization %q, Cookie %q and X-Dispatch-User %q, want the bearer alone", got[2].auth, got[2].cookie, got[2].user)
		}

		before = len(sent.all())
		res := a.call(ctx, http.MethodPost, "/api/v1/issues/LGA-1/comments", who{person: "person-9"}, map[string]any{"body": "x"})
		refused(t, people, "person-9", before, res.err)
		if res.transient() {
			t.Fatal("the refusal reads as transient, so a retrying call would send it again")
		}

		a.people = nil
		before = len(sent.all())
		if res := a.call(ctx, http.MethodGet, "/api/v1/issues/LGA-1", who{person: "person-9"}, nil); !res.ok() {
			t.Fatalf("GET under header sign-in: %d %v", res.status, res.err)
		}
		if got := sent.all()[before]; got.user != "person-9" || got.cookie != "" {
			t.Fatalf("under header sign-in the request carried X-Dispatch-User %q and Cookie %q, want the header alone", got.user, got.cookie)
		}
	})

	t.Run("the dashboard probe", func(t *testing.T) {
		ctx := context.Background()
		before := len(sent.all())
		if _, _, err := probeDashboard(ctx, srv.URL, standInPeople(srv.URL, probeViewer)); err != nil {
			t.Fatalf("probeDashboard: %v", err)
		}
		dial := testwait.Until(t, "the probe's dial recorded", func() ([]sentRequest, bool) {
			got := sent.all()[before:]
			return got, len(got) >= 1
		})
		carries(t, dial[0], probeViewer)
		people := standInPeople(srv.URL, "viewer-0")
		before = len(sent.all())
		_, _, err := probeDashboard(ctx, srv.URL, people)
		refused(t, people, probeViewer, before, err)
	})

	for _, resume := range []bool{false, true} {
		t.Run(fmt.Sprintf("a live socket, resume %t", resume), func(t *testing.T) {
			fake := clocktest.New(time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC))
			people := standInPeople(srv.URL, "viewer-0")
			sockets := &liveSockets{
				url: liveURL, dialer: &websocket.Dialer{}, people: people, resume: resume, retry: time.Second, clock: fake,
				head:         func(context.Context) (int64, error) { return 41, nil },
				restartBegun: func() bool { return false },
				frame:        func(liveFrame) {},
			}
			before := len(sent.all())
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan struct{})
			go func() {
				defer close(done)
				sockets.run(ctx, 0)
			}()
			dials := 1
			if resume {
				// The first socket ends once it has read event 41; its reconnect resumes since 41.
				fake.Set(fake.AwaitArmed(t, "the socket's wait before its reconnect", 1)[0])
				dials = 2
			}
			got := testwait.Until(t, "the socket's dials recorded", func() ([]sentRequest, bool) {
				var live []sentRequest
				for _, r := range sent.all()[before:] {
					if r.path == "/ws/live" {
						live = append(live, r)
					}
				}
				return live, len(live) >= dials
			})
			cancel()
			testwait.Receive(t, "the socket's run to return once its context ended", done)
			for _, dial := range got {
				carries(t, dial, "viewer-0")
			}
			if resume && got[1].resumeSince != "41" {
				t.Fatalf("the second dial subscribed with since %q, want the resume since 41", got[1].resumeSince)
			}

			// The socket of a viewer never signed in returns at once, having dialled nothing; one
			// that dials instead is stopped and fails the row at its first dial.
			before = len(sent.all())
			unsignedCtx, stopUnsigned := context.WithCancel(context.Background())
			unsigned := make(chan struct{})
			go func() {
				defer close(unsigned)
				sockets.run(unsignedCtx, 1)
			}()
			returned := testwait.Until(t, "the socket of a viewer never signed in to return or dial", func() (bool, bool) {
				select {
				case <-unsigned:
					return true, true
				default:
					return false, len(sent.all()) > before
				}
			})
			stopUnsigned()
			testwait.Receive(t, "the socket of a viewer never signed in to stop", unsigned)
			if !returned {
				t.Fatalf("the socket of viewer-1, never signed in, dialled: %+v", sent.all()[before:])
			}
			refused(t, people, "viewer-1", before, errNotSignedIn)
		})
	}

	t.Run("an SSE stream", func(t *testing.T) {
		people := standInPeople(srv.URL, "viewer-0")
		st := &step{
			cfg:      runConfig{live: 2, dashboard: dashboardSSE},
			nonce:    1,
			winStart: time.Now().Add(-time.Minute),
			winEnd:   time.Now().Add(time.Minute),
			people:   people,
		}
		before := len(sent.all())
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		ds := st.startDashboard(ctx, srv.URL+ssePath, nil)
		if got := people.refusedName(); got != "viewer-1" {
			t.Fatalf("refusedName = %q, want viewer-1, whose stream must not open", got)
		}
		streams := testwait.Until(t, "viewer-0's stream recorded", func() ([]sentRequest, bool) {
			var got []sentRequest
			for _, r := range sent.all()[before:] {
				if r.path == ssePath {
					got = append(got, r)
				}
			}
			return got, len(got) >= 1
		})
		cancel()
		ds.wait()
		for _, r := range sent.all()[before:] {
			carries(t, r, "viewer-0")
		}
		if streams[0].accept != "text/event-stream" {
			t.Fatalf("the stream asked for %q, want text/event-stream", streams[0].accept)
		}
	})

	t.Run("a document socket", func(t *testing.T) {
		ctx := context.Background()
		people := standInPeople(srv.URL, "person-0")
		url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/doc/doc-1?schema_version=1"
		before := len(sent.all())
		c, err := dialEditor(ctx, url, "person-0", "1", people, &editorDoc{key: "LGA-1", artifactID: "doc-1", editors: 1}, newEditorStats())
		if err != nil {
			t.Fatalf("dialEditor: %v", err)
		}
		c.close()
		got := sent.all()[before:]
		if len(got) != 1 {
			t.Fatalf("the server saw %d requests, want the one upgrade: %+v", len(got), got)
		}
		carries(t, got[0], "person-0")
		if got[0].origin != "" {
			t.Fatalf("the upgrade carried Origin %q, want none", got[0].origin)
		}
		before = len(sent.all())
		if c, err = dialEditor(ctx, url, "person-9", "1", people, &editorDoc{key: "LGA-1", artifactID: "doc-1", editors: 1}, newEditorStats()); c != nil {
			c.close()
		}
		refused(t, people, "person-9", before, err)
	})
}

// TestARunSignsInEveryNameItsConfigurationSends: a polls step's configuration (the polls route
// mix at 1015.8 requests a second, no events, -live at its default of 34) signs in, one at a time,
// person-0 to person-6, viewer-0 to viewer-33 and viewer-probe, each as <name>@loadtest.test, and
// writes each to signins.json in that order before its window; with the seam's extra names given,
// those after them. The step's request generator then sends every person read as a name it signed
// in, by that name's cookie alone.
func TestARunSignsInEveryNameItsConfigurationSends(t *testing.T) {
	routes, err := loadRouteMix(pollsRouteMixName)
	if err != nil {
		t.Fatal(err)
	}
	pollsStep := runConfig{requests: 1015.8, events: 0, human: 0.1, sessions: 8, rngSeed: 1,
		routes: routes, baselineRoutes: routes, live: defaultLiveSockets(1015.8, nil), polls: pollsTestSeedFixture(t)}
	if pollsStep.live != 34 {
		t.Fatalf("-live defaults to %d for a polls step, want 34", pollsStep.live)
	}
	var want []string
	for i := range 7 {
		want = append(want, fmt.Sprintf("person-%d", i))
	}
	for i := range 34 {
		want = append(want, fmt.Sprintf("viewer-%d", i))
	}
	want = append(want, "viewer-probe")
	var clients []string
	for i := range 10 {
		clients = append(clients, fmt.Sprintf("map-client-%02d", i))
	}

	var reads requestLog
	s := newSignInStandIn(t, func(w http.ResponseWriter, r *http.Request, login string) {
		rec := sentOf(r)
		rec.cookie = login
		reads.add(rec)
		_, _ = io.WriteString(w, `{}`)
	})

	for _, tc := range []struct {
		name  string
		extra []string
		want  []string
	}{
		{"a polls step", nil, want},
		{"a polls step with the seam's extra names", clients, slices.Concat(want, clients)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := pollsStep
			cfg.signInExtra = tc.extra
			cfg.out = t.TempDir()
			s.mu.Lock()
			firstSignIn := len(s.signedIn)
			s.mu.Unlock()
			a := newAPI(s.dispatch.URL, "token", 64)
			people, err := signInRun(context.Background(), cfg, a, log.New(io.Discard, "", 0))
			if err != nil {
				t.Fatalf("signInRun: %v", err)
			}
			windowStart := time.Now()

			b, err := os.ReadFile(filepath.Join(cfg.out, signInsFile))
			if err != nil {
				t.Fatal(err)
			}
			var recs []signInRecord
			if err := decodeStrictJSON(b, &recs); err != nil {
				t.Fatalf("signins.json: %v", err)
			}
			var names []string
			for i, rec := range recs {
				names = append(names, rec.Name)
				switch {
				case rec.Login != rec.Name+"@loadtest.test":
					t.Fatalf("%s signed in as %q, want %s@loadtest.test", rec.Name, rec.Login, rec.Name)
				case rec.SignedInAt.IsZero() || !rec.SignedInAt.Before(windowStart):
					t.Fatalf("%s signed in at %s, want a time before the window at %s", rec.Name, rec.SignedInAt, windowStart)
				case i > 0 && rec.SignedInAt.Before(recs[i-1].SignedInAt):
					t.Fatalf("%s signed in at %s, before %s at %s: signins.json is not in sign-in order", rec.Name, rec.SignedInAt, recs[i-1].Name, recs[i-1].SignedInAt)
				}
				if got := s.sessionOf(people.cookies[rec.Name]); got != rec.Login {
					t.Fatalf("%s's kept cookie names %q at the server, want %s", rec.Name, got, rec.Login)
				}
			}
			if !slices.Equal(names, tc.want) {
				t.Fatalf("signins.json names\n%q\nwant\n%q", names, tc.want)
			}
			s.mu.Lock()
			signedIn, overlap := slices.Clone(s.signedIn[firstSignIn:]), s.overlap
			s.mu.Unlock()
			for i, name := range tc.want {
				if i >= len(signedIn) || signedIn[i] != name+"@loadtest.test" {
					t.Fatalf("the server signed in %q, want each name's address in order", signedIn)
				}
			}
			if overlap {
				t.Fatal("a sign-in queued its claims while another's waited: the names did not sign in one at a time")
			}

			lg := log.New(io.Discard, "", 0)
			cfg.duration = 300 * time.Millisecond
			st := newStep(cfg, planFixtureSeed(8), lg, 1)
			st.people = people
			a.people = people
			p := st.pops[0]
			p.writes = newCollector[writeRec](1)
			before := len(reads.all())
			st.openWindow(time.Now())
			var done <-chan struct{}
			p.reqs, done = st.runRequests(context.Background(), a, p)
			<-done
			persons := 0
			for _, r := range reads.all()[before:] {
				if r.auth != "" {
					continue
				}
				persons++
				if r.user != "" || !slices.Contains(tc.want, strings.TrimSuffix(r.cookie, "@loadtest.test")) {
					t.Fatalf("a person read of %s reached the server as %q with X-Dispatch-User %q, want a signed-in name's cookie alone", r.path, r.cookie, r.user)
				}
			}
			if persons == 0 {
				t.Fatal("the generator sent no person read")
			}
			if name := people.refusedName(); name != "" {
				t.Fatalf("the generator tried to send as %s, whom the run did not sign in", name)
			}
		})
	}
}
