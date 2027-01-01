//go:build testhooks

package routes_test

import (
	"context"
	"net/http"
	"testing"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AppendRows(&callerWholeMounts, "callerWholeMounts", apitest.Itself, []string{
	// Another full member of the deployment is no owner of the project.
	"PUT /api/v2/projects/{key}/access",
	"PUT /api/v2/projects/{key}/access/persons/{email}",
	"DELETE /api/v2/projects/{key}/access/persons/{email}",
})

var _ = apitest.AddRows(routeCacheControls, "routeCacheControls", map[string]string{
	"GET /api/v2/projects/{key}/controller": "private, no-store",
})

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"POST /api/v2/projects": {
		{Name: "a key that is no project key", Change: refusalBody("key", "lower"), Code: apicode.InvalidProject},
	},
	"PATCH /api/v2/people/{email}": {
		{Name: "an invalid email", Change: refusalPath("email", "no-email"), Code: apicode.InvalidInput},
		{Name: "passkeys that is not null", Change: refusalBody("passkeys", []any{}), Code: apicode.InvalidInput},
		{Name: "no passkeys named", Change: refusalPersonWithoutChange, Code: apicode.InvalidInput},
	},
	"POST /api/v2/people/{email}/passkey-links": {
		{Name: "a link for an unlisted email", Change: refusalPath("email", "unlisted@example.com"), Code: apicode.PasskeyLinkNotInvited},
		{Name: "an invalid email", Change: refusalPath("email", "no-email"), Code: apicode.InvalidInput},
	},
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	// A link is shown once and names no node.
	"POST /api/v2/people/{email}/passkey-links": {postCall: noObject},
})

func refusalPersonWithoutChange(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	request.Body = map[string]any{}
	return request
}

var _ = controllerSettingsWritesByModule.Add("controllerSettingsWritesByModule", map[string]func(project string) []controllerSettingsWrite{
	"projects": func(project string) []controllerSettingsWrite {
		v2 := "/api/v2/projects/" + project
		const v2Project = "PATCH /api/v2/projects/{key} "
		return []controllerSettingsWrite{
			{settingsWrite{"v2 default assignee", http.MethodPatch, v2, map[string]any{"default_assignee": apitest.BrokerTestPerson}, http.StatusOK}, controllerNoSetup, v2Project + "default_assignee"},
			{settingsWrite{"v2 proven sessions on", http.MethodPatch, v2, map[string]any{"proven_sessions": true}, http.StatusOK}, controllerPersonSetup(http.MethodPatch, v2, map[string]any{"proven_sessions": false}, http.StatusOK), v2Project + "proven_sessions"},
			{settingsWrite{"v2 proven sessions off", http.MethodPatch, v2, map[string]any{"proven_sessions": false}, http.StatusOK}, controllerPersonSetup(http.MethodPatch, v2, map[string]any{"proven_sessions": true}, http.StatusOK), v2Project + "proven_sessions"},
		}
	},
})

var _ = everySettingsWriteByModule.Add("everySettingsWriteByModule", map[string]func(project string) []settingsWrite{
	"projects": func(project string) []settingsWrite {
		actor := settingsActor()
		v2 := "/api/v2/projects/" + project
		return []settingsWrite{
			{"v2 default assignee", http.MethodPatch, v2, map[string]any{"default_assignee": apitest.BrokerTestPerson, "actor": actor}, http.StatusOK},
			{"v2 default repository", http.MethodPatch, v2, map[string]any{"default_repository": "acme/gadgets", "actor": actor}, http.StatusOK},
			{"v2 proven sessions on", http.MethodPatch, v2, map[string]any{"proven_sessions": true, "actor": actor}, http.StatusOK},
			{"v2 proven sessions off", http.MethodPatch, v2, map[string]any{"proven_sessions": false, "actor": actor}, http.StatusOK},
		}
	},
})

var _ = callerRequestChanges.Add("callerRequestChanges", map[string]func(callerRequest) callerRequest{
	http.MethodPut + " /api/v2" + apiaccess.ProjectPrivacyAckPatternForTest: callerPrivacyReopened,
})

func callerPrivacyReopened(build callerRequest) callerRequest {
	return func(t *testing.T, w *callerWorld, m callerMount) func(t *testing.T) callerBuilt {
		made := build(t, w, m)
		return func(t *testing.T) callerBuilt {
			built := made(t)
			w.reopenPrivacyPreparation(t, built.target.project)
			return built
		}
	}
}

func (w *callerWorld) reopenPrivacyPreparation(t *testing.T, project string) {
	t.Helper()
	if _, err := w.database.Pool.Exec(context.Background(), `delete from project_privacy_preparations where project_key = $1 and state = 'committed'`, project); err != nil {
		t.Fatalf("take back each switch to private that closed the preparation of %s: %v", project, err)
	}
}

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/projects": {postCall: noObject},
})
