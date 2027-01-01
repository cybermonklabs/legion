//go:build testhooks

package routes_test

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"DELETE /api/v2/projects/{key}/architecture-sources/{owner}/{repo}": {
		{Name: "a repo that is no GitHub name", Change: refusalPath("repo", "bad repo"), Code: apicode.SourceInput},
	},
	"PUT /api/v2/projects/{key}/architecture-sources/{owner}/{repo}": {
		{Name: "a blank branch", Change: refusalBody("branch", "  "), Code: apicode.SourceInput},
	},
})

var _ = controllerSettingsWritesByModule.Add("controllerSettingsWritesByModule", map[string]func(project string) []controllerSettingsWrite{
	"architecture": func(project string) []controllerSettingsWrite {
		v2 := "/api/v2/projects/" + project
		branch := map[string]any{"branch": "main"}
		const v2Source = "/api/v2/projects/{key}/architecture-sources/{owner}/{repo}"
		return []controllerSettingsWrite{
			{settingsWrite{"v2 architecture source", http.MethodPut, v2 + "/architecture-sources/legion/arch", branch, http.StatusOK}, controllerNoSource(v2 + "/architecture-sources/legion/arch"), "PUT " + v2Source},
			{settingsWrite{"v2 architecture source removal", http.MethodDelete, v2 + "/architecture-sources/legion/arch", nil, http.StatusNoContent}, controllerPersonSetup(http.MethodPut, v2+"/architecture-sources/legion/arch", branch, http.StatusOK), "DELETE " + v2Source},
		}
	},
})

var _ = everySettingsWriteByModule.Add("everySettingsWriteByModule", map[string]func(project string) []settingsWrite{
	"architecture": func(project string) []settingsWrite {
		actor := settingsActor()
		v2 := "/api/v2/projects/" + project
		return []settingsWrite{
			{"v2 architecture source", http.MethodPut, v2 + "/architecture-sources/legion/arch", map[string]any{"branch": "main", "actor": actor}, http.StatusOK},
			{"v2 architecture source removal", http.MethodDelete, v2 + "/architecture-sources/legion/arch", map[string]any{"actor": actor}, http.StatusNoContent},
		}
	},
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/projects/{key}/architecture-syncs": {postCall: noObject},
})
