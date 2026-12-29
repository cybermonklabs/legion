//go:build testhooks

package routes_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = apitest.AddRows(routesNoSeedAnswers, "routesNoSeedAnswers", map[string]string{
	"GET /api/v2/projects/{key}/exclusion-roster": "a configured read-only broker service, which the probe's person is not",
	"GET /api/v1/members":                         "an administrator (DISPATCH_ADMINS), which the probe's person is not",
	"GET /api/v2/members":                         "an administrator (DISPATCH_ADMINS), which the probe's person is not",
	"GET /api/v1/access/person":                   "a verified service-account token that DISPATCH_ACCESS_ACCOUNTS names, which the probe's person is not",
	"GET /api/v2/access/person":                   "a verified service-account token that DISPATCH_ACCESS_ACCOUNTS names, which the probe's person is not",
	"GET /api/v1/projects/{key}/membership":       "a verified service-account token that DISPATCH_ACCESS_ACCOUNTS names, which the probe's person is not",
	"GET /api/v2/projects/{key}/membership":       "a verified service-account token that DISPATCH_ACCESS_ACCOUNTS names, which the probe's person is not",
	"GET /api/v1/projects/{key}/privacy-state":    "a listed privacy store, which the probe's person is not",
	"GET /api/v2/projects/{key}/privacy-state":    "a listed privacy store, which the probe's person is not",
})

var _ = apitest.AddRows(routeCacheControls, "routeCacheControls", map[string]string{
	"GET /api/v2/projects/{key}/controller": "private, no-store",
})

var _ = apitest.AddRows(controllerSettingsWritesByModule, "controllerSettingsWritesByModule", map[string]func(project string) []controllerSettingsWrite{
	"projects": func(project string) []controllerSettingsWrite {
		v1 := "/api/v1/projects/" + project
		v2 := "/api/v2/projects/" + project
		const v2Project = "PATCH /api/v2/projects/{key} "
		return []controllerSettingsWrite{
			{settingsWrite{"v2 default assignee", http.MethodPatch, v2, map[string]any{"default_assignee": apitest.BrokerTestPerson}, http.StatusOK}, controllerNoSetup, v2Project + "default_assignee"},
			{settingsWrite{"v2 proven sessions on", http.MethodPatch, v2, map[string]any{"proven_sessions": true}, http.StatusOK}, controllerPersonSetup(http.MethodDelete, v1+"/proven-sessions", nil, http.StatusOK), v2Project + "proven_sessions"},
			{settingsWrite{"v2 proven sessions off", http.MethodPatch, v2, map[string]any{"proven_sessions": false}, http.StatusOK}, controllerPersonSetup(http.MethodPut, v1+"/proven-sessions", nil, http.StatusOK), v2Project + "proven_sessions"},
		}
	},
})

var _ = apitest.AddRows(callerRequestChanges, "callerRequestChanges", map[string]func(callerRequest) callerRequest{
	http.MethodPut + " /api/v1" + core.ProjectPrivacyAckPatternForTest: callerPrivacyReopened,
	http.MethodPut + " /api/v2" + core.ProjectPrivacyAckPatternForTest: callerPrivacyReopened,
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
