package api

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

// TestEveryV2CreateStoresItsNode holds each /api/v2 route v2CreateCalls holds to leaving no row of
// a project-owned kind without its node in the project, or between the parties, the row belongs
// to. On a server seeded (seedEveryKind), it calls each route v2CreateCalls holds with its
// request, held to a 2xx where it creates; it settles every document the calls left owing a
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

	calls := v2CreateCalls
	names := slices.Sorted(maps.Keys(calls))

	var blocks []string
	for _, name := range names {
		call := calls[name]
		method, pattern, _ := strings.Cut(name, " ")
		if call.id != nil {
			pattern = strings.Replace(pattern, "{id}", call.id(fixture), 1)
		}
		response := call.sendAs(t, rig, fixture, method, pattern)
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

type v2CreateCall struct {
	postCall
	id           func(everyKindFixture) string
	daemon       bool
	sendPrepared func(t *testing.T, rig *storeWriterRig, fixture everyKindFixture, method, pattern string) *httptest.ResponseRecorder
	report       *testReportRunFixture
}

func (c v2CreateCall) sendAs(t *testing.T, rig *storeWriterRig, fixture everyKindFixture, method, pattern string) *httptest.ResponseRecorder {
	t.Helper()
	if c.sendPrepared != nil {
		return c.sendPrepared(t, rig, fixture, method, pattern)
	}
	path := fixture.path(pattern)
	if c.report != nil {
		return rig.asTestReportPublisher(t, fixture.project, path, *c.report)
	}
	if c.daemon {
		return rig.asProjectDaemon(t, method, path, fixture.project, c.body)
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
	"POST /api/v2/issues/{key}/parent-approvals": {
		postCall: postCall{succeeds: true},
		sendPrepared: func(t *testing.T, rig *storeWriterRig, fixture everyKindFixture, method, pattern string) *httptest.ResponseRecorder {
			t.Helper()
			request, _ := parentApprovalCreateRequest(t, rig.handler, fixture.issue, rig.broker.Says)
			path := strings.Replace(pattern, "{key}", request.Path["key"], 1)
			response := httptest.NewRecorder()
			rig.handler.ServeHTTP(response, request.As.Broker.presenting(t, method, path, request.As.Token, request.Body))
			requireTaken(t, "record a new parent approval", response, http.StatusCreated)
			return response
		},
	},
	"POST /api/v2/artifacts/{id}/restores":         {postCall: noObject},
	"POST /api/v2/agents/{session_id}/interrupts":  {postCall: noObject},
	"POST /api/v2/search-records/{id}/opened-hits": {postCall: noObject},
	"POST /api/v2/issues/{key}/status-writes":      {postCall: noObject},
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
	"POST /api/v2/going-runs": {postCall: postCall{succeeds: true, body: map[string]any{
		"words": "Which create stores its node?", "context": map[string]any{"project": "LOCK"},
	}}},
}
