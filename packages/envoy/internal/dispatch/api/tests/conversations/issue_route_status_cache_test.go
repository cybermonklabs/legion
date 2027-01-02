//go:build testhooks

package conversations_test

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
)

func heldRosterMux(t *testing.T, mux *http.ServeMux, deps core.Deps) (served *api.ServerForTest, calls *atomic.Int32, release func()) {
	t.Helper()
	listenerURL, calls, release := apitest.HeldRosterListener(t)
	deps.Clock = clocktest.Held()
	deps.Envoy = envoy.New(listenerURL, envoy.WithClock(deps.Clock))
	served = app.MountForTest(mux, t.Context(), deps)
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun
	return served, calls, release
}
