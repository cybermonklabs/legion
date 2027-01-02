//go:build testhooks

package callerfixture

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = callerRequestRows.Add("callerRequestRows", map[string]CallerRequest{
	http.MethodGet + " " + core.LiveSocketPatternForTest: func(_ *testing.T, w *CallerWorld, m CallerMount) func(t *testing.T) CallerBuilt {
		return w.ReadsBuild(m, func(*testing.T) CallerSend {
			return CallerSend{Method: http.MethodGet, Target: core.LiveSocketPatternForTest + "?" + contracts.LiveSocketWebBuildParam + "=dev"}
		})
	},
})

var _ = callerWriteRows.Add("callerWriteRows", map[string]CallerWrite{
	"POST /api/internal/ci/facts": func(_ *testing.T, _ *testserver.RouteTour) CallerSend {
		return CallerSend{Target: "/api/internal/ci/facts", Body: map[string]any{"repository": "example-org/example-repo",
			"workflow": ".github/workflows/envoy.yaml", "ref": "refs/heads/main", "run_id": 30000001, "run_attempt": 1}}
	},
	"PUT /api/internal/ci/censuses/{id}": func(_ *testing.T, _ *testserver.RouteTour) CallerSend {
		return CallerSend{Target: "/api/internal/ci/censuses/" + callerHostedCIRequest, Body: map[string]any{"version": 1, "scope": callerHostedCIScope}}
	},
})

var callerHostedCIScope = map[string]string{"repository": "example-org/example-repo", "workflow": ".github/workflows/envoy.yaml", "branch": "main", "event": "workflow_dispatch"}

const callerHostedCIRequest = "fedcba9876543210fedcba9876543210"
