//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// v2CreatesBesidePosts names the /api/v2 writes that are no POST and can still create a row, apart
// from their requests, so that the walk misses the route whose request is deleted.
var v2CreatesBesidePosts = []string{"PATCH /api/v2/issues/{key}", "PUT /api/v2/comments/{id}/state", "PUT /api/v2/issues/{key}/state"}

func TestEveryV2CreateStoresItsNode(t *testing.T) {
	t.Parallel()
	createsStoreTheirNodes(t, v2CreateCalls, func(route core.ApiRouteForTest) bool {
		return route.Method == http.MethodPost && route.Version == core.ApiV2ForTest && !route.AtSecondAddress() || slices.Contains(v2CreatesBesidePosts, apptest.RouteName(route))
	})
}

type createCall struct {
	postCall
	id           func(everyKindFixture) string
	daemon       bool
	sendPrepared func(t *testing.T, rig *testserver.StoreWriterRig, fixture everyKindFixture, method, pattern string) *httptest.ResponseRecorder
}

func (c createCall) sendAs(t *testing.T, rig *testserver.StoreWriterRig, fixture everyKindFixture, method, pattern string) *httptest.ResponseRecorder {
	t.Helper()
	if c.sendPrepared != nil {
		return c.sendPrepared(t, rig, fixture, method, pattern)
	}
	path := fixture.Path(pattern)
	if c.daemon {
		return rig.AsProjectDaemon(t, method, path, fixture.project, c.body)
	}
	if method == http.MethodPost {
		return c.Send(t, rig.Handler, path)
	}
	body := c.body
	if body == nil {
		body = map[string]any{}
	}
	return apitest.DispatchRequest(t, rig.Handler, method, path, body, "alice")
}

var v2CreateCalls = map[string]createCall{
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
	"POST /api/v2/artifacts/{id}/block-edits": {
		postCall: postCall{succeeds: true},
		sendPrepared: func(t *testing.T, rig *testserver.StoreWriterRig, fixture everyKindFixture, method, pattern string) *httptest.ResponseRecorder {
			t.Helper()
			document := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+fixture.issue, "block-edit.md",
				"# Block edit\n\nWhat the block edit replaces.\n").Artifact.ID
			return apitest.DispatchRequest(t, rig.Handler, method, strings.Replace(pattern, "{id}", document, 1),
				testserver.BlockEditBody(t, rig.Handler, document, "What the block edit wrote."), "alice")
		},
	},
	"POST /api/v2/issues/{key}/notice-comments": {
		postCall: postCall{succeeds: true, body: map[string]any{
			"body":  "A notice whose node names its project.\n\n<!-- legion-outbox:7 -->",
			"actor": map[string]string{"kind": "session", "id": "legion-daemon:LOCK"},
		}},
		daemon: true,
	},
	"POST /api/v2/artifacts/{id}/rebuilds": {
		postCall: postCalls["POST /api/v1/artifacts/{id}/rebuild"],
		id:       func(f everyKindFixture) string { return f.unloadable },
	},
	// The state differs from the one PATCH sets before it: a write that changes nothing posts no reason.
	"PUT /api/v2/issues/{key}/state": {postCall: postCall{succeeds: true, body: map[string]any{"state": "testing", "reason": "The change is ready to test."}}},
	"PUT /api/v2/comments/{id}/state": {
		postCall: postCall{succeeds: true, askBlock: acceptedAskBlock, body: map[string]any{"state": "accepted"}},
		id:       func(f everyKindFixture) string { return f.suggestion },
	},
	"POST /api/v2/issues/{key}/close": {
		postCall: postCall{succeeds: true, askBlock: "every-create-close"},
		sendPrepared: func(t *testing.T, rig *testserver.StoreWriterRig, fixture everyKindFixture, method, pattern string) *httptest.ResponseRecorder {
			t.Helper()
			parent := apitest.AsOfIssue(t, rig.Handler, map[string]any{
				"project": fixture.project, "title": "The parent cancelling a pending decision", "labels": []string{"legion"},
			})
			request, document := testserver.ParentApprovalCreateRequest(t, rig.Handler, parent.Key, rig.Broker.Says)
			issue := request.Path["key"]
			edit := askBlockEdit("every-create-close", "Does the close's settlement give this ask its project?")
			apitest.RequireTaken(t, "write the close's pending ask block",
				edit.Send(t, rig.Handler, "/api/v2/artifacts/"+document+"/edits"), http.StatusOK)
			if id := apitest.FindBlockAsk(t, rig.Handler, issue, document, edit.askBlock); id != "" {
				t.Fatalf("the close's pending ask block already has ask %s before the close", id)
			}
			path := strings.Replace(pattern, "{key}", issue, 1)
			closeIssue := func() *httptest.ResponseRecorder {
				response := httptest.NewRecorder()
				rig.Handler.ServeHTTP(response, request.As.Broker.Presenting(t, method, path, request.As.Token, map[string]any{
					"request_id":        uuid.NewString(),
					"expected_revision": apitest.ReadMarkedIssueState(t, rig.Database, issue).LastSeq,
					"reason":            "The parent cancels the work with its pending decision.",
				}))
				return response
			}
			testserver.WantCloseRefused(t, closeIssue(), apicode.CloseRevisionStale)
			ask := apitest.RequireBlockAsk(t, rig.Handler, issue, document, edit.askBlock)
			response := closeIssue()
			testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
			if held := testserver.ReadBlockAsk(t, rig.Handler, ask); held.State != "resolved" {
				t.Fatalf("the completed close left its new ask %s in state %s, want resolved", ask, held.State)
			}
			return response
		},
	},
	"POST /api/v2/issues/{key}/parent-approvals": {
		postCall: postCall{succeeds: true},
		sendPrepared: func(t *testing.T, rig *testserver.StoreWriterRig, fixture everyKindFixture, method, pattern string) *httptest.ResponseRecorder {
			t.Helper()
			request, _ := testserver.ParentApprovalCreateRequest(t, rig.Handler, fixture.issue, rig.Broker.Says)
			path := strings.Replace(pattern, "{key}", request.Path["key"], 1)
			response := httptest.NewRecorder()
			rig.Handler.ServeHTTP(response, request.As.Broker.Presenting(t, method, path, request.As.Token, request.Body))
			apitest.RequireTaken(t, "record a new parent approval", response, http.StatusCreated)
			return response
		},
	},
	"POST /api/v2/issues/{key}/node-operations": {
		postCall: postCall{succeeds: true},
		sendPrepared: func(t *testing.T, rig *testserver.StoreWriterRig, fixture everyKindFixture, method, pattern string) *httptest.ResponseRecorder {
			t.Helper()
			source := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+fixture.issue+"/messages",
				map[string]any{"body": "Every write keeps its order."}, "alice")
			apitest.RequireTaken(t, "write the requirement's source", source, http.StatusCreated)
			return apitest.DispatchRequest(t, rig.Handler, method, strings.Replace(pattern, "{key}", fixture.issue, 1), map[string]any{
				"ops": []map[string]any{{
					"op": "create", "kind": "requirement", "text": "Writes keep their order.",
					"under": "dispatch://" + fixture.issue + "/message/" + apitest.DecodeBody[model.Message](t, source).ID,
				}},
			}, "alice")
		},
	},
	"POST /api/v2/issues/{key}/check-in/reminders": {
		postCall: postCall{succeeds: true},
		sendPrepared: func(t *testing.T, rig *testserver.StoreWriterRig, fixture everyKindFixture, method, pattern string) *httptest.ResponseRecorder {
			t.Helper()
			remark := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+fixture.issue+"/comments",
				map[string]any{"body": "Report here on what moved."}, "alice")
			apitest.RequireTaken(t, "write the thread a check-in reminds", remark, http.StatusCreated)
			thread := apitest.DecodeBody[model.Comment](t, remark).ID
			apitest.RequireTaken(t, "turn on the check-in", apitest.DispatchRequest(t, rig.Handler, http.MethodPut,
				"/api/v2/issues/"+fixture.issue+"/check-in", map[string]any{"thread_id": thread, "session_id": "s1"}, "alice"), http.StatusCreated)
			var checkIn string
			if err := rig.Database.Pool.QueryRow(t.Context(), `update check_ins set anchor_at = anchor_at - interval '1 day'
				where thread_id = $1::uuid and state = 'active' returning id::text`, thread).Scan(&checkIn); err != nil {
				t.Fatalf("bring the check-in of thread %s due: %v", thread, err)
			}
			return apitest.BearerRequest(t, rig.Handler, method, fixture.Path(pattern),
				map[string]any{"check_in_id": checkIn, "actor": map[string]any{"kind": "session", "id": "s1"}})
		},
	},
	"POST /api/v2/artifacts/{id}/restores":                             {postCall: noObject},
	"POST /api/v2/agents/{session_id}/interrupts":                      {postCall: noObject},
	"POST /api/v2/search-records/{id}/opened-hits":                     {postCall: noObject},
	"POST /api/v2/issues/{key}/status-writes":                          {postCall: noObject},
	"POST /api/v2/issues/{key}/tasks/{task}/release/close":             {postCall: noObject},
	"POST /api/v2/issues/{key}/tasks/{task}/release/open":              {postCall: noObject},
	"POST /api/v2/issues/{key}/tasks/{task}/take":                      {postCall: noObject},
	"POST /api/v2/issues/{key}/workflow/prepared-pull-check":           {postCall: noObject},
	"POST /api/v2/issues/{key}/runs/{run}/launches/{number}/task-text": {postCall: noObject},
	"POST /api/v2/artifacts/{id}/plan-reviews":                         {postCall: noObject},
	"POST /api/v2/artifacts/{id}/reviews":                              {postCall: noObject},
	"POST /api/v2/asks/{id}/instructed-rewrites":                       {postCall: noObject},
	"POST /api/v2/asks/{id}/rewrites":                                  {postCall: noObject},
	"POST /api/v2/comments/{id}/deliveries":                            {postCall: noObject},
	"POST /api/v2/definitions":                                         {postCall: noObject},
	"POST /api/v2/delivery-rank":                                       {postCall: noObject},
	"POST /api/v2/deploys":                                             {postCall: noObject},
	"POST /api/v2/going-lines":                                         {postCall: noObject},
	"POST /api/v2/going-requests":                                      {postCall: noObject},
	"POST /api/v2/issues/{key}/constraints":                            {postCall: noObject},
	"POST /api/v2/issues/{key}/handoffs":                               {postCall: noObject},
	"POST /api/v2/issues/{key}/lenses":                                 {postCall: noObject},
	"POST /api/v2/issues/{key}/nodes/{id}/findings":                    {postCall: noObject},
	"POST /api/v2/issues/{key}/nodes/{id}/pointers":                    {postCall: noObject},
	"POST /api/v2/issues/{key}/result-carries":                         {postCall: noObject},
	"POST /api/v2/issues/{key}/result-carries/dry-run":                 {postCall: noObject},
	"POST /api/v2/issues/{key}/results":                                {postCall: noObject},
	"POST /api/v2/issues/{key}/risks":                                  {postCall: noObject},
	"POST /api/v2/issues/{key}/results/dry-run":                        {postCall: noObject},
	"POST /api/v2/issues/{key}/role-failures":                          {postCall: noObject},
	"POST /api/v2/machine-login-lookups":                               {postCall: noObject},
	"POST /api/v2/markdown-file-round-trips":                           {postCall: noObject},
	"POST /api/v2/markdown-round-trips":                                {postCall: noObject},
	"POST /api/v2/me/agent-tokens":                                     {postCall: noObject},
	"POST /api/v2/me/push-subscriptions":                               {postCall: noObject},
	"POST /api/v2/messages/{id}/deliveries":                            {postCall: noObject},
	"POST /api/v2/priorities":                                          {postCall: noObject},
	"POST /api/v2/projects":                                            {postCall: noObject},
	"POST /api/v2/projects/{key}/architecture-syncs":                   {postCall: noObject},
	"POST /api/v2/projects/{key}/delivery-rank":                        {postCall: noObject},
	"POST /api/v2/projects/{key}/related-searches":                     {postCall: noObject},
	"POST /api/v2/projects/{key}/spec-check-results":                   {postCall: noObject},
	"POST /api/v2/session-moves":                                       {postCall: noObject},
	"POST /api/v2/session-moves/assign":                                {postCall: noObject},
	"POST /api/v2/session-moves/consume":                               {postCall: noObject},
	"POST /api/v2/me/capability-checks":                                {postCall: noObject},
	"POST /api/v2/projects/{key}/legion-outages": {
		postCall: postCall{succeeds: true, body: map[string]any{
			"action": "join", "item": 1, "effect": 1, "kind": "step",
			"subject": "LOCK-1/a/1/tester/1", "episode": 1, "last_error": "launch refused",
		}},
		daemon: true,
	},
	"POST /api/v2/going-runs": {postCall: postCall{succeeds: true, body: map[string]any{
		"words": "Which create stores its node?", "context": map[string]any{"project": "LOCK"},
	}}},
}
