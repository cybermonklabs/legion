//go:build testhooks

package app_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestHumaReadsTheWriteOfAPlan sends a body that is no JSON. Only Huma's reader answers it INVALID_INPUT: the
// server's decoder answers INVALID_JSON.
func TestHumaReadsTheWriteOfAPlan(t *testing.T) {
	t.Parallel()
	if route := apptest.TableRoute(t, "PUT /api/v2/issues/{key}/plans/{id}"); !route.HumaReads {
		t.Error("the server's decoder reads the write of a plan, want Huma to")
	}
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee, visibility) values ('ACME', 'Acme', 'bob', 'public')`); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/api/v2/issues/ACME-1/plans/6f1d1a52-7a0c-4d3c-9d5d-0f6f5f1f2a10", strings.NewReader("{"))
	request.Header.Set(identity.UserHeader, "alice")
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	apptest.New(t, apptest.WithDatabase(database)).Mux.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"INVALID_INPUT"`) {
		t.Errorf("a body that is no JSON answered %d %s, want 400 INVALID_INPUT", response.Code, response.Body)
	}
}
