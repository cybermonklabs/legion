//go:build testhooks

package routes_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AddRows(routeCacheControls, "routeCacheControls", map[string]string{
	"GET /api/v2/request-keys/{key}/received": "private, no-store",
})

var _ = callerWriteRows.Add("callerWriteRows",
	callerHook("POST /api/v1/issues/{key}/_test/events", func(t *testing.T, tour *testserver.RouteTour, pattern string) callerSend {
		return callerSend{target: strings.ReplaceAll(pattern, "{key}", tour.Issue(t).Key),
			body: map[string]any{"type": "artifact.restored", "payload": map[string]any{}}}
	}),
	callerPlainHook("POST /api/v1/database/_test/forget", nil),
	callerPlainHook("POST /api/v1/live/_test/disconnect", nil),
	callerPlainHook("POST /api/v1/live/_test/rotate", nil),
	callerPlainHook("POST /api/v1/writes/_test/slow", map[string]any{"method": "POST", "path": "/api/v1/issues", "delay_ms": 0}),
	callerPlainHook("POST /api/v1/writes/_test/conflicts", map[string]any{"method": "POST", "path": "/api/v1/no-such-write", "sqlstate": "40001", "attempts": 1, "place": "commit"}),
	callerHook("DELETE /api/v1/writes/_test/conflicts/{id}", func(_ *testing.T, _ *testserver.RouteTour, pattern string) callerSend {
		return callerSend{target: strings.ReplaceAll(pattern, "{id}", "no-such-conflict")}
	}),
)

var _ = callerRequestChanges.Add("callerRequestChanges", map[string]func(callerRequest) callerRequest{
	"GET /api/v1/request-keys/{key}/received": func(callerRequest) callerRequest { return callerReceived("/api/v1") },
	"GET /api/v2/request-keys/{key}/received": func(callerRequest) callerRequest { return callerReceived("/api/v2") },
})

func callerReceived(version string) callerRequest {
	return func(_ *testing.T, w *callerWorld, m callerMount) func(t *testing.T) callerBuilt {
		return w.readsBuild(m, func(t *testing.T) callerSend {
			return callerSend{method: http.MethodGet, target: version + "/request-keys/" + apitest.ReceivingRequestKey(t, w.Set, "caller-") + "/received"}
		})
	}
}

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/me/push-subscriptions": {postCall: noObject},
})
