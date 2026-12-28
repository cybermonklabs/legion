package api

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// TestEveryV2CreateStoresItsNode calls each composed /api/v2 POST, and each other create that
// v2CreateCalls holds, and wants no row of a project-owned kind left without its node in the
// project, or between the parties, that the row belongs to (createsStoreTheirNodes).
func TestEveryV2CreateStoresItsNode(t *testing.T) {
	t.Parallel()
	visits := visitsOf(t, true, func(route apiRoute) bool {
		_, called := v2CreateCalls[composedName(route)]
		return called || route.Method == http.MethodPost && route.Version == apiV2
	})
	names := slices.Collect(maps.Keys(v2CreateCalls))
	for _, route := range composedTable(true) {
		if name := composedName(route); route.Method == http.MethodPost && route.Version == apiV2 && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	createsStoreTheirNodes(t, names, visits)
}

type v2CreateCall struct {
	postCall
	id           func(everyKindFixture) string
	daemon       bool
	sendPrepared func(t *testing.T, rig *storeWriterRig, fixture everyKindFixture, method, pattern string) *httptest.ResponseRecorder
}

func (c v2CreateCall) sendAs(t *testing.T, rig *storeWriterRig, fixture everyKindFixture, method, pattern string) *httptest.ResponseRecorder {
	t.Helper()
	if c.sendPrepared != nil {
		return c.sendPrepared(t, rig, fixture, method, pattern)
	}
	path := fixture.path(pattern)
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
	"POST /api/v2/artifacts/{id}/restores":             {postCall: noObject},
	"POST /api/v2/agents/{session_id}/interrupts":      {postCall: noObject},
	"POST /api/v2/search-records/{id}/opened-hits":     {postCall: noObject},
	"POST /api/v2/issues/{key}/status-writes":          {postCall: noObject},
	"POST /api/v2/artifacts/{id}/plan-reviews":         {postCall: noObject},
	"POST /api/v2/artifacts/{id}/reviews":              {postCall: noObject},
	"POST /api/v2/asks/{id}/instructed-rewrites":       {postCall: noObject},
	"POST /api/v2/asks/{id}/rewrites":                  {postCall: noObject},
	"POST /api/v2/comments/{id}/deliveries":            {postCall: noObject},
	"POST /api/v2/definitions":                         {postCall: noObject},
	"POST /api/v2/delivery-rank":                       {postCall: noObject},
	"POST /api/v2/deploys":                             {postCall: noObject},
	"POST /api/v2/going-requests":                      {postCall: noObject},
	"POST /api/v2/issues/{key}/handoffs":               {postCall: noObject},
	"POST /api/v2/issues/{key}/lenses":                 {postCall: noObject},
	"POST /api/v2/issues/{key}/result-carries":         {postCall: noObject},
	"POST /api/v2/issues/{key}/result-carries/dry-run": {postCall: noObject},
	"POST /api/v2/issues/{key}/results":                {postCall: noObject},
	"POST /api/v2/issues/{key}/results/dry-run":        {postCall: noObject},
	"POST /api/v2/machine-login-lookups":               {postCall: noObject},
	"POST /api/v2/markdown-file-round-trips":           {postCall: noObject},
	"POST /api/v2/markdown-round-trips":                {postCall: noObject},
	"POST /api/v2/me/agent-tokens":                     {postCall: noObject},
	"POST /api/v2/me/push-subscriptions":               {postCall: noObject},
	"POST /api/v2/messages/{id}/deliveries":            {postCall: noObject},
	"POST /api/v2/priorities":                          {postCall: noObject},
	"POST /api/v2/projects":                            {postCall: noObject},
	"POST /api/v2/projects/{key}/architecture-syncs":   {postCall: noObject},
	"POST /api/v2/projects/{key}/delivery-rank":        {postCall: noObject},
	"POST /api/v2/projects/{key}/related-searches":     {postCall: noObject},
	"POST /api/v2/session-moves":                       {postCall: noObject},
	"POST /api/v2/session-moves/assign":                {postCall: noObject},
	"POST /api/v2/session-moves/consume":               {postCall: noObject},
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
