package main

import (
	"context"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	treesRoute = "/api/v1/issues/{key}/events"
	treesPath  = "/api/v1/issues/TR-1/events"
)

type treesRead struct {
	path, query              string
	trees, asks, ifNoneMatch string
	status                   int
}

type treesWire struct {
	handler http.Handler
	path    string
	mu      sync.Mutex
	reads   []treesRead
}

func (w *treesWire) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, w.path) {
		w.mu.Lock()
		w.reads = append(w.reads, treesRead{path: r.URL.Path, query: r.URL.RawQuery, trees: r.Header.Get(dispatchTreesHeader),
			asks: r.Header.Get(contracts.DispatchAsksHeader), ifNoneMatch: r.Header.Get("If-None-Match")})
		w.mu.Unlock()
	}
	w.handler.ServeHTTP(rw, r)
}

func (w *treesWire) first(t *testing.T, what string) treesRead {
	t.Helper()
	return testwait.Until(t, what, func() (treesRead, bool) {
		w.mu.Lock()
		defer w.mu.Unlock()
		if len(w.reads) == 0 {
			return treesRead{}, false
		}
		return w.reads[0], true
	})
}

func (w *treesWire) send(t *testing.T, mr *mixRun, a *api, req mixRequest) treesRead {
	t.Helper()
	w.mu.Lock()
	before := len(w.reads)
	w.mu.Unlock()
	recs := newCollector[reqRec](1)
	mr.send(context.Background(), a, req, true, &requestLoad{recs: recs})
	answered := recs.snapshot()
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(answered) != 1 || len(w.reads) != before+1 {
		t.Fatalf("%s as %s: the replay recorded %d answers and the server saw %d reads of it, want 1 of each", req.path, req.caller, len(answered), len(w.reads)-before)
	}
	read := w.reads[before]
	read.status = answered[0].status
	return read
}

// TestTheReplaySendsDispatchTreesOnItsBrowserShare: on a server built at the head, the replay
// sends Dispatch-Trees: 1, as the web app does, on a drawn person's or anonymous caller's read
// with the share p of those callers' requests a browser sent, and on no session's read. Of 300
// draws of an issue's event list whose 400 people's requests hold 200 a browser sent, the header
// is on the people's reads within four standard deviations of p = 0.5 and on none of the sessions',
// and the record keeps the captured browser share and the share sent with the header. Only those
// reads build display trees: from no stored tree of the comments the list returns, text_trees holds
// none after every read drawn without the header, and holds each once the reads drawn with it are
// sent. Each comment holds a nonce, since the process keeps each tree it builds and a read of a kept
// tree stores none. A reader keeps a validator for each form apart, so its read without the header
// after one with it sends no If-None-Match, and each form's next read sends its own and is answered
// 304. The control is a send that drops the header (api.go's send deleting Dispatch-Trees where
// sendOptions.trees sets it): the people's reads carry it on none, and text_trees never gains the
// comments' trees.
func TestTheReplaySendsDispatchTreesOnItsBrowserShare(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	wire := &treesWire{handler: newEditTestServer(t, database, 0), path: treesPath}
	server := httptest.NewServer(wire)
	t.Cleanup(server.Close)
	c := targetCopy{handler: wire.handler, server: server, database: database, url: isolatedTestDatabaseURL(t, ctx, database)}
	nonce := rand.Uint64()
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/projects", "alice", map[string]any{"key": "TR", "name": "Trees"})
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues", "alice", map[string]any{"project": "TR", "title": "Draw the trees", "spec": "# Spec\n\nThe reader draws each tree.\n"})
	for _, which := range []string{"first", "second"} {
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/TR-1/comments", "alice",
			map[string]any{"body": fmt.Sprintf("The %s comment a browser reads, number %d.", which, nonce)})
	}
	var bodies []string
	if err := database.Pool.QueryRow(ctx, `select coalesce(array_agg(payload->>'body' order by id), '{}') from events where issue_key = 'TR-1' and type = $1`,
		evCommentCreated).Scan(&bodies); err != nil {
		t.Fatalf("read the comments' events: %v", err)
	}
	if len(bodies) != 2 {
		t.Fatalf("TR-1's events hold %d comment bodies, want 2: %q", len(bodies), bodies)
	}
	sums := make([][]byte, len(bodies))
	for i, body := range bodies {
		sum := pmdoc.TextSum(body)
		sums[i] = sum[:]
	}
	held := func() int {
		t.Helper()
		var n int
		if err := database.Pool.QueryRow(ctx, `select count(distinct sum)::int from text_trees where sum = any($1::bytea[])`, sums).Scan(&n); err != nil {
			t.Fatalf("read text_trees: %v", err)
		}
		return n
	}
	testwait.Until(t, "text_trees to hold the trees the comments' writes store", func() (int, bool) {
		n := held()
		return n, n == len(sums)
	})
	if _, err := database.Pool.Exec(ctx, `delete from text_trees where sum = any($1::bytea[])`, sums); err != nil {
		t.Fatalf("delete the comments' trees: %v", err)
	}
	if n := held(); n != 0 {
		t.Fatalf("text_trees holds the trees of %d comments after their delete, want none", n)
	}

	const p = 0.5
	route := targetRoute(http.MethodGet+" "+treesRoute, mixPersonKind, map[string]float64{"2xx": 1000})
	route.Kind = kindRead
	route.CallerKinds = map[string]float64{mixPersonKind: 300, mixAnonymousKind: 100, accesslog.KindSession: 600}
	route.UserAgents = []mixAgent{{Product: "Chrome", Version: "155", Requests: 150, Callers: 3}, {Product: "browser", Requests: 50, Callers: 1},
		{Product: "envoy-client", Version: "21.41.1", Requests: 800, Callers: 40}}
	route.Peers.CallerKinds = map[string]mixCount{mixPersonKind: {Requests: 300, Callers: 3}}
	route.Keys = []mixKeySpread{{Hole: "key", Distinct: 1, Top: []mixKeyWeight{{Key: "TR-1", Weight: 1}}}}
	mr, d := c.drawerOn(t, mixDocument{Schema: mixSchema, Routes: []mixRoute{route}}, copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "TR", Issues: 1}}})
	if got := d.s.entries[0].browserDraw; got != p {
		t.Fatalf("the entry draws %g of its people's reads as a browser's, want %g: a browser sent 200 of the 400 requests of its people", got, p)
	}
	r := rand.New(rand.NewPCG(7159, 1))
	var plain, headed []mixRequest
	for range 300 {
		req, ok := d.draw(r)
		if !ok {
			t.Fatalf("the replay drew no read of %s", treesRoute)
		}
		if req.trees {
			headed = append(headed, req)
		} else {
			plain = append(plain, req)
		}
	}
	a := newAPI(server.URL, mixAgentToken, 1)
	var people, peopleTrees, sessions, sessionTrees, plainRead int
	sendAll := func(reqs []mixRequest) {
		for _, req := range reqs {
			read := wire.send(t, mr, a, req)
			switch req.caller {
			case mixPersonKind, mixAnonymousKind:
				people++
				if read.trees == "1" {
					peopleTrees++
				}
			default:
				sessions++
				if read.trees != "" {
					sessionTrees++
				}
			}
			if !req.trees && read.status == http.StatusOK {
				plainRead++
			}
		}
	}

	sendAll(plain)
	if plainRead == 0 {
		t.Fatalf("none of the %d reads drawn without Dispatch-Trees was answered 200", len(plain))
	}
	if n := held(); n != 0 {
		t.Errorf("after %d reads drawn without Dispatch-Trees, %d of them answered 200, text_trees holds the trees of %d of the %d comments they read, want none",
			len(plain), plainRead, n, len(sums))
	}
	sendAll(headed)
	if people < 50 || sessions < 50 {
		t.Fatalf("300 draws gave %d person and anonymous reads and %d session reads, want at least 50 of each", people, sessions)
	}
	want, spread := float64(people)*p, 4*math.Sqrt(float64(people)*p*(1-p))
	if math.Abs(float64(peopleTrees)-want) > spread {
		t.Errorf("Dispatch-Trees was on %d of %d person and anonymous reads, want %.1f ± %.1f (p = %g)", peopleTrees, people, want, spread, p)
	}
	if sessionTrees != 0 {
		t.Errorf("Dispatch-Trees was on %d of %d session reads, want none", sessionTrees, sessions)
	}
	rec := mr.record(nil, nil, nil, mixSocketCounts{})
	if len(rec.Entries) != 1 {
		t.Fatalf("the record holds %d entries, want 1", len(rec.Entries))
	}
	if e := rec.Entries[0]; e.Sent != 300 || e.MixBrowserShare != 0.2 || e.TreesShare != float64(len(headed))/300 {
		t.Errorf("the record's entry reads %d sent, browser share %g and trees share %g, want 300 sent, 0.2 and %d of 300", e.Sent, e.MixBrowserShare, e.TreesShare, len(headed))
	}
	testwait.Until(t, "text_trees to hold the trees of the comments the reads drawn with Dispatch-Trees read", func() (int, bool) {
		n := held()
		return n, n == len(sums)
	})

	at := slices.IndexFunc(plain, func(req mixRequest) bool { return req.caller == mixPersonKind })
	if at < 0 {
		t.Fatal("no person's read was drawn without Dispatch-Trees")
	}
	fresh := newMixRun(d.s, newLogger("test", io.Discard))
	var validators []string
	var statuses []int
	for _, trees := range []bool{true, false, true, false} {
		req := plain[at]
		req.browser, req.trees = trees, trees
		read := wire.send(t, fresh, a, req)
		validators, statuses = append(validators, read.ifNoneMatch), append(statuses, read.status)
	}
	if validators[1] != "" {
		t.Errorf("%s's read without Dispatch-Trees after one with it sent If-None-Match %s, the other form's validator; want none", plain[at].reader, validators[1])
	}
	if validators[0] != "" || validators[2] == "" || validators[3] == "" || validators[2] == validators[3] ||
		!slices.Equal(statuses, []int{http.StatusOK, http.StatusOK, http.StatusNotModified, http.StatusNotModified}) {
		t.Errorf("%s's reads with the header, without, with and without sent If-None-Match %q, answered %v; want none, none, the first's and the second's, answered 200, 200, 304, 304",
			plain[at].reader, validators, statuses)
	}
}

func changedDrawer(t *testing.T, url string, doc mixDocument, rec copyRecord, changes ...string) (*mixRun, *mixDrawer) {
	t.Helper()
	o := mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 7, changes: changes}
	s, err := planMixSetup(o, doc, "", rec, "", dryMixPools(16))
	if err != nil {
		t.Fatal(err)
	}
	pools, err := loadMixPools(context.Background(), url, s)
	if err != nil {
		t.Fatal(err)
	}
	if s, err = planMixSetup(o, doc, "", rec, "", pools); err != nil {
		t.Fatal(err)
	}
	return newMixRun(s, newLogger("test", io.Discard)), newMixDrawer(s, []string{traceSession}, 7159, nil)
}

// TestTheReplaySendsDispatchAsksOnABrowsersPlainTextRead: on a server built at the head, the
// replay sends Dispatch-Asks: 1, as the web app's plain document-text reads do, on a read of a text
// route it draws as a browser's, and not on the ?blocks=true form, which the
// web app reads without it. Of 200 draws of a spec's GET /api/v1/artifacts/{id}/text, half of them
// the ?blocks=true form a -mix-change adds, whose people's requests are half a browser's, the
// header is on every person's or anonymous caller's plain-form read drawn as a browser's and
// on none of the rest: the plain-form reads drawn otherwise, the ?blocks=true reads either way,
// and the sessions' reads. The text routes answer no ETag at the head, so a person's
// plain-form reads with and without the header are answered 200 with none and the replay, which
// learns no validator, sends no If-None-Match on either form. The control is a send that drops the
// header (api.go's send deleting Dispatch-Asks where sendOptions.asks sets it): the plain-form
// reads drawn as a browser's carry it on none.
func TestTheReplaySendsDispatchAsksOnABrowsersPlainTextRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	handler := newEditTestServer(t, database, 0)
	editTestOK(t, handler, http.MethodPost, "/api/v1/projects", "alice", map[string]any{"key": "TA", "name": "Text asks"})
	editTestOK(t, handler, http.MethodPost, "/api/v1/issues", "alice", map[string]any{"project": "TA", "title": "Read the text", "spec": "# Spec\n\nThe reader reads the text.\n"})
	var spec string
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = 'TA-1' and is_primary`).Scan(&spec); err != nil {
		t.Fatalf("read TA-1's spec: %v", err)
	}
	const textRoute = "/api/v1/artifacts/{id}/text"
	wire := &treesWire{handler: handler, path: "/api/v1/artifacts/" + spec + "/text"}
	server := httptest.NewServer(wire)
	t.Cleanup(server.Close)
	route := targetRoute(http.MethodGet+" "+textRoute, mixPersonKind, map[string]float64{"2xx": 1000})
	route.Kind = kindRead
	route.CallerKinds = map[string]float64{mixPersonKind: 300, mixAnonymousKind: 100, accesslog.KindSession: 600}
	route.UserAgents = []mixAgent{{Product: "Chrome", Version: "155", Requests: 200, Callers: 3}, {Product: "envoy-client", Version: "21.41.1", Requests: 800, Callers: 40}}
	route.Peers.CallerKinds = map[string]mixCount{mixPersonKind: {Requests: 300, Callers: 3}}
	route.Keys = []mixKeySpread{{Hole: "id", Distinct: 1, Top: []mixKeyWeight{{Key: spec, Weight: 1}}}}
	mr, d := changedDrawer(t, isolatedTestDatabaseURL(t, ctx, database), mixDocument{Schema: mixSchema, Routes: []mixRoute{route}},
		copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "TA", Issues: 1}}},
		"add GET "+textRoute+"?blocks=true like GET "+textRoute+" share=1")
	if len(d.s.entries) != 2 {
		t.Fatalf("the mix plans %d entries, want the text route and its ?blocks=true form (left out: %+v)", len(d.s.entries), d.s.leftOut)
	}
	type asksCount struct{ reads, asks int }
	classes := []struct {
		name string
		all  bool
	}{
		{"people's plain-form reads drawn as a browser's", true},
		{"people's plain-form reads drawn otherwise", false},
		{"people's ?blocks=true reads drawn as a browser's", false},
		{"people's ?blocks=true reads drawn otherwise", false},
		{"sessions' reads", false},
	}
	classOf := func(req mixRequest) int {
		if req.caller != mixPersonKind && req.caller != mixAnonymousKind {
			return 4
		}
		at := 0
		if req.entry.Query != "" {
			at = 2
		}
		if !req.browser {
			at++
		}
		return at
	}
	counts := make([]asksCount, len(classes))
	a := newAPI(server.URL, mixAgentToken, 1)
	r := rand.New(rand.NewPCG(7159, 2))
	var person *mixRequest
	for range 200 {
		req, ok := d.draw(r)
		if !ok {
			t.Fatalf("the replay drew no read of %s", textRoute)
		}
		read := wire.send(t, mr, a, req)
		at := classOf(req)
		counts[at].reads++
		if read.asks != "" {
			counts[at].asks++
		}
		if person == nil && req.caller == mixPersonKind && req.entry.Query == "" {
			person = &req
		}
	}
	for at, class := range classes {
		switch c := counts[at]; {
		case c.reads == 0:
			t.Errorf("200 draws gave no %s", class.name)
		case class.all && c.asks != c.reads:
			t.Errorf("Dispatch-Asks was on %d of %d %s, want all", c.asks, c.reads, class.name)
		case !class.all && c.asks != 0:
			t.Errorf("Dispatch-Asks was on %d of %d %s, want none", c.asks, c.reads, class.name)
		}
	}

	if person == nil {
		t.Fatal("no person's plain-form read was drawn")
	}
	for _, form := range []bool{true, false} {
		if res := a.send(ctx, http.MethodGet, person.path, person.who, "", nil, "", sendOptions{trees: form, asks: form}); res.status != http.StatusOK || res.etag != "" {
			t.Errorf("%s's plain-form read with Dispatch-Asks %t was answered %d with ETag %q, want 200 with none", person.reader, form, res.status, res.etag)
		}
	}
	fresh := newMixRun(d.s, newLogger("test", io.Discard))
	var validators []string
	var statuses []int
	for _, form := range []bool{true, false, true, false} {
		req := *person
		req.browser, req.trees, req.asks = form, form, form
		read := wire.send(t, fresh, a, req)
		validators, statuses = append(validators, read.ifNoneMatch), append(statuses, read.status)
	}
	if !slices.Equal(validators, []string{"", "", "", ""}) || !slices.Equal(statuses, []int{http.StatusOK, http.StatusOK, http.StatusOK, http.StatusOK}) {
		t.Errorf("%s's plain-form reads with the header, without, with and without sent If-None-Match %q, answered %v; want none on each, answered 200",
			person.reader, validators, statuses)
	}
}

type treesClass struct {
	name, want       string
	queries, headers []string
	statuses         []int
}

func (c *treesClass) add(read treesRead) {
	if !slices.Contains(c.queries, read.query) {
		c.queries = append(c.queries, read.query)
	}
	if !slices.Contains(c.headers, read.trees) {
		c.headers = append(c.headers, read.trees)
	}
	if !slices.Contains(c.statuses, read.status) {
		c.statuses = append(c.statuses, read.status)
	}
}

func (c *treesClass) check(t *testing.T) {
	t.Helper()
	if !slices.Equal(c.queries, []string{c.want}) {
		t.Errorf("%s were sent with the queries %q, want only %q", c.name, c.queries, c.want)
	}
}

func (c *treesClass) checkTrees(t *testing.T, want string) {
	t.Helper()
	if !slices.Equal(c.headers, []string{want}) {
		t.Errorf("%s carried Dispatch-Trees %q, want only %q", c.name, c.headers, want)
	}
}

func (c *treesClass) admitted(t *testing.T) {
	t.Helper()
	for _, status := range c.statuses {
		if status != http.StatusOK && status != http.StatusNotModified {
			t.Errorf("%s were answered %v, want 200 or 304", c.name, c.statuses)
			return
		}
	}
}

// TestTheReplaysCredentialReadsNameTheApprover: on a server built at the head, the replay reads
// GET /api/v1/credential-requests and GET /api/v1/credential-grants with approver=me, the one
// approver the server reads and the query the web app sends, and the server, which has no secrets
// broker here, admits each requests read, answering 200 or, to a person reading it again, 304. The
// control is the two rows of mixReadQueries with no query, which the server refuses 400
// APPROVER_ME_ONLY.
func TestTheReplaysCredentialReadsNameTheApprover(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	wire := &treesWire{handler: newAgentTestServer(t, database), path: "/api/v1/credential-"}
	server := httptest.NewServer(wire)
	t.Cleanup(server.Close)
	var routes []mixRoute
	for _, mount := range []string{"GET /api/v1/credential-requests", "GET /api/v1/credential-grants"} {
		route := targetRoute(mount, mixPersonKind, map[string]float64{"2xx": 1000})
		route.Kind = kindRead
		routes = append(routes, route)
	}
	if _, err := database.Pool.Exec(ctx, `insert into user_threads (login, thread_id, kind, project_key, read_through)
		values ('alice', gen_random_uuid(), 'comment', 'ACME', now())`); err != nil {
		t.Fatal(err)
	}
	mr, d := changedDrawer(t, isolatedTestDatabaseURL(t, ctx, database), mixDocument{Schema: mixSchema, Routes: routes}, copyRecord{Multiple: 1})
	a := newAPI(server.URL, mixAgentToken, 1)
	r := rand.New(rand.NewPCG(7159, 3))
	classes := map[string]*treesClass{
		"/api/v1/credential-requests": {name: "the credential requests reads", want: "approver=me"},
		"/api/v1/credential-grants":   {name: "the credential grants reads", want: "approver=me"},
	}
	for range 20 {
		req, ok := d.draw(r)
		if !ok {
			t.Fatal("the replay drew no credential read")
		}
		read := wire.send(t, mr, a, req)
		classes[read.path].add(read)
	}
	for _, path := range sortedKeys(classes) {
		classes[path].check(t)
	}
	classes["/api/v1/credential-requests"].admitted(t)
}

// TestTheReplaysBrowserReadsSendTheBrowsersForm: on a server built at the head, a person's read the
// replay draws as a browser's goes out in the form the web app sends, and with Dispatch-Trees only
// on a route where the web app sends it, as the browser capture saw or, for a route it did not
// see, as client.ts reads it; every other read keeps its route's row and sends no Dispatch-Trees.
// An issue's comments go out as limit=100&order=activity, the replies as
// kind=reply%2Cagent&limit=1, the asks as state=all and the issue as
// artifacts=documents&versions=latest, each with Dispatch-Trees; the results as
// results=standing&comparisons=none without it, as the capture saw; and the question map, which the
// capture did not see, with it, as client.ts's getReferenceQuestions reads it. The server admits
// each browser read. The control is the header on every read drawn as a browser's: the results
// reads carry it.
func TestTheReplaysBrowserReadsSendTheBrowsersForm(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	handler := newAgentTestServer(t, database)
	editTestOK(t, handler, http.MethodPost, "/api/v1/projects", "alice", map[string]any{"key": "TB", "name": "Browser forms"})
	editTestOK(t, handler, http.MethodPost, "/api/v1/issues", "alice", map[string]any{"project": "TB", "title": "Read the comments", "spec": "# Spec\n\nThe reader reads the comments.\n"})
	editTestOK(t, handler, http.MethodPost, "/api/v1/issues/TB-1/comments", "alice", map[string]any{"body": "A comment the browser reads."})
	wire := &treesWire{handler: handler, path: "/api/v1/"}
	server := httptest.NewServer(wire)
	t.Cleanup(server.Close)
	const questions = "GET /api/v1/references/questions"
	forms := []struct {
		mount, browser, plain string
		trees                 bool
	}{
		{"GET /api/v1/issues/{key}/comments", "limit=100&order=activity", "artifact=spec", true},
		{"GET /api/v1/issues/{key}/results", "results=standing&comparisons=none", "", false},
		{"GET /api/v1/me/replies", "kind=reply%2Cagent&limit=1", "", true},
		{"GET /api/v1/issues/{key}/asks", "state=all", "", true},
		{"GET /api/v1/issues/{key}", "artifacts=documents&versions=latest", "", true},
		{questions, "", "", true},
	}
	var routes []mixRoute
	browser, other := map[string]*treesClass{}, map[string]*treesClass{}
	for _, form := range forms {
		route := targetRoute(form.mount, mixPersonKind, map[string]float64{"2xx": 1000})
		route.Kind = kindRead
		route.CallerKinds = map[string]float64{mixPersonKind: 300, accesslog.KindSession: 300}
		route.UserAgents = []mixAgent{{Product: "Chrome", Version: "155", Requests: 150, Callers: 3}, {Product: "envoy-client", Version: "21.41.1", Requests: 450, Callers: 40}}
		route.Peers.CallerKinds = map[string]mixCount{mixPersonKind: {Requests: 300, Callers: 3}}
		route.Keys = []mixKeySpread{{Hole: "key", Distinct: 1, Top: []mixKeyWeight{{Key: "TB-1", Weight: 1}}}}
		routes = append(routes, route)
		browser[form.mount] = &treesClass{name: form.mount + "'s reads drawn as a browser's", want: form.browser}
		other[form.mount] = &treesClass{name: form.mount + "'s other reads", want: form.plain}
	}
	mr, d := changedDrawer(t, isolatedTestDatabaseURL(t, ctx, database), mixDocument{Schema: mixSchema, Routes: routes},
		copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "TB", Issues: 1}}})
	a := newAPI(server.URL, mixAgentToken, 1)
	r := rand.New(rand.NewPCG(7159, 4))
	for range 360 {
		req, ok := d.draw(r)
		if !ok {
			t.Fatalf("the replay drew no read of %s", req.entry.Name)
		}
		read := wire.send(t, mr, a, req)
		mount := req.entry.Method + " " + req.entry.Route
		if req.browser {
			browser[mount].add(read)
		} else {
			other[mount].add(read)
		}
	}
	for _, form := range forms {
		b, o := browser[form.mount], other[form.mount]
		if form.mount != questions {
			b.check(t)
			o.check(t)
		}
		trees := ""
		if form.trees {
			trees = "1"
		}
		b.checkTrees(t, trees)
		o.checkTrees(t, "")
		b.admitted(t)
	}
}

// TestTheReplaysLiveSocketNamesTheServedBuild: on a server built at the head that serves a
// dashboard build, the dashboard probe, whose live socket URL every dashboard tab and live open of
// the replay dials, names that build's entry chunk in web_build, as the page the build serves does,
// having read it from GET /api/v1/dashboard/builds before the window. The control is a URL that
// keeps web_build=dev.
func TestTheReplaysLiveSocketNamesTheServedBuild(t *testing.T) {
	t.Parallel()
	const entry = "/assets/index-replay7159.js"
	database := storetest.Open(t)
	wire := &treesWire{handler: newAgentTestServerWith(t, database, func(in *dispatchapi.DepsInput) { in.DashboardEntry = entry }), path: "/ws/live"}
	server := httptest.NewServer(wire)
	t.Cleanup(server.Close)
	kind, liveURL, err := probeDashboard(t.Context(), server.URL)
	if err != nil || kind != dashboardLive {
		t.Fatalf("the probe chose %q on %s (%v), want the live socket", kind, liveURL, err)
	}
	if read := wire.first(t, "the probe's live socket to reach the server"); read.query != "web_build=%2Fassets%2Findex-replay7159.js" {
		t.Errorf("the live socket named %q at the server, want web_build=%%2Fassets%%2Findex-replay7159.js, the served build's entry chunk", read.query)
	}
}
