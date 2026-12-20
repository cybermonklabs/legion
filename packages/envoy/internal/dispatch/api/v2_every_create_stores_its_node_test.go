package api

// v2_every_create_stores_its_node_test.go holds what #5491 (dispatch://INFRA-5569) gave the
// /api/v1 creates to their /api/v2 successors: each /api/v2 route that answers for a row
// TestEveryCreateStoresItsNode makes an issue, a document, an ask or a message through leaves that
// object's node in its project, or between its parties, as the /api/v1 row does.

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
)

// everyV2CreateStoresItsNode is TestEveryV2CreateStoresItsNode's walk of routes, the composed
// routes with the test hooks in. It holds every /api/v2 POST row, and each /api/v2 route that answers
// for a create of /api/v1, to leaving no row of a project-owned kind without its node in the
// project, or between the parties, the row belongs to, as TestEveryCreateStoresItsNode holds every
// /api/v1 POST row. It reads the successor of each /api/v1 POST row postCalls names from the table
// (apiRoute.Successor): the successor of a row postCalls calls as a create, or as a write of a
// document's text, must be a route v2CreateCalls holds a request for, and every other /api/v2 POST
// row must answer for a row postCalls calls with the empty body (noObject), or be one v2CreateCalls
// holds a request for: noObject with its reason, or, for a create /api/v2 alone serves, the request
// that makes its objects. Either miss fails the test by name. On a server seeded
// (seedEveryKind), it calls each
// route v2CreateCalls holds with its request, held to a 2xx, and every other /api/v2 POST row with
// the empty body, whose answer it does not read; it settles every document the calls left owing a
// settlement, requires each new ask block's ask, and asks graphcensus.ProjectComplete, which names
// any row left without a node, with no project, or with another than its row's.
func everyV2CreateStoresItsNode(t *testing.T, routes []apiRoute) {
	rig := newStoreWriterRig(t)
	ctx := context.Background()
	fixture := seedEveryKind(t, rig)

	emptyBody := map[string]bool{}
	for _, route := range servedAt(apiV1, routes) {
		name := route.Method + " " + route.Pattern
		call, listed := postCalls[name]
		if route.Method != http.MethodPost || !listed {
			continue
		}
		answering := route.Successor.Method + " /api/v2" + route.Successor.Pattern
		if !call.succeeds {
			emptyBody[answering] = true
			continue
		}
		if _, held := v2CreateCalls[answering]; !held {
			t.Errorf("%s answers for %s, a create postCalls names, and v2CreateCalls holds no request for it: write down how to call it", answering, name)
		}
	}
	calls := maps.Clone(v2CreateCalls)
	for _, route := range servedAt(apiV2, routes) {
		name := route.Method + " " + route.Pattern
		if route.Method != http.MethodPost {
			continue
		}
		if _, held := calls[name]; held {
			continue
		}
		if !emptyBody[name] {
			t.Errorf("%s is a POST row of /api/v2 that answers for no /api/v1 row postCalls calls with the empty body, and v2CreateCalls holds no request for it: write down how to call it", name)
			continue
		}
		calls[name] = v2CreateCall{postCall: noObject}
	}
	names := slices.Sorted(maps.Keys(calls))

	var blocks []string
	for _, name := range names {
		call := calls[name]
		method, pattern, _ := strings.Cut(name, " ")
		if call.id != nil {
			pattern = strings.Replace(pattern, "{id}", call.id(fixture), 1)
		}
		response := call.sendAs(t, rig, fixture.project, method, fixture.path(pattern))
		if call.succeeds && (response.Code < 200 || response.Code > 299) {
			t.Errorf("%s answered %d %s, want a 2xx", name, response.Code, response.Body.String())
			continue
		}
		if call.askBlock != "" {
			blocks = append(blocks, call.askBlock)
		}
	}
	asks := settledAskBlocks(t, rig, blocks)

	incomplete, err := graphcensus.ProjectComplete(ctx, rig.database.Pool)
	if err != nil {
		t.Fatalf("read the rows whose node names no project: %v", err)
	}
	if len(incomplete) != 0 {
		t.Errorf("after every /api/v2 create, these rows have no node in their project: %v", incomplete)
	}
	t.Logf("called %d /api/v2 routes; the settlements opened the asks %v", len(names), asks)
}

// v2CreateCall is how TestEveryV2CreateStoresItsNode calls one /api/v2 route: postCall's request,
// and, where fixture.path would give the path's {id} another object than the route takes, the
// object it takes.
type v2CreateCall struct {
	postCall
	id func(everyKindFixture) string
	// from is the /api/v1 row of postCalls whose request the call sends, where it sends one; the
	// init below gives it that row's postCall.
	from string
	// daemon sends the request as the proven Legion daemon of the fixture's project
	// (storeWriterRig.asProjectDaemon), the one caller the outage route takes
	// (callerIsProjectDaemon), rather than as alice.
	daemon bool
}

// sendAs sends the call as method to path: as the project's daemon where the call says so, a
// POST as postCall.send sends it, and any other method's JSON body from alice, which is how each
// /api/v2 PATCH and PUT v2CreateCalls holds is sent.
func (c v2CreateCall) sendAs(t *testing.T, rig *storeWriterRig, project, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	if c.daemon {
		return rig.asProjectDaemon(t, method, path, project, c.body)
	}
	if method == http.MethodPost {
		return c.send(t, rig.handler, path)
	}
	body := c.body
	if body == nil {
		body = map[string]any{}
	}
	return dispatchRequest(t, rig.handler, method, path, body, "alice")
}

// asProjectDaemon is the request for path as project's own proven Legion daemon: a broker token
// that proves the session legion-daemon:<project>, names project and holds legion-status
// (liveDaemonTokenOf), presented with a fresh proof of its caller's key.
func (r *storeWriterRig) asProjectDaemon(t *testing.T, method, path, project string, body any) *httptest.ResponseRecorder {
	t.Helper()
	caller := newBrokerCaller(t)
	token := r.fresh("a-store-writer-daemon-token")
	r.broker.Says(token, liveDaemonTokenOf(caller.jkt, project))
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, caller.presenting(t, method, path, token, body))
	return response
}

// v2CreateCalls is the request of each /api/v2 route that answers for an /api/v1 row postCalls
// calls as a create or a write of a document's text (its Successor in the table): the request
// postCalls sends that row, which each /api/v2 body takes as it stands, but for the accept of a
// suggestion, which /api/v2 writes as the comment's state. The /api/v1 edits and the
// named versions answer to one /api/v2 route each, which takes the document by its id. The accept
// takes the fixture's suggestion and the rebuild its unloadable document, as their /api/v1 rows
// do (everyKindFixture.path). It also holds each /api/v2 POST row that answers for no /api/v1 row
// postCalls calls and can create no row of a project-owned kind, called as noObject is, each with
// its reason, and each create that /api/v2 alone serves, with the request that makes its objects.
var v2CreateCalls = map[string]v2CreateCall{}

// AddV2CreateCalls adds entries to v2CreateCalls, each from the module file of its route (addToMap).
func AddV2CreateCalls(entries map[string]v2CreateCall) struct{} {
	return addToMap("v2CreateCalls", v2CreateCalls, entries, servedAsKeyed)
}

// The module files add their calls as the package's variables initialize, and an init function
// runs after every one of them, so each call finds the postCalls row it sends whatever file adds
// that row.
func init() {
	for route, call := range v2CreateCalls {
		if call.from == "" {
			continue
		}
		sent, held := postCalls[call.from]
		if !held {
			panic(route + " sends the call of " + call.from + ", which no module file adds to postCalls")
		}
		call.postCall = sent
		v2CreateCalls[route] = call
	}
}
