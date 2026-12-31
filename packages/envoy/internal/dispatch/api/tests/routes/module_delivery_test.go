//go:build testhooks

package routes_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"GET /api/v2/merge-bot/groups": {
		{Name: "a day that is no date", Change: refusalQueryReplaced("day", "2026-13-07"), Code: apicode.InvalidQuery},
		{Name: "a repo that is no owner/name", Change: refusalQueryReplaced("repo", "cybermonklabs"), Code: apicode.InvalidRepository},
	},
	"GET /api/v2/merge-window/tail": {
		{Name: "a repo that is no owner/name", Change: refusalQueryReplaced("repo", "cybermonklabs"), Code: apicode.InvalidRepository},
		{Name: "a repo the merge window does not serve", Change: refusalQueryReplaced("repo", "another/repo"), Code: apicode.NotFound},
	},
	"GET /api/v2/repositories/{owner}/{repo}/forward-merge": {
		{Name: "an owner that is no GitHub owner", Change: refusalPath("owner", "bad owner"), Code: apicode.InvalidRepository},
		{Name: "a from commit that is no full SHA", Change: refusalQueryReplaced("from", "not-a-sha"), Code: apicode.InvalidQuery},
	},
})

var _ = routeProbeQueriesByModule.Add("routeProbeQueriesByModule", map[string]func(owned crossProject) map[string]string{
	"delivery": func(owned crossProject) map[string]string {
		return map[string]string{
			"GET /api/v2/merge-bot/staging":     url.Values{"repo": {"acme/widgets"}, "day": {"2026-12-07"}}.Encode(),
			"GET /api/v2/merge-bot/tree-checks": url.Values{"repo": {"acme/widgets"}, "day": {"2026-12-07"}}.Encode(),
			"GET /api/v2/merge-bot/journal":     url.Values{"repo": {"acme/widgets"}, "day": {"2026-12-07"}}.Encode(),
			"GET /api/v2/repositories/{owner}/{repo}/forward-merge": url.Values{
				"base": {"main"},
				"from": {"1111111111111111111111111111111111111111"},
				"to":   {"2222222222222222222222222222222222222222"},
			}.Encode(),
			"GET /api/v2/merge-window/decisions": url.Values{"repo": {"acme/widgets"}, "day": {"2026-12-07"}}.Encode(),
			"GET /api/v2/merge-window/labels":    url.Values{"repo": {"acme/widgets"}, "day": {"2026-12-07"}}.Encode(),
			"GET /api/v2/merge-window/tail":      url.Values{"repo": {"acme/widgets"}}.Encode(),
		}
	},
})

var _ = everySettingsWriteByModule.Add("everySettingsWriteByModule", map[string]func(project string) []settingsWrite{
	"delivery": func(project string) []settingsWrite {
		actor := settingsActor()
		delivery := map[string]any{
			"deploy_repo": "legion/arch", "deploy_workflow_path": ".github/workflows/deploy.yaml",
			"production_job_names": []string{"deploy"}, "pr_checks_workflow_path": ".github/workflows/ci.yaml",
			"population_authors": []string{apitest.BrokerTestPerson}, "actor": actor,
		}
		return []settingsWrite{
			{"v2 delivery settings", http.MethodPut, "/api/v2/settings/delivery", delivery, http.StatusOK},
		}
	},
})

var _ = callerWriteRows.Add("callerWriteRows", map[string]callerWrite{
	"PUT /api/v2/settings/delivery": func(*testing.T, *testserver.RouteTour) callerSend {
		return callerSend{target: "/api/v2/settings/delivery", body: callerDeliveryBody()}
	},
})

func callerDeliveryBody() map[string]any {
	return map[string]any{
		"deploy_repo": callerArchRepo, "deploy_workflow_path": ".github/workflows/deploy.yml",
		"production_job_names": []string{"release"}, "pr_checks_workflow_path": ".github/workflows/pr-checks.yml",
		"population_authors": []string{"octocat"},
	}
}
