//go:build testhooks

package access_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/usecases"
)

// The routes are v2 only and must neither replay answers from the person-wide cache
// nor accept a session selector in the query.
func TestSessionMoveRoutesKeepOutOfTheResponseCache(t *testing.T) {
	wanted := map[string]bool{
		"/api/v2/session-moves":         false,
		"/api/v2/session-moves/consume": false,
		"/api/v2/session-moves/assign":  false,
	}
	for _, route := range api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}})) {
		if _, wantedRoute := wanted[route.Pattern]; wantedRoute && route.Method == http.MethodPost && route.Version == core.ApiV2ForTest {
			wanted[route.Pattern] = true
			if usecases.KeyedMethodForTest(route) {
				t.Errorf("POST %s would use the person-wide request key cache", route.Pattern)
			}
			if !route.NoSession {
				t.Errorf("POST %s would accept a session selector", route.Pattern)
			}
		}
	}
	for path, found := range wanted {
		if !found {
			t.Errorf("POST %s is not mounted", path)
		}
	}
}
