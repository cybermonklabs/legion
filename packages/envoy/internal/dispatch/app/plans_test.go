//go:build testhooks

package app_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

// TestHumaReadsTheWriteOfAPlan sends a body that is no JSON, as the daemon that may write the plan. Only Huma's
// reader answers it INVALID_INPUT: the server's decoder answers INVALID_JSON.
func TestHumaReadsTheWriteOfAPlan(t *testing.T) {
	t.Parallel()
	if route := apptest.TableRoute(t, "PUT /api/v2/issues/{key}/plans/{id}"); !route.HumaReads {
		t.Error("the server's decoder reads the write of a plan, want Huma to")
	}
	forms := newScratchForms(t)
	response := httptest.NewRecorder()
	forms.operations.ServeHTTP(response, forms.build(t, scratchRequest{
		method: http.MethodPut, path: "/api/v2/issues/ACME-1/plans/6f1d1a52-7a0c-4d3c-9d5d-0f6f5f1f2a10", token: daemonOfACME, body: "{",
	}))
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"INVALID_INPUT"`) {
		t.Errorf("a body that is no JSON answered %d %s, want 400 INVALID_INPUT", response.Code, response.Body)
	}
}
