//go:build testhooks

package routes_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/github/githubtest"
)

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"GET /api/v2/repositories/{owner}/{repo}/app-installation": {
		{Name: "an owner that is no GitHub owner", Change: refusalPath("owner", "bad owner"), Code: apicode.InvalidRepository},
	},
	"GET /api/v2/repositories/{owner}/{repo}/snippet": {
		{Name: "an owner that is no GitHub owner", Change: refusalPath("owner", "bad owner"), Code: apicode.InvalidRepository},
		{Name: "a blob that climbs out of the repository", Change: refusalQuery("blob", "main/../main.go"), Code: apicode.InvalidQuery},
	},
	"GET /api/v2/snippets": {
		{Name: "a repo that is no owner/name", Change: refusalQueryReplaced("repo", "tour"), Code: apicode.InvalidRepository},
		{Name: "a blob that climbs out of the repository", Change: refusalQueryReplaced("blob", "main/../main.go"), Code: apicode.InvalidQuery},
	},
})

var _ = callerWriteRows.Add("callerWriteRows",
	callerHook("POST /api/v1/github/_test/age", func(t *testing.T, tour *testserver.RouteTour, pattern string) callerSend {
		githubtest.EnsurePublic(t, tour.Database.Pool, "acme/widgets", 3130, 1)
		return callerSend{target: pattern, body: map[string]any{"kind": "visibility", "repository": "acme/widgets", "github_user_id": "10", "age_ms": 1000}}
	}),
)
