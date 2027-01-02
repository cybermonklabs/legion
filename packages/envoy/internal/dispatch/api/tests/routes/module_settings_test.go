//go:build testhooks

package routes_test

import (
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AddRows(filteredSights, "filteredSights", map[string]string{
	"GET /api/v2/settings": "it leaves out the session that they may not write to, and names the parts that their credential may not read",
})

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"PATCH /api/v2/settings": {
		{Name: "a label longer than an issue's", Change: refusalBody("new_issue", map[string]any{"label": strings.Repeat("x", contracts.IssueLabelMax+1), "session": ""}), Code: apicode.InvalidInput},
		{Name: "new-issue defaults with no session", Change: refusalBody("new_issue", map[string]any{"label": "tour"}), Code: apicode.InvalidInput},
	},
})

var _ = everySettingsWriteByModule.Add("everySettingsWriteByModule", map[string]func(project string) []settingsWrite{
	"settings": func(string) []settingsWrite {
		return []settingsWrite{
			{"v2 settings", http.MethodPatch, "/api/v2/settings", map[string]any{"new_issue": map[string]any{"label": "", "session": ""}, "actor": settingsActor()}, http.StatusOK},
		}
	},
})
