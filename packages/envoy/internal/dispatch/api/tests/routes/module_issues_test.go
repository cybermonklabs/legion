//go:build testhooks

package routes_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = apitest.AddRows(routesWithTheirOwnValidator, "routesWithTheirOwnValidator", map[string]bool{
	"GET /api/v2/issues/{key}/events": true,
})

var _ = apitest.AddRows(postCalls, "postCalls", map[string]postCall{
	"POST /api/v1/projects/{key}/delivery-rank": noObject,
	"POST /api/v1/delivery-rank":                noObject,
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/issues":                     {postCall: v1PostCall("POST /api/v1/issues")},
	"PATCH /api/v2/issues/{key}":              {postCall: v1PostCall("POST /api/v1/issues/{key}/status-change")},
	"POST /api/v2/issues/{key}/status-writes": {postCall: noObject},
	// The state differs from the one PATCH sets before it: a write that changes nothing posts no reason.
	"PUT /api/v2/issues/{key}/state": {postCall: postCall{succeeds: true, body: map[string]any{"state": "testing", "reason": "The change is ready to test."}}},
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
	"POST /api/v2/delivery-rank":                {postCall: noObject},
	"POST /api/v2/issues/{key}/handoffs":        {postCall: noObject},
	"POST /api/v2/projects/{key}/delivery-rank": {postCall: noObject},
})

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"DELETE /api/v2/issues/{key}/subscribers/{session_id}": {
		{Name: "a page that names its build and not the capability", Change: refusalHeader(contracts.DispatchWebBuildHeader, apitest.EarlierPageBuild), Code: apicode.EarlierPageRefused},
		{Name: "the shared token naming the session", Change: refusalUnprovenSession, Code: apicode.OAuthScopeRequired},
	},
	"PATCH /api/v2/issues/{key}": {
		{Name: "a status-change option beside ordinary patch fields",
			Change: refusalBody("include_children", true), Code: apicode.StatusChangeInput},
		{Name: "a preview blocked by an open child",
			Change: func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
				key := request.Path["key"]
				testserver.TourStatusChild(t, tour, apitest.TourIssue{Key: key})
				request.Body = map[string]any{"status": "done", "dry_run": true}
				return request
			}, Code: apicode.ParentStatusConflict},
		{Name: "a keyed status change with no credential", Change: refusalKeyedStatusChange, Code: apicode.NoIdentity},
		{Name: "a due_date that is no calendar day", Change: refusalBody("due_date", "2026-13-01"), Code: apicode.DueDateInput},
	},
	"POST /api/v2/issues/{key}/close": {
		{Name: "a personal token naming a session a broker token proved for another person", Change: refusalTokenNamingSessionOfAnotherPerson, Code: apicode.ActorSessionMismatch},
	},
	"GET /api/v2/issues": {
		{Name: "a page_token that does not decode", Change: refusalQuery("page_token", "not-a-valid-page-token"), Code: apicode.PageTokenInvalid},
		{Name: "offset=0 beside continuation=true", Change: refusalContinuationOffset, Code: apicode.PageTokenOffset},
		{Name: "a page_token with moved=true added", Change: refusalContinuationFilters("/issues"), Code: apicode.PageTokenFilters},
		{Name: "a page_token sent by another person", Change: refusalContinuationCaller("/issues"), Code: apicode.PageTokenCaller},
		{Name: "a page_token whose continuation expired", Change: refusalContinuationExpired("/issues"), Code: apicode.PageTokenExpired},
	},
	"GET /api/v2/projects/{key}/issues": {
		{Name: "a page_token that does not decode", Change: refusalQuery("page_token", "not-a-valid-page-token"), Code: apicode.PageTokenInvalid},
		{Name: "offset=0 beside continuation=true", Change: refusalContinuationOffset, Code: apicode.PageTokenOffset},
		{Name: "a page_token with moved=true added", Change: refusalContinuationFilters("/projects/{key}/issues"), Code: apicode.PageTokenFilters},
		{Name: "a page_token sent by another person", Change: refusalContinuationCaller("/projects/{key}/issues"), Code: apicode.PageTokenCaller},
		{Name: "a page_token whose continuation expired", Change: refusalContinuationExpired("/projects/{key}/issues"), Code: apicode.PageTokenExpired},
		{Name: "a q past 200 characters", Change: refusalQuery("q", strings.Repeat("a", 201)), Code: apicode.InvalidQuery},
	},
	"POST /api/v2/issues": {
		{Name: "a spec that is no Proof document", Change: refusalBody("spec", tourMarkdownRefused), Code: apicode.InvalidMarkdown},
		{Name: "a spec whose ask breaks its content rule", Change: refusalBody("spec", tourAskBlockBroken), Code: apicode.InvalidAskBlock},
		{Name: "a spec whose check breaks a rule of a check CI proves", Change: refusalBody("spec", tourCICheckBroken), Code: apicode.InvalidCICheck},
		{Name: "a token that names another project, into a private project it does not name", Change: refusalCreateInAPrivateProject, Code: apicode.NotFound},
		{Name: "a due_date that is no calendar day", Change: refusalBody("due_date", "2026-13-01"), Code: apicode.DueDateInput},
	},
	"GET /api/v2/issues/{key}/events": {
		{Name: "ids naming more than 50 events", Change: refusalQuery("ids", eventIDsPastCap()), Code: apicode.InvalidQuery},
		{Name: "exclude_types naming an unknown type", Change: refusalQuery("exclude_types", "not.a.type"), Code: apicode.InvalidQuery},
	},
	"POST /api/v2/issues/{key}/handoffs": {
		{Name: "a body past its byte bound", Change: refusalBody("body", strings.Repeat("a", contracts.DispatchHandoffBodyMax+1)), Code: apicode.CapExceededTooLarge},
	},
	"GET /api/v2/issues/{key}/subscribers": {
		{Name: "an after outside the order of session_id", Change: refusalQuery("after", "ses_tour"), Code: apicode.InvalidQuery},
	},
})

var _ = apitest.AppendRows(&callerDaemonMounts, "callerDaemonMounts", apitest.Itself, []string{
	"PUT /api/v2/issues/{key}/role-holder-session-set",
	"PUT /api/v2/issues/{key}/role-holder-set",
})

var _ = routeProbeQueriesByModule.Add("routeProbeQueriesByModule", map[string]func(owned crossProject) map[string]string{
	"issues": func(owned crossProject) map[string]string {
		return map[string]string{
			"GET /api/v2/events/pages": url.Values{"issue": {owned.issue}}.Encode(),
		}
	},
})

var _ = everySettingsWriteByModule.Add("everySettingsWriteByModule", map[string]func(project string) []settingsWrite{
	"issues": func(project string) []settingsWrite {
		actor := settingsActor()
		return []settingsWrite{
			{"v2 new-issue defaults", http.MethodPut, "/api/v2/settings/new-issue", map[string]any{"label": "", "session": "", "actor": actor}, http.StatusOK},
			{"v2 new-issue defaults removal", http.MethodDelete, "/api/v2/settings/new-issue", map[string]any{"actor": actor}, http.StatusNoContent},
		}
	},
})

var _ = callerWriteRows.Add("callerWriteRows",
	callerPlainHook("POST /api/v1/settings/new-issue/_test", map[string]any{"label": "", "session": ""}),
)

func refusalTokenNamingSessionOfAnotherPerson(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	request.As = testserver.TourBearer(tour.PersonToken)
	return refusalSessionOfAnotherPerson(t, tour, request)
}

func refusalCreateInAPrivateProject(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	body := maps.Clone(request.Body.(map[string]any))
	body["force"] = true
	request.Body = body
	testserver.MadePrivateUntilHeld(t, tour, body["project"].(string))
	caller := testserver.NewBrokerCaller(t)
	token := "a-tour-token-naming-another-project-" + uuid.NewString()
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Projects = []string{tour.Project(t)}
	tour.BrokerSays(token, answer)
	request.As = testserver.TourCaller{Token: token, Broker: caller}
	return request
}

func refusalContinuationOffset(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	request.Query = apitest.WithQueryValue(request.Query, "continuation", "true")
	request.Query = apitest.WithQueryValue(request.Query, "offset", "0")
	return request
}

func refusalContinuationToken(t *testing.T, tour *testserver.RouteTour, pattern string, request testserver.TourRequest) (testserver.TourRequest, uuid.UUID) {
	t.Helper()
	project := request.Path["key"]
	if project == "" {
		project = request.Query.Get("project")
	}
	tour.IssueIn(t, project)
	first := request
	first.Query = apitest.WithQueryValue(first.Query, "limit", "1")
	first.Query = apitest.WithQueryValue(first.Query, "continuation", "true")
	token, id := tour.ContinuedPageToken(t, pattern, first)
	request.Query = apitest.WithQueryValue(request.Query, "limit", "1")
	request.Query = apitest.WithQueryValue(request.Query, "page_token", token)
	return request, id
}

func refusalContinuationFilters(pattern string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		t.Helper()
		later, _ := refusalContinuationToken(t, tour, pattern, request)
		later.Query = apitest.WithQueryValue(later.Query, "moved", "true")
		return later
	}
}

func refusalContinuationCaller(pattern string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		t.Helper()
		later, _ := refusalContinuationToken(t, tour, pattern, request)
		later.As = testserver.TourPerson("bob")
		return later
	}
}

func refusalContinuationExpired(pattern string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		t.Helper()
		later, id := refusalContinuationToken(t, tour, pattern, request)
		apitest.ExpireContinuation(t, tour.Database, id)
		return later
	}
}
