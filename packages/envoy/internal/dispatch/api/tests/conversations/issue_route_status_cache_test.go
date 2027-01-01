//go:build testhooks

package conversations_test

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
)

func heldRosterMux(t *testing.T, mux *http.ServeMux, deps core.Deps) (served *api.ServerForTest, calls *atomic.Int32, release func()) {
	t.Helper()
	listenerURL, calls, release := apitest.HeldRosterListener(t)
	deps.Clock = clocktest.Held()
	deps.Envoy = envoy.New(listenerURL, envoy.WithClock(deps.Clock))
	served = api.RegisterForTest(mux, t.Context(), deps)
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun
	return served, calls, release
}
