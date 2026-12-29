//go:build testhooks

package routes_test

import (
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AddRows(routesNoSeedAnswers, "routesNoSeedAnswers", map[string]string{
	"GET /api/v2/repositories/{owner}/{repo}/app-installation": "a GitHub App private key",
	"GET /api/v1/me/github-account":                            "a verified browser principal, which a header identity never names",
	"GET /api/v2/me/github-account":                            "a verified browser principal, which a header identity never names",
})

var _ = apitest.AddRows(postCalls, "postCalls", map[string]postCall{
	"POST /api/v1/github/_test/age": noObject,
})

var _ = apitest.AddRows(routeProbeQueriesByModule, "routeProbeQueriesByModule", map[string]func(owned crossProject) map[string]string{
	"github": func(owned crossProject) map[string]string {
		return map[string]string{
			"GET /api/v1/repositories/{owner}/{repo}/snippet": url.Values{"blob": {"main/main.go"}, "from": {"1"}}.Encode(),
			"GET /api/v2/repositories/{owner}/{repo}/snippet": url.Values{"blob": {"main/main.go"}, "from": {"1"}}.Encode(),
		}
	},
})

var _ = apitest.AddRows(callerWriteRows, "callerWriteRows",
	callerHook("POST /api/v1/github/_test/age", func(t *testing.T, tour *testserver.RouteTour, pattern string) callerSend {
		if _, err := tour.Database.Pool.Exec(t.Context(), `
			insert into github_repository_visibility (repository, repository_id, visibility, generation, validated_at)
			values ('acme/widgets', 3130, 'PUBLIC', 1, now()) on conflict (repository) do nothing`); err != nil {
			t.Fatalf("record acme/widgets's visibility: %v", err)
		}
		return callerSend{target: pattern, body: map[string]any{"kind": "visibility", "repository": "acme/widgets", "github_user_id": "10", "age_ms": 1000}}
	}),
)
