//go:build testhooks

package routes_test

import (
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AddRows(routesNoSeedAnswers, "routesNoSeedAnswers", map[string]string{
	"GET /api/v2/merge-bot/groups": "the required repo/day query, which routeProbeQueries omits, so this probe never reaches the recorded-group read",
	"GET /api/v2/merge-bot/shadow": "the required repo/day query, which routeProbeQueries omits, so this probe never reaches the records or GitHub reads",
})

var _ = apitest.AddRows(routeProbeQueriesByModule, "routeProbeQueriesByModule", map[string]func(owned crossProject) map[string]string{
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
		}
	},
})

var _ = apitest.AddRows(callerWriteRows, "callerWriteRows", map[string]callerWrite{
	"PUT /api/v1/settings/delivery": func(*testing.T, *testserver.RouteTour) callerSend {
		return callerSend{target: "/api/v1/settings/delivery", body: callerDeliveryBody()}
	},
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
