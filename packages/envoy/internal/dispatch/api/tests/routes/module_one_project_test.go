//go:build testhooks

package routes_test

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

const (
	v2ProjectSource = "/api/v2/projects/{key}/sources/{owner}/{repo}"
	v2ProjectPerson = "/api/v2/projects/{key}/people/{email}"
)

var _ = apitest.AppendRows(&callerWholeMounts, "callerWholeMounts", apitest.Itself, []string{
	// Another full member of the deployment is no owner of the project.
	"PUT " + v2ProjectPerson,
	"DELETE " + v2ProjectPerson,
})

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"DELETE " + v2ProjectSource: {
		{Name: "a repo that is no GitHub name", Change: refusalPath("repo", "bad repo"), Code: apicode.SourceInput},
	},
	"PUT " + v2ProjectSource: {
		{Name: "a blank branch", Change: refusalBody("architecture", map[string]any{"branch": "  "}), Code: apicode.SourceInput},
		{Name: "neither part", Change: refusalBody("architecture", nil), Code: apicode.SourceInput},
	},
	"DELETE " + v2ProjectPerson: {
		{Name: "an email that names nobody", Change: refusalPath("email", "nobody"), Code: apicode.ProjectAccessInput},
	},
	"PUT " + v2ProjectPerson: {
		{Name: "an email that names nobody", Change: refusalPath("email", "nobody"), Code: apicode.ProjectAccessInput},
	},
})

var _ = controllerSettingsWritesByModule.Add("controllerSettingsWritesByModule", map[string]func(project string) []controllerSettingsWrite{
	"one project": func(project string) []controllerSettingsWrite {
		source := "/api/v2/projects/" + project + "/sources/legion/arch"
		both := map[string]any{"architecture": map[string]any{"branch": "main"}, "spec": map[string]any{"branch": "main"}}
		return []controllerSettingsWrite{
			{settingsWrite{"v2 source", http.MethodPut, source, both, http.StatusOK}, controllerNoSource(source), "PUT " + v2ProjectSource},
			{settingsWrite{"v2 source removal", http.MethodDelete, source, nil, http.StatusNoContent}, controllerPersonSetup(http.MethodPut, source, both, http.StatusOK), "DELETE " + v2ProjectSource},
		}
	},
})

var _ = everySettingsWriteByModule.Add("everySettingsWriteByModule", map[string]func(project string) []settingsWrite{
	"one project": func(project string) []settingsWrite {
		source := "/api/v2/projects/" + project + "/sources/legion/arch"
		both := map[string]any{"architecture": map[string]any{"branch": "main"}, "spec": map[string]any{"branch": "main"}, "actor": settingsActor()}
		return []settingsWrite{
			{"v2 source", http.MethodPut, source, both, http.StatusOK},
			{"v2 source removal", http.MethodDelete, source + "?session=" + settingsTokenSession, map[string]any{}, http.StatusNoContent},
		}
	},
})
