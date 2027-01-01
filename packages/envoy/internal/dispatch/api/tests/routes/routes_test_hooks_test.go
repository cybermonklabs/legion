//go:build testhooks

package routes_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestDatabaseForgetIsAuthenticatedAndTestOnly(t *testing.T) {
	t.Parallel()
	disabled, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	enabled, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: true})
	for _, path := range []string{"/api/v1/database/_test/forget", "/api/v2/_test/database/forget"} {
		if got := apitest.DispatchRequest(t, disabled, http.MethodPost, path, nil, "alice"); got.Code != http.StatusNotFound {
			t.Errorf("disabled %s returned %d: %s", path, got.Code, got.Body)
		}
		if got := apitest.DispatchRequest(t, enabled, http.MethodPost, path, nil, ""); got.Code != http.StatusUnauthorized {
			t.Errorf("unauthenticated %s returned %d: %s", path, got.Code, got.Body)
		}
		if got := apitest.DispatchRequest(t, enabled, http.MethodPost, path, nil, "alice"); got.Code != http.StatusOK {
			t.Errorf("enabled %s returned %d: %s", path, got.Code, got.Body)
		}
	}
}
