//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/locksteps"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/issues/{key}/parent-approvals": {
		postCall: postCall{succeeds: true},
		sendPrepared: func(t *testing.T, rig *locksteps.StoreWriterRig, fixture everyKindFixture, method, pattern string) *httptest.ResponseRecorder {
			t.Helper()
			request, _ := testserver.ParentApprovalCreateRequest(t, rig.Handler, fixture.issue, rig.Broker.Says)
			path := strings.Replace(pattern, "{key}", request.Path["key"], 1)
			response := httptest.NewRecorder()
			rig.Handler.ServeHTTP(response, request.As.Broker.Presenting(t, method, path, request.As.Token, request.Body))
			apitest.RequireTaken(t, "record a new parent approval", response, http.StatusCreated)
			return response
		},
	},
	"POST /api/v2/projects/{key}/legion-outages": {
		postCall: postCall{succeeds: true, body: map[string]any{
			"action": "join", "item": 1, "effect": 1, "kind": "step",
			"subject": "LOCK-1/a/1/tester/1", "episode": 1, "last_error": "launch refused",
		}},
		daemon: true,
	},
	"POST /api/v2/issues/{key}/tasks/{task}/release/close":   {postCall: noObject},
	"POST /api/v2/issues/{key}/tasks/{task}/release/open":    {postCall: noObject},
	"POST /api/v2/issues/{key}/tasks/{task}/take":            {postCall: noObject},
	"POST /api/v2/issues/{key}/workflow/prepared-pull-check": {postCall: noObject},
	"POST /api/v2/issues/{key}/handoffs":                     {postCall: noObject},
	"POST /api/v2/handoffs":                                  {postCall: noObject},
})

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"GET /api/v2/agents/{session_id}/unsubscribe-requests": {
		{Name: "a session_id that is no session id", Change: refusalPath("session_id", "no session"), Code: apicode.InvalidSessionID},
		{Name: "a person's cookie", Change: refusalAsBob, Code: apicode.SessionScope},
		{Name: "a credential proving a session, naming another in session=", Change: refusalQuery("session", "ses_other"), Code: apicode.ActorSessionMismatch},
	},
	"PUT /api/v2/agents/{session_id}/unsubscribe-requests/{event_id}/report": {
		{Name: "a malformed event_id", Change: refusalPath("event_id", "dispatch-007"), Code: apicode.UnsubscribeRequestNotFound},
		{Name: "a person's cookie", Change: refusalAsBob, Code: apicode.SessionScope},
	},
	apitest.OutsideTaskGrantsReadRow: {
		{Name: "another project's proven daemon", Change: func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
			request.As = testserver.OutageByItsDaemon(t, tour, tour.Project(t), nil).As
			return request
		}, Code: apicode.RunReportForbidden},
		{Name: "a key of no project, whose daemon the caller cannot prove: the caller rule refuses before the project is read",
			Change: refusalPath("key", "NOPE"), Code: apicode.RunReportForbidden},
	},
	"POST /api/v2/issues/{key}/workflow/prepared-pull-check": {
		{Name: "a key of no issue, whose project's daemon the caller cannot prove: the caller rule refuses before the issue is read",
			Change: refusalPath("key", "NOPE-404"), Code: apicode.RunReportForbidden},
	},
	"PUT /api/v2/issues/{key}/steps/{id}/experiment": {
		{Name: "an experiment outside the daemon's rule for names", Change: refusalBody("experiment", "Not A Name"), Code: apicode.StepInput},
		{Name: "a variant without its experiment", Change: refusalBody("experiment", nil), Code: apicode.StepInput},
		{Name: "neither the experiment nor the variant", Change: refusalWithoutExperiment, Code: apicode.StepInput},
		{Name: "a writer other than the issue's daemon", Change: refusalBody("actor", map[string]any{"kind": "session", "id": core.LegionDaemonSessionPrefixForTest + "OTHER"}), Code: apicode.StepWriter},
		{Name: "an id whose record is a run of another issue", Change: refusalStepOfAnotherIssue, Code: apicode.StepOtherIssue},
	},
	"PUT /api/v2/issues/{key}/steps/{id}/commit-set": {
		{Name: "a start_commit that is no whole commit id", Change: refusalBody("start_commit", apitest.HeadX[:39]), Code: apicode.StepInput},
		{Name: "a fix_check of a run named a retro", Change: refusalBody("kind", "retro"), Code: apicode.StepInput},
		{Name: "a writer other than the issue's daemon", Change: refusalBody("actor", map[string]any{"kind": "session", "id": core.LegionDaemonSessionPrefixForTest + "OTHER"}), Code: apicode.StepWriter},
		{Name: "an id whose record is a run of another issue", Change: refusalStepOfAnotherIssue, Code: apicode.StepOtherIssue},
	},
	"GET /api/v2/handoffs": {
		{Name: "an empty id", Change: refusalQueryReplaced("ids", ","), Code: apicode.InvalidInput},
		{Name: "an id that is no uuid", Change: refusalQueryReplaced("ids", "not-a-uuid"), Code: apicode.InvalidInput},
		{Name: "an issue that does not exist", Change: refusalQueryReplaced("issue", "CORE-404"), Code: apicode.IssueNotFound},
	},
	"POST /api/v2/handoffs": {
		{Name: "a body past its byte bound", Change: refusalBody("body", strings.Repeat("a", contracts.DispatchHandoffBodyMax+1)), Code: apicode.CapExceededTooLarge},
		{Name: "a phase that is no slug", Change: refusalBody("phase", "Plan"), Code: apicode.InvalidInput},
		{Name: "an issue that does not exist", Change: refusalBody("issue", "CORE-404"), Code: apicode.IssueNotFound},
	},
	"GET /api/v2/issues/{key}/handoffs/bodies": {
		{Name: "an empty id", Change: refusalQueryReplaced("ids", ","), Code: apicode.InvalidQuery},
		{Name: "an id that is no uuid", Change: refusalQueryReplaced("ids", "not-a-uuid"), Code: apicode.HandoffIDInput},
	},
	"POST /api/v2/issues/{key}/handoffs": {
		{Name: "a body past its byte bound", Change: refusalBody("body", strings.Repeat("a", contracts.DispatchHandoffBodyMax+1)), Code: apicode.CapExceededTooLarge},
	},
	"GET /api/v2/projects/{key}/plans": {
		{Name: "a from that is not before its to", Change: refusalReversedWindow, Code: apicode.InvalidQuery},
	},
	"POST /api/v2/projects/{key}/legion-outages": {
		{Name: "an action that is neither join nor end", Change: refusalBody("action", "pause"), Code: apicode.InvalidBody},
		{Name: "a start error past its comment's block bound", Change: refusalBody("last_error", strings.Repeat("x", contracts.DispatchBlockUnits+1)), Code: apicode.CapExceeded},
		{Name: "a start error that holds an ask block", Change: refusalBody("last_error", "\n\n:::ask{urgency=\"med\"}\nWhich one?\n:::"), Code: apicode.DecisionBlockInBody},
		{Name: "a second end of an ended item", Change: refusalOutageEndedAgain, Code: apicode.IssueClosed},
	},
})

var _ = apitest.AppendRows(&callerWholeMounts, "callerWholeMounts", apitest.Itself, []string{
	// A full member who does not see the private project is told that it does not exist.
	"PUT /api/v1/projects/{key}/legion/daemon",
	"DELETE /api/v1/projects/{key}/legion/daemon",
	"PUT /api/v2/projects/{key}/legion/daemon",
	"DELETE /api/v2/projects/{key}/legion/daemon",
	// They admit the session that the request names, on its own token, and no other caller.
	"GET /api/internal/agents/{session_id}/task",
	"PUT /api/v2/agents/{session_id}/unsubscribe-requests/{event_id}/report",
	"GET /api/v2/issues/{key}/runs/{run}/launches/{number}",
	"PUT /api/v2/issues/{key}/runs/{run}/reports",
	"PUT /api/v2/issues/{key}/workflow/waits/{id}/acknowledgement",
})

var _ = everySettingsWriteByModule.Add("everySettingsWriteByModule", map[string]func(project string) []settingsWrite{
	"legion": func(project string) []settingsWrite {
		actor := settingsActor()
		v1 := "/api/v1/projects/" + project
		v2 := "/api/v2/projects/" + project
		return []settingsWrite{
			{"v1 legion daemon", http.MethodPut, v1 + "/legion/daemon", map[string]any{"state_url": "http://daemon.example:8080", "actor": actor}, http.StatusOK},
			{"v1 legion daemon removal", http.MethodDelete, v1 + "/legion/daemon", map[string]any{"actor": actor}, http.StatusNoContent},
			{"v2 legion daemon", http.MethodPut, v2 + "/legion/daemon", map[string]any{"state_url": "http://daemon.example:8081", "actor": actor}, http.StatusOK},
			{"v2 legion daemon removal", http.MethodDelete, v2 + "/legion/daemon", map[string]any{"actor": actor}, http.StatusNoContent},
		}
	},
})
