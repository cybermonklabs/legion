package api

import (
	"net/http"
	"testing"
)

func TestDatabaseForgetIsAuthenticatedAndTestOnly(t *testing.T) {
	t.Parallel()
	disabled, _, _ := newTestServer(t, testServerOptions{})
	enabled, _, _ := newTestServer(t, testServerOptions{testHooks: true})
	for _, path := range []string{"/api/v1/database/_test/forget", "/api/v2/_test/database/forget"} {
		if got := dispatchRequest(t, disabled, http.MethodPost, path, nil, "alice"); got.Code != http.StatusNotFound {
			t.Errorf("disabled %s returned %d: %s", path, got.Code, got.Body)
		}
		if got := dispatchRequest(t, enabled, http.MethodPost, path, nil, ""); got.Code != http.StatusUnauthorized {
			t.Errorf("unauthenticated %s returned %d: %s", path, got.Code, got.Body)
		}
		if got := dispatchRequest(t, enabled, http.MethodPost, path, nil, "alice"); got.Code != http.StatusOK {
			t.Errorf("enabled %s returned %d: %s", path, got.Code, got.Body)
		}
	}
}
