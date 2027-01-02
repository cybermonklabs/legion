//go:build testhooks

package callerfixture

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
)

var _ = callerWriteRows.Add("callerWriteRows",
	callerHook("POST /api/v1/issues/{key}/_test/events", func(t *testing.T, tour *testserver.RouteTour, pattern string) CallerSend {
		return CallerSend{Target: strings.ReplaceAll(pattern, "{key}", tour.Issue(t).Key),
			Body: map[string]any{"type": "artifact.restored", "payload": map[string]any{}}}
	}),
	callerPlainHook("POST /api/v1/database/_test/forget", nil),
	callerPlainHook("POST /api/v1/live/_test/disconnect", nil),
	callerPlainHook("POST /api/v1/live/_test/rotate", nil),
	callerPlainHook("POST /api/v1/writes/_test/slow", map[string]any{"method": "POST", "path": "/api/v1/issues", "delay_ms": 0}),
	callerPlainHook("POST /api/v1/writes/_test/conflicts", map[string]any{"method": "POST", "path": "/api/v1/no-such-write", "sqlstate": "40001", "attempts": 1, "place": "commit"}),
	callerHook("DELETE /api/v1/writes/_test/conflicts/{id}", func(_ *testing.T, _ *testserver.RouteTour, pattern string) CallerSend {
		return CallerSend{Target: strings.ReplaceAll(pattern, "{id}", "no-such-conflict")}
	}),
	map[string]CallerWrite{
		"POST /api/internal/rum/forward": func(*testing.T, *testserver.RouteTour) CallerSend {
			return CallerSend{
				Target: "/api/internal/rum/forward?ddforward=" + url.QueryEscape(platform.RUMIntakePath+"?ddsource=browser"),
				Raw:    []byte("a batch of the browser's RUM library"), ContentType: "text/plain;charset=UTF-8",
			}
		},
	},
)

var _ = callerRequestChanges.Add("callerRequestChanges", map[string]func(CallerRequest) CallerRequest{
	"GET /api/v1/request-keys/{key}/received": func(CallerRequest) CallerRequest { return callerReceived("/api/v1") },
	"GET /api/v2/request-keys/{key}/received": func(CallerRequest) CallerRequest { return callerReceived("/api/v2") },
})

func callerReceived(version string) CallerRequest {
	return func(_ *testing.T, w *CallerWorld, m CallerMount) func(t *testing.T) CallerBuilt {
		return w.ReadsBuild(m, func(t *testing.T) CallerSend {
			return CallerSend{Method: http.MethodGet, Target: version + "/request-keys/" + apitest.ReceivingRequestKey(t, w.Set, "caller-") + "/received"}
		})
	}
}
