//go:build testhooks

package access_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/dashboard-builds":            "the builds of the page that the server hands out, no project's row",
	"GET /api/v2/limit-set":                   "the server's own setup, the same for every caller: no project's row",
	"GET /api/v2/me/push":                     "whether the caller's own browser takes pushes, no project's row",
	"GET /api/v2/request-keys/{key}/received": "how many bytes of the caller's own upload have arrived, no project's row",
	"GET /api/v2/server-processes":            "the processes that serve Dispatch, no project's row",
	"GET /api/v2/source-maps/{file}":          "a source map of the page that the server hands out, no project's row",
})
