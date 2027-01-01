package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	dispatchidentity "github.com/sjawhar/envoy/internal/dispatch/identity"
	dispatchroutes "github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/githubfake"
	"github.com/sjawhar/envoy/roleholder"
)

type refusedRead struct {
	callers string
	status  int
	why     string
}

// refusedPairs are the reads that the server refuses to a kind of caller, each for a reason that no
// draw of the replay changes.
var refusedPairs = func() map[string]refusedRead {
	const (
		agentAndPerson = accesslog.KindSession + " " + mixPersonKind
		noSuchRoute    = "the server has no such route, and it refused each of the kept day's few requests too"
	)
	pairs := map[string]refusedRead{}
	for _, of := range []struct {
		refusedRead
		routes []string
	}{
		{refusedRead{mixPersonKind, http.StatusNotFound, mixRefusedReads["GET /api/github/rest/"] + "; people alone send it, thousands of times a day"},
			[]string{"/api/github/rest/"}},
		{refusedRead{accesslog.KindSession, http.StatusUnauthorized, "the route acts for a person alone, and no session of a day sends it"},
			[]string{"/api/github/rest/"}},
		{refusedRead{mixAnonymousKind + " " + agentAndPerson, http.StatusBadRequest, mixRefusedReads["GET /auth/callback"]},
			[]string{"/auth/callback", "/auth/github/callback"}},
		{refusedRead{mixAnonymousKind + " " + accesslog.KindSession, http.StatusFound, "its answer is the way to the sign-in page"},
			[]string{"/auth/start"}},
		{refusedRead{accesslog.KindSession, http.StatusForbidden, "it asks for a person's sign-in in a browser, and no session of a day sends it"},
			[]string{"/api/v1/me/github-account", "/api/v2/me/github-account", "/api/v1/me/push", "/api/v2/me/push"}},
		{refusedRead{accesslog.KindSharedToken, http.StatusForbidden, "it is a person's own, and a shared token acts for no person"},
			[]string{"/api/v1/agents/{session_id}/messages", "/api/v1/credential-requests", "/api/v1/inbox", "/api/v1/me/agent-tokens", "/api/v1/me/answers",
				"/api/v1/me/replies", "/api/v1/settings/project-default-assignees"}},
		{refusedRead{agentAndPerson, http.StatusForbidden, "only an administrator reads it, and a copy names none"},
			[]string{"/api/v1/members", "/api/v2/members"}},
		{refusedRead{agentAndPerson, http.StatusForbidden, "only a service account that the server's settings name reads it"},
			[]string{"/api/v1/projects/{key}/membership", "/api/v2/projects/{key}/membership", "/api/v1/projects/{key}/privacy-state", "/api/v2/projects/{key}/privacy-state",
				"/api/v1/covered-repositories", "/api/v2/covered-repositories", "/api/v2/projects/{key}/exclusion-roster", "/api/v2/access/projects/{key}/repositories"}},
		{refusedRead{agentAndPerson, http.StatusForbidden, "only the worker of a task that the daemon launched reads it"},
			[]string{"/api/v2/projects/{key}/outside-task-grants"}},
		{refusedRead{mixPersonKind, http.StatusForbidden, "only the session itself reads it"},
			[]string{"/api/v2/agents/{session_id}/unsubscribe-requests"}},
		{refusedRead{agentAndPerson, http.StatusNotFound, "a key is received only while the server reads its body"},
			[]string{"/api/v1/request-keys/{key}/received", "/api/v2/request-keys/{key}/received"}},
		{refusedRead{"session shared-token token", http.StatusNotFound, "the seed sets no Legion daemon"},
			[]string{"/api/v1/projects/{key}/legion/board"}},
		{refusedRead{agentAndPerson, http.StatusNotFound, "the seed sets no Legion daemon"},
			[]string{"/api/v2/projects/{key}/legion/board"}},
		{refusedRead{"broker-token session shared-token user", http.StatusNotFound, "the seed sets no architecture source"},
			[]string{"/api/v1/projects/{key}/architecture"}},
		{refusedRead{agentAndPerson, http.StatusNotFound, "the seed sets no architecture source"},
			[]string{"/api/v2/projects/{key}/architecture"}},
		{refusedRead{"anonymous session shared-token", http.StatusNotFound, noSuchRoute},
			[]string{"/api/v1/delivery/measures", "/api/v1/delivery/pipeline", "/api/v2/delivery/timeline"}},
		{refusedRead{"anonymous session shared-token token", http.StatusNotFound, noSuchRoute},
			[]string{"/api/v1/delivery/timeline"}},
		{refusedRead{"session shared-token token", http.StatusBadRequest, "the document belongs to an issue, whose own route answers it; about one request a day"},
			[]string{"/api/v1/artifacts/{id}/events"}},
		{refusedRead{agentAndPerson, http.StatusBadRequest, "the document belongs to an issue, whose own route answers it; a few requests a day"},
			[]string{"/api/v2/artifacts/{id}/events", "/api/v1/artifacts/{id}/subscribers", "/api/v2/artifacts/{id}/subscribers"}},
	} {
		for _, route := range of.routes {
			for caller := range strings.FieldsSeq(of.callers) {
				pairs[http.MethodGet+" "+route+" as "+caller] = of.refusedRead
			}
		}
	}
	return pairs
}()

// openReads are the reads that the server answers to a caller without a sign-in. It asks such a caller
// of each other read to sign in.
var openReads = map[string]bool{
	"GET /api/v1": true, "GET /api/v1/schema/blocks": true, "GET /api/v2": true, "GET /api/v2/block-schema": true,
	"GET /api/v2/lens-kinds": true, "GET /api/v2/openapi": true, "GET /auth/github/complete": true,
}

// notSentReads are the reads that the replay does not send on a copy of the seed, by words of the plan's reason.
var notSentReads = map[string][]string{
	"names a file of a conversation": {
		"GET /api/v1/agents/{session_id}/artifacts/{slug}", "GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}",
	},
	documentSocketWhy: {"GET /ws/doc/{room}"},
	"builds no such query": {
		"GET /api/v1/access/person", "GET /api/v1/agents/known", "GET /api/v1/agents/{session_id}/stream/history", "GET /api/v1/ci-verification", "GET /api/v1/lenses",
		"GET /api/v1/projects/{key}/legion/observations", "GET /api/v1/projects/{key}/results", "GET /api/v1/repositories/{owner}/{repo}/snippet", "GET /api/v1/words",
		"GET /api/v2/access/person", "GET /api/v2/agents/{session_id}/stream/history", "GET /api/v2/ci-verification", "GET /api/v2/design-gate-changes",
		"GET /api/v2/issues/{key}/runs/{run}/launches/{number}", "GET /api/v2/known-sessions", "GET /api/v2/lenses", "GET /api/v2/merge-bot/groups",
		"GET /api/v2/merge-bot/journal", "GET /api/v2/merge-bot/shadow", "GET /api/v2/merge-bot/staging", "GET /api/v2/merge-bot/tree-checks",
		"GET /api/v2/merge-window/decisions", "GET /api/v2/merge-window/labels", "GET /api/v2/nodes", "GET /api/v2/projects/{key}/legion/observations",
		"GET /api/v2/repositories/{owner}/{repo}/snippet", "GET /api/v2/words", "GET /api/v2/workflow-changes",
	},
	"has no resolver": {
		"GET /api/v1/merge-window/repos/{owner}/{name}/tail", "GET /api/v2/issues/{key}/runs/{run}/report", "GET /api/v2/issues/{key}/runs/{run}/reports/{receipt}",
		"GET /api/v2/me/marks/{kind}/{id}", "GET /api/v2/source-maps/{file}",
	},
	"no workload route": {
		"GET /api/v1/settings/repo-projects", "GET unmatched",
	},
	"the copy holds no pull request": {
		"GET /api/v2/repositories/{owner}/{repo}/forward-merge",
	},
	"the copy holds none": {
		"GET /api/v1/block-links", "GET /api/v1/broadcasts/{id}", "GET /api/v1/definitions/{id}", "GET /api/v1/definitions/{id}/stream",
		"GET /api/v1/priorities/{id}/history", "GET /api/v1/search-records", "GET /api/v2/block-links", "GET /api/v2/broadcasts/{id}", "GET /api/v2/definitions/{id}",
		"GET /api/v2/definitions/{id}/stream", "GET /api/v2/going-requests/{id}/stream", "GET /api/v2/going-runs/{id}", "GET /api/v2/going-runs/{id}/events",
		"GET /api/v2/going-runs/{id}/plan", "GET /api/v2/me/invocations/{id}", "GET /api/v2/priorities/{id}/acts", "GET /api/v2/search-records",
	},
}

const documentSocketWhy = "the run's editors open this socket, and no read does"

type readAnswer struct {
	status int
	text   string
}

// answerKeeper holds the first bytes of each answer, which the replay itself does not keep, for each
// of the senders that send at the same time.
type answerKeeper struct {
	next http.Handler
	now  [4]atomic.Pointer[keptAnswer]
}

const senderHeader = "X-Read-Sender"

// namedSender writes on each request which sender it comes from.
type namedSender struct {
	next   http.RoundTripper
	sender int
}

func (s namedSender) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set(senderHeader, strconv.Itoa(s.sender))
	return s.next.RoundTrip(r)
}

// keptAnswer is the answer to one request alone: the handler of an event stream still writes to it
// after its reader has left, when the next request is on its way.
type keptAnswer struct {
	mu     sync.Mutex
	got    readAnswer
	cancel context.CancelFunc
}

type keptWriter struct {
	http.ResponseWriter
	kept *keptAnswer
}

func (w keptWriter) WriteHeader(status int) {
	w.kept.began(status, w.Header())
	w.ResponseWriter.WriteHeader(status)
}

func (w keptWriter) Write(b []byte) (int, error) {
	w.kept.began(http.StatusOK, w.Header())
	w.kept.mu.Lock()
	if room := 200 - len(w.kept.got.text); room > 0 {
		w.kept.got.text += string(b[:min(room, len(b))])
	}
	w.kept.mu.Unlock()
	return w.ResponseWriter.Write(b)
}

func (w keptWriter) Flush() { _ = http.NewResponseController(w.ResponseWriter).Flush() }

func (w keptWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (k *answerKeeper) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/ws/") {
		k.next.ServeHTTP(w, r)
		return
	}
	sender, err := strconv.Atoi(r.Header.Get(senderHeader))
	if err != nil {
		http.Error(w, "the request names no sender: "+err.Error(), http.StatusTeapot)
		return
	}
	k.next.ServeHTTP(keptWriter{w, k.now[sender].Load()}, r)
}

// began ends the request of an event stream at its status: the server holds it open until its reader leaves.
func (k *keptAnswer) began(status int, header http.Header) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if status < http.StatusOK || k.got.status != 0 {
		return
	}
	k.got.status = status
	if strings.HasPrefix(header.Get("Content-Type"), "text/event-stream") {
		k.cancel()
	}
}

func (k *answerKeeper) answerTo(sender int, send func(ctx context.Context)) readAnswer {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	kept := &keptAnswer{cancel: cancel}
	k.now[sender].Store(kept)
	send(ctx)
	kept.mu.Lock()
	defer kept.mu.Unlock()
	return kept.got
}

// sentRead is a request of the replay and the server's answer to it.
type sentRead struct {
	entry         *mixEntry
	mount, caller string
	req           mixRequest
	got           readAnswer
}

func (k *answerKeeper) sendAll(base string, reads []*sentRead, send func(ctx context.Context, a *api, req mixRequest)) {
	var next atomic.Int64
	var senders sync.WaitGroup
	for sender := range k.now {
		a := newAPI(base, mixAgentToken, 1)
		a.client.Transport, a.forms.Transport = namedSender{a.client.Transport, sender}, namedSender{a.forms.Transport, sender}
		senders.Go(func() {
			for i := next.Add(1) - 1; i < int64(len(reads)); i = next.Add(1) - 1 {
				reads[i].got = k.answerTo(sender, func(ctx context.Context) { send(ctx, a, reads[i].req) })
			}
		})
	}
	senders.Wait()
}

// everyReadMix is the kept day's mix with each other workload read that the server declares. In the
// kept day no caller has a session's own credential, and most of a later day's reads have one, so each
// read goes out from a session too, and from a caller without a sign-in.
func everyReadMix(t *testing.T, database *store.Store) string {
	t.Helper()
	doc, _, err := readMixFile(keptMixRoutesFile)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := database.Pool.Query(t.Context(), `select distinct issue_key from handoffs order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(issues) == 0 {
		t.Fatalf("the seed's issues with a handoff are %q (%v)", issues, err)
	}
	ofSeed := mixKeySpread{Hole: "key", Distinct: len(issues)}
	for _, key := range issues {
		ofSeed.Top = append(ofSeed.Top, mixKeyWeight{Key: key, Weight: 1 / float64(len(issues))})
	}
	var issuesDocument string
	if err := database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key is not null order by id limit 1`).Scan(&issuesDocument); err != nil {
		t.Fatal(err)
	}
	name := func(r *mixRoute, k mixKeySpread) {
		r.Keys = append(slices.DeleteFunc(r.Keys, func(old mixKeySpread) bool { return old.Hole == k.Hole }), k)
	}
	// The replay puts a row of the seed in the place of an id that the seed does not hold.
	someID := func(hole string) mixKeySpread {
		return mixKeySpread{Hole: hole, Top: []mixKeyWeight{{Key: "00000000-0000-4000-8000-000000000001", Weight: 1}}, Distinct: 1}
	}
	own := map[string]mixCount{accesslog.KindBrokerToken: {Requests: 1, Callers: 1}}
	// The server answers these reads for a project's document and refuses them for an issue's.
	ofIssuesDocument := func(r *mixRoute) {
		if strings.HasSuffix(r.Route, "/artifacts/{id}/events") || strings.HasSuffix(r.Route, "/artifacts/{id}/subscribers") {
			name(r, mixKeySpread{Hole: "id", Top: []mixKeyWeight{{Key: issuesDocument, Weight: 1}}, Distinct: 1})
		}
	}
	held := map[string]bool{}
	for i := range doc.Routes {
		r := &doc.Routes[i]
		mount := r.Method + " " + r.Route
		held[mount] = true
		if r.Method != http.MethodGet {
			continue
		}
		if r.CallerKinds[accesslog.KindSession] == 0 {
			r.CallerKinds[accesslog.KindSession], r.Peers.Credentials = 1, own
		}
		r.CallerKinds[mixAnonymousKind] = max(r.CallerKinds[mixAnonymousKind], 1)
		if mount == "GET /api/v1/issues/{key}" {
			name(r, ofSeed)
		}
		if redactedHole(r, "id") {
			name(r, someID("id"))
		}
		ofIssuesDocument(r)
	}
	missing := slices.DeleteFunc(serverWorkloadRoutes(http.MethodGet), func(r dispatchapi.MountedRoute) bool { return held[r.Method+" "+r.Pattern] })
	for _, r := range serverRoutesMix(missing, mixRefuseAbove).Routes {
		r.CallerKinds, r.Peers.Credentials = map[string]float64{accesslog.KindSession: 1, mixPersonKind: 1, mixAnonymousKind: 1}, own
		for _, hole := range routeHoles(r.Route) {
			if resolver, _ := holeResolver(r.Route, hole); resolver == resolveUUID {
				name(&r, someID(hole))
			}
		}
		ofIssuesDocument(&r)
		doc.Routes = append(doc.Routes, r)
	}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "mix.json")
	writeTestFile(t, path, b)
	return path
}

// readForms are the forms in which the replay sends e: one entry for each kind of caller of the mix,
// for a person also the form of the web app, and, for a search, each shape.
func readForms(e *mixEntry) []*mixEntry {
	shapes := []string{""}
	if strings.Contains(mixReadQueries[e.Method+" "+e.Route].Query, string(drawSearch)) {
		shapes = append(sortedKeys(e.source.SearchShapes), "meaning-every", "meaning-scoped", "meaning-joined", "keyword", "none")
		slices.Sort(shapes)
		shapes = slices.Compact(shapes)
	}
	var out []*mixEntry
	for _, caller := range sortedKeys(e.callerDays) {
		for _, shape := range shapes {
			form := *e
			form.rates = map[string]float64{caller: 1}
			if shape != "" {
				source := *e.source
				source.SearchShapes = map[string]float64{shape: 1}
				form.source, form.searchKeys = &source, []string{shape}
			}
			form.finish()
			form.browserDraw = 0
			out = append(out, &form)
			if mount := e.Method + " " + e.Route; caller == mixPersonKind && (mixBrowserTrees[mount] != "" || mixReadQueries[mount].Browser != "") {
				inBrowser := form
				inBrowser.browserDraw = 1
				out = append(out, &inBrowser)
			}
		}
	}
	return out
}

func serveRosterStandIn(t *testing.T, ids []string) string {
	t.Helper()
	rows := map[string]listenerwire.SessionInfo{}
	for _, id := range ids {
		rows[id] = listenerwire.SessionInfo{SessionID: id, State: "live", Title: "Session", Dir: "/work", MachineID: "machine", Host: "host",
			Capabilities: []string{}, Topics: []string{}, Roles: []string{}, LastSeen: time.Now().UnixMilli()}
	}
	write := func(w http.ResponseWriter, status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/sessions", func(w http.ResponseWriter, r *http.Request) {
		asked := ids
		if named := r.URL.Query().Get("ids"); named != "" {
			asked = strings.Split(named, ",")
		}
		out := []listenerwire.SessionInfo{}
		for _, id := range asked {
			if row, ok := rows[id]; ok {
				out = append(out, row)
			}
		}
		write(w, http.StatusOK, out)
	})
	mux.HandleFunc("GET /v1/sessions/{id}/successors", func(w http.ResponseWriter, r *http.Request) {
		write(w, http.StatusOK, listenerwire.SessionSuccessors{SessionID: r.PathValue("id"), Successors: []string{}})
	})
	mux.HandleFunc("GET /v1/registry/{id}", func(w http.ResponseWriter, r *http.Request) {
		if row, ok := rows[r.PathValue("id")]; ok {
			write(w, http.StatusOK, row)
			return
		}
		write(w, http.StatusNotFound, listenerwire.NoLiveSessionRefusal{Error: "no live session"})
	})
	mux.HandleFunc("GET /v1/interests/{$}", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusOK, []listenerwire.InterestRow{})
	})
	mux.HandleFunc("GET /v1/interests/{id}", func(w http.ResponseWriter, r *http.Request) {
		write(w, http.StatusOK, listenerwire.InterestRow{Interest: listenerwire.Interest{SessionID: r.PathValue("id"), Topics: []string{}}})
	})
	mux.HandleFunc("GET /v1/roles/{role}", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusNotFound, listenerwire.RoleRefusal{Error: "no session holds the role", Reason: roleholder.Unclaimed})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server.URL
}

type countedCalls struct {
	next  http.RoundTripper
	calls atomic.Int64
}

func (c *countedCalls) RoundTrip(r *http.Request) (*http.Response, error) {
	c.calls.Add(1)
	return c.next.RoundTrip(r)
}

// signedInPeople gives each person the principal that a sign-in records, as a copy's Dispatch has it.
type signedInPeople struct{ dispatchidentity.Identity }

func (signedInPeople) Principal(_ *http.Request, email string) (auth.Principal, bool, error) {
	return auth.Principal{Issuer: "https://accounts.example.com", Subject: email}, true, nil
}

// serveTheCopysDispatch is the whole server beside the stand-ins that a copy's Dispatch has.
func serveTheCopysDispatch(t *testing.T, database *store.Store, s *mixSetup, minted string, set func(*dispatchroutes.AppContextOptions)) (keeper *answerKeeper, base string) {
	t.Helper()
	server := httptest.NewUnstartedServer(nil)
	base = "http://" + server.Listener.Addr().String()

	issuer := oidctest.New(t)
	const signInClient, signInSecret = "read-test", "read-test-secret"
	issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), signInClient, signInSecret, base+"/auth/callback")
	fake, err := githubfake.New(githubfake.Options{Repositories: []string{"example/loadtest"}, Latency: githubfake.LatencyNone})
	if err != nil {
		t.Fatal(err)
	}
	github := httptest.NewServer(fake)
	t.Cleanup(github.Close)
	_, pemText := githubtest.Key(t)
	tokens, err := auth.ParseSharedAgentTokens(mixAgentToken)
	if err != nil {
		t.Fatal(err)
	}
	broker, account := serveMintedBroker(t, minted)
	roster := serveRosterStandIn(t, s.registeredIDs(s.sessionIDs()))
	keeper = &answerKeeper{next: newWholeTestServer(t, database, func(o *dispatchroutes.AppContextOptions) {
		o.AgentTokens = tokens
		o.EnvoyURL = roster
		o.Identity = signedInPeople{o.Identity}
		o.App, o.GitHubAPIBase = &auth.AppConfig{ID: 4242, ClientID: "Iv1.reads", PEM: pemText}, github.URL
		o.BrokerTokens = mintedVerifier(t, database, broker, account, base)
		o.AgentSecretsURL, o.AgentSecretsTokenFile = broker, account
		o.SignIn = oidc.NewCodeFlow(issuer.URL(), signInClient, signInSecret, "example.com", oidc.WithWaitArm(testwait.BoundArm(t)))
		o.SignInRule = dispatchidentity.DomainRule{Domain: "example.com"}
		set(o)
	})}
	server.Config.Handler = keeper
	server.Start()
	t.Cleanup(server.Close)
	return keeper, base
}

func checkReadsNotSent(t *testing.T, s *mixSetup) map[string]bool {
	t.Helper()
	whys := map[string]string{}
	for _, out := range s.leftOut {
		whys[out.Name] = out.Why
	}
	for _, socket := range s.sockets {
		whys[mixEntryName(socket.Method, socket.Route, "")] = documentSocketWhy
	}
	named := map[string]string{}
	for why, names := range notSentReads {
		for _, name := range names {
			named[name] = why
		}
	}
	notSent := map[string]bool{}
	for _, name := range sortedKeys(whys) {
		if !strings.HasPrefix(name, http.MethodGet+" ") {
			continue
		}
		notSent[name] = true
		if want, ok := named[name]; !ok || !strings.Contains(whys[name], want) {
			t.Errorf("the replay does not send %s, since %s; the test names the reason %q", name, whys[name], want)
		}
	}
	for _, name := range sortedKeys(named) {
		if !notSent[name] {
			t.Errorf("the test names %s as a read that the replay does not send, and the replay sends it", name)
		}
	}
	return notSent
}

func checkOneLiveSession(t *testing.T, s *mixSetup, base string) {
	t.Helper()
	url, err := liveSocketURL(base)
	if err != nil {
		t.Fatal(err)
	}
	st := &step{cfg: runConfig{rngSeed: 7, live: 1, warmup: time.Millisecond, duration: time.Minute}, lg: newLogger("test", io.Discard), ids: s.sessionIDs()}
	st.openWindow(time.Now())
	ctx, cancel := context.WithCancel(context.Background())
	d := st.startDashboard(ctx, url, nil)
	defer func() {
		cancel()
		d.wait()
	}()
	subscribed := func(sockets int) {
		testwait.Until(t, fmt.Sprintf("the live session's socket %d to be subscribed", sockets), func() (string, bool) {
			lives := d.sockets.lives()
			return fmt.Sprintf("%+v", lives), len(lives) == sockets && lives[sockets-1].subscribed != 0
		})
	}
	subscribed(1)
	dialed := make(chan string, 1)
	d.sockets.replace(ctx, &d.done, func() {}, func(_, _ int64, status int, err error) { dialed <- fmt.Sprintf("%d %v", status, err) }, func(int) {})
	if got, want := testwait.Receive(t, "the answer to the live session's second socket", dialed), fmt.Sprintf("%d <nil>", http.StatusSwitchingProtocols); got != want {
		t.Errorf("GET %s was answered %s, want %s", accesslog.LiveSocketRoute, got, want)
	}
	subscribed(2)
}

// A plan proves only that a read has a value for each of its holes; whether the server takes the
// value is seen by sending it. So each read goes to the server as a run sends it: by the replay's own
// drawer and sender, for each kind of caller that the kept day had, for a session under its own
// credential, for a caller without a sign-in, and for each shape of a search.
func TestTheServerAnswersEveryReadThatTheReplaySends(t *testing.T) {
	t.Parallel()
	database, _, rec := seedAsTheFlowDoes(t)
	s, minted, err := prepareMixDay(t, database, rec, everyReadMix(t, database))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.edits.close)
	notSent := checkReadsNotSent(t, s)
	const embedKey = "read-test-key"
	endpoint, embedClient, _ := serveStubEmbed(t, stubEmbedOptions{key: embedKey})
	embeds := &countedCalls{next: embedClient.Transport}
	embedClient.Transport = embeds
	keeper, base := serveTheCopysDispatch(t, database, s, minted, func(o *dispatchroutes.AppContextOptions) {
		o.Embedder = azureClientFor(t, endpoint, embedKey, embedClient)
		o.MeaningVectorArms = true
	})
	{
		pairs, err := database.Pool.Query(t.Context(), `select t.artifact_id::text, t.block_id, exists (select 1 from document_blocks b where b.artifact_id = t.artifact_id and b.block_id = t.block_id),
			(select count(*) from artifact_versions v where v.artifact_id = t.artifact_id) from (select distinct artifact_id, block_id from document_block_texts) t`)
		if err != nil {
			t.Fatal(err)
		}
		type probed struct {
			id, block string
			stands    bool
			versions  int
		}
		all, err := pgx.CollectRows(pairs, func(row pgx.CollectableRow) (probed, error) {
			var p probed
			err := row.Scan(&p.id, &p.block, &p.stands, &p.versions)
			return p, err
		})
		if err != nil {
			t.Fatal(err)
		}
		direct := httptest.NewServer(keeper.next)
		t.Cleanup(direct.Close)
		client, answers := newAPI(direct.URL, mixAgentToken, 4), map[string]int{}
		for _, p := range all {
			res := client.callRetry(t.Context(), "GET", "/api/v1/artifacts/"+p.id+"/blocks/"+p.block, who{}, nil)
			answers[fmt.Sprintf("stands=%t versions>1=%t status=%d", p.stands, p.versions > 1, res.status)]++
		}
		t.Fatalf("PROBE of %d blocks in document_block_texts: %v", len(all), answers)
	}
	const draws = 2
	var reads []*sentRead
	for _, e := range s.entries {
		if e.Method != http.MethodGet {
			continue
		}
		for i, form := range readForms(e) {
			one := *s
			one.entries = []*mixEntry{form}
			d := newMixDrawer(&one, one.sessionIDs(), 7159, nil)
			r := rand.New(rand.NewPCG(7159, uint64(i)))
			for range draws {
				req, held := d.draw(r)
				if !held {
					t.Errorf("%s: the replay drew no request for a caller of the kind %s", e.Name, form.kinds[0])
					break
				}
				reads = append(reads, &sentRead{entry: e, mount: e.Method + " " + e.Route, caller: form.kinds[0], req: req})
			}
		}
	}
	mr := newMixRun(s, newLogger("test", io.Discard))
	recs := newCollector[reqRec](1 << 12)
	began := time.Now()
	keeper.sendAll(base, reads, func(ctx context.Context, a *api, req mixRequest) { mr.send(ctx, a, req, true, recs) })

	sent, refused := map[string]int{}, map[string]bool{}
	searches, unnamedSearches := 0, 0
	for _, read := range reads {
		mount, caller, got := read.mount, read.caller, read.got
		sent[mount]++
		success := got.status/100 == 2 || got.status == http.StatusNotModified
		switch {
		case read.entry.Family == familySearch && strings.Contains(read.req.path, "?q=") && success:
			searches++
		case read.entry.Family == familySearch && caller == mixAnonymousKind:
			unnamedSearches++
		}
		pair := mount + " as " + caller
		switch right, listed := refusedPairs[pair]; {
		case listed && got.status == right.status:
			refused[pair] = true
		case !listed && success && (caller != mixAnonymousKind || openReads[mount]):
		case !listed && caller == mixAnonymousKind && !openReads[mount] && got.status == http.StatusUnauthorized:
		default:
			t.Errorf("%s: %s was answered %d: %.160q", pair, read.req.path, got.status, got.text)
		}
	}
	for _, route := range serverWorkloadRoutes(http.MethodGet) {
		mount := route.Method + " " + route.Pattern
		if sent[mount] == 0 && !notSent[mount] && route.Pattern != accesslog.LiveSocketRoute {
			t.Errorf("the test neither sent %s nor names it as a read that the replay does not send", mount)
		}
	}
	for _, mount := range sortedKeys(openReads) {
		if sent[mount] == 0 {
			t.Errorf("the test names %s as a read without a sign-in, and the replay does not send it", mount)
		}
	}
	for _, pair := range sortedKeys(refusedPairs) {
		if !refused[pair] {
			t.Errorf("the test names the refusal of %s (%s), and the server refused no such request", pair, refusedPairs[pair].why)
		}
	}
	checkOneLiveSession(t, s, base)
	t.Logf("%d requests of %d reads in %s; %d searches ran, with %d calls of the embedder, and %d searches went out with no identity",
		len(recs.snapshot()), len(sent), time.Since(began).Round(time.Millisecond), searches, embeds.calls.Load(), unnamedSearches)

	if embeds.calls.Load() == 0 {
		t.Fatalf("UNKNOWN: %d searches made no call of the embedder", searches)
	}
	// Two words of a title can both be stop words. The server records such a search as one with no
	// words, whichever shape the replay drew, so no shape has a count of its own here.
	shapes := map[string]int{}
	testwait.Until(t, "each search to be recorded", func() (string, bool) {
		rows, err := database.Pool.Query(t.Context(), `select shape || coalesce(' after ' || fallback_reason, ''), count(*) from search_records where searched_at >= $1 group by 1`, began)
		if err != nil {
			t.Fatal(err)
		}
		clear(shapes)
		recorded := 0
		var shape string
		var n int
		if _, err := pgx.ForEachRow(rows, []any{&shape, &n}, func() error {
			shapes[shape] = n
			recorded += n
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%d of %d: %v", recorded, searches, shapes), recorded == searches
	})
	if want := []string{"keyword", "meaning-every+vectors", "meaning-scoped+vectors", "none"}; !slices.Equal(sortedKeys(shapes), want) {
		t.Errorf("the server recorded the searches as %v, want each of the shapes %q and no other", shapes, want)
	}
}
