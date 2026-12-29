//go:build testhooks

package routes_test

import (
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AddRows(postCalls, "postCalls", map[string]postCall{
	"POST /api/v1/github/_test/age": noObject,
})

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]tourRefusal{
	"GET /api/v2/repositories/{owner}/{repo}/app-installation": {
		{Name: "an owner that is no GitHub owner", Change: refusalPath("owner", "bad owner"), Code: apicode.InvalidRepository},
	},
	"GET /api/v2/repositories/{owner}/{repo}/snippet": {
		{Name: "an owner that is no GitHub owner", Change: refusalPath("owner", "bad owner"), Code: apicode.InvalidRepository},
		{Name: "a blob that climbs out of the repository", Change: refusalQuery("blob", "main/../main.go"), Code: apicode.InvalidQuery},
	},
})

var _ = routeProbeQueriesByModule.Add("routeProbeQueriesByModule", map[string]func(owned crossProject) map[string]string{
	"github": func(owned crossProject) map[string]string {
		return map[string]string{
			"GET /api/v1/repositories/{owner}/{repo}/snippet": url.Values{"blob": {"main/main.go"}, "from": {"1"}}.Encode(),
			"GET /api/v2/repositories/{owner}/{repo}/snippet": url.Values{"blob": {"main/main.go"}, "from": {"1"}}.Encode(),
		}
	},
})

var _ = callerWriteRows.Add("callerWriteRows",
	callerHook("POST /api/v1/github/_test/age", func(t *testing.T, tour *testserver.RouteTour, pattern string) callerSend {
		if _, err := tour.Database.Pool.Exec(t.Context(), `
			insert into github_repository_visibility (repository, repository_id, visibility, generation, validated_at)
			values ('acme/widgets', 3130, 'PUBLIC', 1, now()) on conflict (repository) do nothing`); err != nil {
			t.Fatalf("record acme/widgets's visibility: %v", err)
		}
		return callerSend{target: pattern, body: map[string]any{"kind": "visibility", "repository": "acme/widgets", "github_user_id": "10", "age_ms": 1000}}
	}),
)
