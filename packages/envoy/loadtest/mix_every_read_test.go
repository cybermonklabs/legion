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

type rightAnswer struct {
	status int
	why    string
}

// rightRefusals are the reads that the server rightly answers with no success on a copy of the seed.
var rightRefusals = map[string]rightAnswer{
	"GET /api/github/rest/": {http.StatusNotFound, mixRefusedReads["GET /api/github/rest/"]},
	"GET /auth/callback":    {http.StatusBadRequest, mixRefusedReads["GET /auth/callback"]},
	"GET /auth/start":       {http.StatusFound, "its answer is the way to the sign-in page"},
}

// notSentReads are the reads that the replay does not send on a copy of the seed, each with words of
// the plan's reason.
var notSentReads = map[string]string{
	"GET /ws/doc/{room}": documentSocketWhy,
}

const documentSocketWhy = "the run's editors open this socket, and no read does"

type readAnswer struct {
	status int
	text   string
}

// answerKeeper holds the first bytes of the last answer, which the replay itself does not keep.
type answerKeeper struct {
	next   http.Handler
	mu     sync.Mutex
	last   readAnswer
	cancel context.CancelFunc
}

type keptWriter struct {
	http.ResponseWriter
	keeper *answerKeeper
}

func (w keptWriter) WriteHeader(status int) {
	w.keeper.began(status, w.Header())
	w.ResponseWriter.WriteHeader(status)
}

func (w keptWriter) Write(b []byte) (int, error) {
	w.keeper.began(http.StatusOK, w.Header())
	w.keeper.mu.Lock()
	if room := 200 - len(w.keeper.last.text); room > 0 {
		w.keeper.last.text += string(b[:min(room, len(b))])
	}
	w.keeper.mu.Unlock()
	return w.ResponseWriter.Write(b)
}

func (w keptWriter) Flush() { _ = http.NewResponseController(w.ResponseWriter).Flush() }

func (w keptWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (k *answerKeeper) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/ws/") {
		k.next.ServeHTTP(w, r)
		return
	}
	k.next.ServeHTTP(keptWriter{w, k}, r)
}

// began ends the request of an event stream at its status: the server holds it open until its reader leaves.
func (k *answerKeeper) began(status int, header http.Header) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if status < http.StatusOK || k.last.status != 0 {
		return
	}
	k.last.status = status
	if k.cancel != nil && strings.HasPrefix(header.Get("Content-Type"), "text/event-stream") {
		k.cancel()
	}
}

func (k *answerKeeper) answerTo(send func(ctx context.Context)) readAnswer {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	k.mu.Lock()
	k.last, k.cancel = readAnswer{}, cancel
	k.mu.Unlock()
	send(ctx)
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.last
}

// everyReadMix is the kept day's mix with each other workload read that the server declares.
func everyReadMix(t *testing.T) (path string, added map[string]bool) {
	t.Helper()
	doc, _, err := readMixFile(keptMixRoutesFile)
	if err != nil {
		t.Fatal(err)
	}
	held := map[string]bool{}
	for _, r := range doc.Routes {
		held[r.Method+" "+r.Route] = true
	}
	missing := serverWorkloadRoutes(http.MethodGet)
	missing = slices.DeleteFunc(missing, func(r dispatchapi.MountedRoute) bool { return held[r.Method+" "+r.Pattern] })
	added = map[string]bool{}
	for _, r := range serverRoutesMix(missing, mixRefuseAbove).Routes {
		r.CallerKinds = map[string]float64{accesslog.KindSession: 1, mixPersonKind: 1}
		doc.Routes = append(doc.Routes, r)
		added[r.Method+" "+r.Route] = true
	}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(t.TempDir(), "mix.json")
	writeTestFile(t, path, b)
	return path, added
}

// readForms are the forms in which the replay sends e: one entry for each kind of caller of the day
// and, for a search, each shape.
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
			out = append(out, &form)
		}
	}
	return out
}

// asksForMeaning says whether a search with this query runs the meaning statement: one that asks for
// keywords alone does not, nor does one whose words are all stop words.
func asksForMeaning(req mixRequest) bool {
	return req.entry.Family == familySearch && strings.Contains(req.path, "?q=") &&
		!strings.Contains(req.path, "keywords_only=true") && !strings.Contains(req.path, "?q=the+of+and")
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
	notSent := map[string]bool{}
	for _, name := range sortedKeys(whys) {
		if !strings.HasPrefix(name, http.MethodGet+" ") {
			continue
		}
		notSent[name] = true
		if want, named := notSentReads[name]; !named || !strings.Contains(whys[name], want) {
			t.Errorf("the replay does not send %s, since %s; the test names the reason %q", name, whys[name], want)
		}
	}
	for _, name := range sortedKeys(notSentReads) {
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
// drawer and sender, for each kind of caller that the kept day had and each shape of a search.
func TestTheServerAnswersEveryReadThatTheReplaySends(t *testing.T) {
	t.Parallel()
	database, _, rec := seedAsTheFlowDoes(t)
	mixPath, added := everyReadMix(t)
	s, minted, err := prepareMixDay(t, database, rec, mixPath)
	if err != nil {
		t.Fatal(err)
	}
	notSent := checkReadsNotSent(t, s)
	const embedKey = "read-test-key"
	endpoint, embedClient, _ := serveStubEmbed(t, stubEmbedOptions{key: embedKey})
	embeds := &countedCalls{next: embedClient.Transport}
	embedClient.Transport = embeds
	keeper, base := serveTheCopysDispatch(t, database, s, minted, func(o *dispatchroutes.AppContextOptions) {
		o.Embedder = azureClientFor(t, endpoint, embedKey, embedClient)
		o.MeaningVectorArms = true
	})
	mr := newMixRun(s, newLogger("test", io.Discard))
	a := newAPI(base, mixAgentToken, 4)

	const draws = 2
	began := time.Now()
	recs := newCollector[reqRec](1 << 12)
	sent, answered, refusedAs := map[string]int{}, map[string]bool{}, map[string][]string{}
	meaningSearches := 0
	for _, e := range s.entries {
		if e.Method != http.MethodGet {
			continue
		}
		mount := e.Method + " " + e.Route
		for i, form := range readForms(e) {
			one := *s
			one.entries = []*mixEntry{form}
			d := newMixDrawer(&one, one.sessionIDs(), 7159, nil)
			r := rand.New(rand.NewPCG(7159, uint64(i)))
			caller := form.kinds[0]
			for range draws {
				req, held := d.draw(r)
				if !held {
					t.Errorf("%s: the replay drew no request for a caller of the kind %s", e.Name, caller)
					break
				}
				got := keeper.answerTo(func(ctx context.Context) { mr.send(ctx, a, req, true, recs) })
				sent[mount]++
				if asksForMeaning(req) {
					meaningSearches++
				}
				right, refused := rightRefusals[mount]
				switch {
				case refused && got.status == right.status:
				case !refused && (got.status/100 == 2 || got.status == http.StatusNotModified):
					answered[mount] = true
				case caller == mixAnonymousKind && got.status == http.StatusUnauthorized:
				case added[mount]:
					refusedAs[mount] = append(refusedAs[mount], fmt.Sprintf("%s as %s: %d %.160q", req.path, caller, got.status, got.text))
				default:
					t.Errorf("%s: %s as %s was answered %d: %.160q", mount, req.path, caller, got.status, got.text)
				}
			}
		}
	}
	// The kept day does not have an added read, so it does not say who sends it: one of the two callers is enough.
	for _, mount := range sortedKeys(refusedAs) {
		if answered[mount] {
			t.Logf("%s is answered to one of the callers alone: %s", mount, refusedAs[mount][0])
			continue
		}
		t.Errorf("%s was answered to no caller: %s", mount, strings.Join(refusedAs[mount], "; "))
	}
	for _, route := range serverWorkloadRoutes(http.MethodGet) {
		mount := route.Method + " " + route.Pattern
		if sent[mount] == 0 && !notSent[mount] && route.Pattern != accesslog.LiveSocketRoute {
			t.Errorf("the test neither sent %s nor names it as a read that the replay does not send", mount)
		}
	}
	for _, mount := range sortedKeys(rightRefusals) {
		if sent[mount] == 0 {
			t.Errorf("the test names the right answer of %s, and the replay does not send it", mount)
		}
	}
	checkOneLiveSession(t, s, base)
	t.Logf("%d requests of %d reads in %s, %d of them searches by meaning with %d calls of the embedder",
		len(recs.snapshot()), len(sent), time.Since(began).Round(time.Millisecond), meaningSearches, embeds.calls.Load())

	if meaningSearches == 0 || embeds.calls.Load() == 0 {
		t.Fatalf("UNKNOWN: %d searches by meaning made %d calls of the embedder", meaningSearches, embeds.calls.Load())
	}
	testwait.Until(t, "each search by meaning to be recorded as one", func() (string, bool) {
		rows, err := database.Pool.Query(t.Context(), `select shape || coalesce(' after ' || fallback_reason, ''), count(*) from search_records where searched_at >= $1 group by 1`, began)
		if err != nil {
			t.Fatal(err)
		}
		shapes, meaning := map[string]int{}, 0
		var shape string
		var n int
		if _, err := pgx.ForEachRow(rows, []any{&shape, &n}, func() error {
			shapes[shape] = n
			if strings.HasPrefix(shape, "meaning-") {
				meaning += n
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%d of %d: %v", meaning, meaningSearches, shapes), meaning == meaningSearches
	})
}
