//go:build testhooks

package issues_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

// TestARefillAnotherServerStoredAnswersRefilling: a refill another server met and stored reaches
// each read that judges the listener's roster on this server as the refill it was: 503
// ENVOY_REFILLING with the listener's own Retry-After. The stored error is no *envoy.RefillingError,
// so each such read hands the writer one built from the stored Retry-After.
func TestARefillAnotherServerStoredAnswersRefilling(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Set("ses-sre", "sre")
	roster.Refilling.Store(true)
	handler, _, served := testserver.CachedRouteStatusServer(t, roster)
	rosters := api.ServerRostersForTest(served)
	*core.RosterCacheTtlForTest(rosters), *core.RosterCacheSilenceTTLForTest(rosters) = apitest.PastTheRun, apitest.PastTheRun
	other, _ := secondRouteStatusServer(t, served)
	key := apitest.RoutedIssueKey(t, handler, "role:sre")
	requireReach(t, handler, key, "unknown", "", "refilling")

	for _, target := range []string{"/api/v2/agents", "/api/v2/issues?route_status=live"} {
		testserver.RequireEnvoyRefilling(t, apptest.ReadOnlyTable(), target, apitest.DispatchRequest(t, other, http.MethodGet, target, nil, "alice"), "7")
	}
}
