//go:build testhooks

package routes_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AddRows(routeCacheControls, "routeCacheControls", map[string]string{
	"GET /api/v2/request-keys/{key}/received": "private, no-store",
})

var _ = apitest.AddRows(postCalls, "postCalls", map[string]postCall{
	"POST /api/v1/live/_test/disconnect":     noObject,
	"POST /api/v1/live/_test/rotate":         noObject,
	"POST /api/v1/issues/{key}/_test/events": noObject,
	"POST /api/v1/writes/_test/slow":         noObject,
})

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]tourRefusal{
	"GET /api/v2/source-maps/{file}": {
		{Name: "a name that is no chunk's map", Change: refusalPath("file", "index-tour.js"), Code: apicode.SourceMapNotFound},
	},
})

var _ = callerWriteRows.Add("callerWriteRows",
	callerHook("POST /api/v1/issues/{key}/_test/events", func(t *testing.T, tour *testserver.RouteTour, pattern string) callerSend {
		return callerSend{target: strings.ReplaceAll(pattern, "{key}", tour.Issue(t).Key),
			body: map[string]any{"type": "artifact.restored", "payload": map[string]any{}}}
	}),
	callerPlainHook("POST /api/v1/live/_test/disconnect", nil),
	callerPlainHook("POST /api/v1/live/_test/rotate", nil),
	callerPlainHook("POST /api/v1/writes/_test/slow", map[string]any{"method": "POST", "path": "/api/v1/issues", "delay_ms": 0}),
)

var _ = callerRequestChanges.Add("callerRequestChanges", map[string]func(callerRequest) callerRequest{
	"GET /api/v1/request-keys/{key}/received": func(callerRequest) callerRequest { return callerReceived("/api/v1") },
	"GET /api/v2/request-keys/{key}/received": func(callerRequest) callerRequest { return callerReceived("/api/v2") },
})

func callerReceived(version string) callerRequest {
	return func(_ *testing.T, w *callerWorld, m callerMount) func(t *testing.T) callerBuilt {
		return w.readsBuild(m, func(t *testing.T) callerSend {
			return callerSend{method: http.MethodGet, target: version + "/request-keys/" + testserver.ReceivingRequestKey(t, w.served, "caller-") + "/received"}
		})
	}
}
