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

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
)

// TestEveryV2CreateStoresItsNode holds every /api/v2 POST row, and each /api/v2 route that answers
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
func TestEveryV2CreateStoresItsNode(t *testing.T) {
	t.Parallel()
	github := newTestReportGitHub(t)
	github.run.Store(v2CreateCalls[testReportCreateCall].report)
	rig := newStoreWriterRigOn(t, testServerOptions{
		app: &auth.AppConfig{ClientID: "Iv1.test", PEM: fixtureAppPEM(t)}, githubAPIBase: github.url,
	})
	ctx := context.Background()
	fixture := seedEveryKind(t, rig)

	routes := (&server{deps: Deps{TestHooksEnabled: true}}).routes()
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
	// daemon sends the request as the proven Legion daemon of the fixture's project
	// (storeWriterRig.asProjectDaemon), the one caller the outage route takes
	// (callerIsProjectDaemon), rather than as alice.
	daemon bool
	report *testReportRunFixture
}

// sendAs sends the call as method to path: as the project's daemon where the call says so, a
// POST as postCall.send sends it, and any other method's JSON body from alice, which is how each
// /api/v2 PATCH and PUT v2CreateCalls holds is sent.
func (c v2CreateCall) sendAs(t *testing.T, rig *storeWriterRig, project, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	if c.report != nil {
		return rig.asTestReportPublisher(t, project, path, *c.report)
	}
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

func (r *storeWriterRig) asTestReportPublisher(t *testing.T, project, path string, run testReportRunFixture) *httptest.ResponseRecorder {
	t.Helper()
	const repository = "acme/widgets"
	setDefaultRepository(t, r.handler, project, repository)
	caller := newBrokerCaller(t)
	token := r.fresh("a-store-writer-test-report-token")
	r.broker.Says(token, run.token(caller.jkt, project))
	input := testReportInput{Repository: repository, Commit: run.Commit, RunID: run.RunID,
		RunAttempt: run.RunAttempt, RunKind: run.RunKind, Tests: []testReportTest{}}
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, caller.presenting(t, http.MethodPost, path, token, input))
	if response.Code != http.StatusCreated {
		t.Fatalf("POST %s answered %d %s, want 201", path, response.Code, response.Body.String())
	}
	receipt := decodeBody[testReportReceipt](t, response)
	if receipt.ReportID <= 0 || receipt.Refused == nil || len(receipt.Refused) != 0 {
		t.Fatalf("receipt = %+v, want a stored report ID and an empty refusal list", receipt)
	}
	var storedProject, storedRepository, commit, kind string
	var repoID, ownerID, runID int64
	var attempt int
	err := r.database.Pool.QueryRow(t.Context(), `
		select project, repository, repository_id, repository_owner_id, commit_sha, run_id, run_attempt, run_kind
		from test_reports where id = $1`, receipt.ReportID).
		Scan(&storedProject, &storedRepository, &repoID, &ownerID, &commit, &runID, &attempt, &kind)
	if err != nil {
		t.Fatalf("read report %d named in receipt: %v", receipt.ReportID, err)
	}
	if storedProject != project || storedRepository != repository || repoID != 44 || ownerID != 11 ||
		commit != run.Commit || runID != run.RunID || attempt != run.RunAttempt || kind != run.RunKind {
		t.Fatalf("report %d stored %s %s (%d/%d) at %s, run %d attempt %d of %s",
			receipt.ReportID, storedProject, storedRepository, repoID, ownerID, commit, runID, attempt, kind)
	}
	return response
}

const testReportCreateCall = "POST /api/v2" + testReportPattern

// v2CreateCalls is the request of each /api/v2 route that answers for an /api/v1 row postCalls
// calls as a create or a write of a document's text (its Successor in the table): the request
// postCalls sends that row, which each /api/v2 body takes as it stands, but for the accept of a
// suggestion, which /api/v2 writes as the comment's state. The /api/v1 edits and the
// named versions answer to one /api/v2 route each, which takes the document by its id. The accept
// takes the fixture's suggestion and the rebuild its unloadable document, as their /api/v1 rows
// do (everyKindFixture.path). It also holds each /api/v2 POST row that answers for no /api/v1 row
// postCalls calls and can create no row of a project-owned kind, called as noObject is, each with
// its reason, and each create that /api/v2 alone serves, with the request that makes its objects.
var v2CreateCalls = map[string]v2CreateCall{
	"POST /api/v2/issues":                           {postCall: postCalls["POST /api/v1/issues"]},
	"POST /api/v2/issues/{key}/artifacts":           {postCall: postCalls["POST /api/v1/issues/{key}/artifacts"]},
	"POST /api/v2/projects/{key}/artifacts":         {postCall: postCalls["POST /api/v1/projects/{key}/artifacts"]},
	"POST /api/v2/issues/{key}/asks":                {postCall: postCalls["POST /api/v1/issues/{key}/asks"]},
	"POST /api/v2/artifacts/{id}/asks":              {postCall: postCalls["POST /api/v1/artifacts/{id}/asks"]},
	"POST /api/v2/issues/{key}/comments":            {postCall: postCalls["POST /api/v1/issues/{key}/comments"]},
	"PATCH /api/v2/issues/{key}":                    {postCall: postCalls["POST /api/v1/issues/{key}/status-change"]},
	"POST /api/v2/artifacts/{id}/comments":          {postCall: postCalls["POST /api/v1/artifacts/{id}/comments"]},
	"POST /api/v2/issues/{key}/messages":            {postCall: postCalls["POST /api/v1/issues/{key}/messages"]},
	"POST /api/v2/agents/{session_id}/messages":     {postCall: postCalls["POST /api/v1/agents/{session_id}/messages"]},
	"POST /api/v2/broadcasts":                       {postCall: postCalls["POST /api/v1/broadcasts"]},
	"POST /api/v2/comments/{id}/replies":            {postCall: postCalls["POST /api/v1/comments/{id}/reply"]},
	"POST /api/v2/messages/{id}/replies":            {postCall: postCalls["POST /api/v1/messages/{id}/reply"]},
	"POST /api/v2/artifacts/{id}/approval-requests": {postCall: postCalls["POST /api/v1/artifacts/{id}/approval-requests"]},
	"POST /api/v2/agents/{session_id}/artifacts":    {postCall: postCalls["POST /api/v1/agents/{session_id}/artifacts"]},
	"POST /api/v2/artifacts/{id}/edits":             {postCall: postCalls["POST /api/v1/artifacts/{id}/edits"]},
	"POST /api/v2/artifacts/{id}/versions":          {postCall: postCalls["POST /api/v1/artifacts/{id}/versions"]},
	"POST /api/v2/artifacts/{id}/rebuilds": {
		postCall: postCalls["POST /api/v1/artifacts/{id}/rebuild"],
		id:       func(f everyKindFixture) string { return f.unloadable },
	},
	"PUT /api/v2/comments/{id}/state": {
		postCall: postCall{succeeds: true, askBlock: acceptedAskBlock, body: map[string]any{"state": "accepted"}},
		id:       func(f everyKindFixture) string { return f.suggestion },
	},
	// A restore is one routeRow served at both versions with no /api/v1 routeDecl in postCalls; this
	// Dispatch refuses every restore 409 RESTORE_NOT_AVAILABLE and writes nothing, creating no row of
	// a project-owned kind, so it gets the empty body as postCalls' non-creating writes do.
	"POST /api/v2/artifacts/{id}/restores": {postCall: noObject},
	// Stop can mark existing delivery attempts, but does not create a project-owned object.
	"POST /api/v2/agents/{session_id}/interrupts": {postCall: noObject},
	// An opened hit is a row of search_opened_hits under a search's record, no node of the graph
	// and no row of a project-owned kind. One row serves both versions (declareRow), so neither
	// path is a route postCalls holds, and no /api/v1 row there answers for it: it is called with
	// the empty body, as every row that can create no such row is (noObject).
	"POST /api/v2/search-records/{id}/opened-hits": {postCall: noObject},
	// A marked status write writes the status of the issue its path names, as the PATCH's status
	// write does: it appends that issue's events, and a close or a reopen changes the state of the
	// issue's own asks. It makes no issue, document, ask, message or comment, and so no row of a
	// project-owned kind. One row serves both versions (declareRow), so neither path is a route
	// postCalls holds, and no /api/v1 row there answers for it: it is called with the empty body,
	// as every row that can create no such row is (noObject).
	"POST /api/v2/issues/{key}/status-writes": {postCall: noObject},
	// The outage route opens the project's one outage issue, with its spec, and records the
	// obligation as a comment on it. Only /api/v2 serves it (declareRow, onlyV2), and only the
	// project's own proven daemon may call it, so a join is sent as the daemon of the fixture's
	// project, held to a 2xx, and the issue, its spec and the comment are held to their nodes.
	"POST /api/v2/projects/{key}/legion-outages": {
		postCall: postCall{succeeds: true, body: map[string]any{
			"action": "join", "item": 1, "effect": 1, "kind": "step",
			"subject": "LOCK-1/a/1/tester/1", "episode": 1, "last_error": "launch refused",
		}},
		daemon: true,
	},
	testReportCreateCall: {
		postCall: postCall{succeeds: true},
		report:   &testReportRunFixture{Commit: testReportHead, RunID: 78, RunAttempt: 3, RunKind: "pull_request", Branch: "topic", checkRunID: 97},
	},
	// A command-bar run is a create only /api/v2 serves (declareRow, onlyV2): it records the run
	// and its interaction node, in the project its context names (goingrun.Create). It is sent as
	// alice, whose header sign-in is the grant a run takes, with the fixture's project in its
	// context, and held to a 2xx.
	"POST /api/v2/going-runs": {postCall: postCall{succeeds: true, body: map[string]any{
		"words": "Which create stores its node?", "context": map[string]any{"project": "LOCK"},
	}}},
}
