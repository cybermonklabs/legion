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
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	treesRoute = "/api/v1/issues/{key}/events"
	treesPath  = "/api/v1/issues/TR-1/events"
)

type treesRead struct {
	trees, ifNoneMatch string
	status             int
}

type treesWire struct {
	handler http.Handler
	mu      sync.Mutex
	reads   []treesRead
}

func (w *treesWire) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	if r.URL.Path == treesPath {
		w.mu.Lock()
		w.reads = append(w.reads, treesRead{trees: r.Header.Get(displayTreesHeader), ifNoneMatch: r.Header.Get("If-None-Match")})
		w.mu.Unlock()
	}
	w.handler.ServeHTTP(rw, r)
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
	wire := &treesWire{handler: newEditTestServer(t, database, 0)}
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
	if got := d.s.entries[0].treesShare; got != p {
		t.Fatalf("the entry draws Dispatch-Trees on %g of its people's reads, want %g: a browser sent 200 of the 400 requests of its people", got, p)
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
		req.trees = trees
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
