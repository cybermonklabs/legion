//go:build testhooks

package routes_test

import (
	"maps"
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AddRows(routesWithTheirOwnValidator, "routesWithTheirOwnValidator", map[string]bool{
	"GET /api/v2/issues/{key}/events": true,
})

var _ = apitest.AddRows(postCalls, "postCalls", map[string]postCall{
	"POST /api/v1/projects/{key}/delivery-rank": noObject,
	"POST /api/v1/delivery-rank":                noObject,
	"POST /api/v1/settings/new-issue/_test":     noObject,
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]v2CreateCall{
	"POST /api/v2/issues":                     {postCall: v1PostCall("POST /api/v1/issues")},
	"PATCH /api/v2/issues/{key}":              {postCall: v1PostCall("POST /api/v1/issues/{key}/status-change")},
	"POST /api/v2/issues/{key}/status-writes": {postCall: noObject},
})

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]tourRefusal{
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
	"POST /api/v2/issues": {
		{Name: "a spec that is no Proof document", Change: refusalBody("spec", tourMarkdownRefused), Code: apicode.InvalidMarkdown},
		{Name: "a spec whose ask breaks its content rule", Change: refusalBody("spec", tourAskBlockBroken), Code: apicode.InvalidAskBlock},
		{Name: "a spec whose check breaks a rule of a check CI proves", Change: refusalBody("spec", tourCICheckBroken), Code: apicode.InvalidCICheck},
		{Name: "a token that names another project, into a private project it does not name", Change: refusalCreateInAPrivateProject, Code: apicode.NotFound},
		{Name: "a due_date that is no calendar day", Change: refusalBody("due_date", "2026-13-01"), Code: apicode.DueDateInput},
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
			{"v1 new-issue defaults", http.MethodPut, "/api/v1/settings/new-issue", map[string]any{"label": "", "session": "", "actor": actor}, http.StatusOK},
			{"v1 new-issue defaults removal", http.MethodDelete, "/api/v1/settings/new-issue", map[string]any{"actor": actor}, http.StatusNoContent},
			{"v2 new-issue defaults", http.MethodPut, "/api/v2/settings/new-issue", map[string]any{"label": "", "session": "", "actor": actor}, http.StatusOK},
			{"v2 new-issue defaults removal", http.MethodDelete, "/api/v2/settings/new-issue", map[string]any{"actor": actor}, http.StatusNoContent},
		}
	},
})

var _ = callerWriteRows.Add("callerWriteRows",
	callerPlainHook("POST /api/v1/settings/new-issue/_test", map[string]any{"label": "", "session": ""}),
)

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
