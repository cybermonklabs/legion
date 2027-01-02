//go:build testhooks

package app_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

// TestHumaReadsEachCallOfEarlierWork sends each of these calls a body that is no JSON, as the daemon that may make
// it. Only Huma's reader answers it INVALID_INPUT: the server's decoder answers INVALID_JSON.
func TestHumaReadsEachCallOfEarlierWork(t *testing.T) {
	t.Parallel()
	forms := newScratchForms(t)
	for _, call := range []string{
		"PUT /issues/{key}/workflow/import",
		"PUT /issues/{key}/workflow/import/continuation",
		"POST /issues/{key}/workflow/prepared-pull-check",
		"PUT /issues/{key}/steps/{id}",
		"PUT /issues/{key}/steps/{id}/commit-set",
		"PUT /issues/{key}/steps/{id}/experiment",
		"PUT /issues/{key}/steps/{id}/rating",
	} {
		t.Run(call, func(t *testing.T) {
			method, path, _ := strings.Cut(call, " ")
			if route := apptest.TableRoute(t, method+" /api/v2"+path); !route.HumaReads {
				t.Errorf("the server's decoder reads the requests to %s, want Huma to", call)
			}
			path = strings.NewReplacer("{key}", "ACME-1", "{id}", "6f1d1a52-7a0c-4d3c-9d5d-0f6f5f1f2a10").Replace(path)
			response := httptest.NewRecorder()
			forms.operations.ServeHTTP(response, forms.build(t, scratchRequest{
				method: method, path: "/api/v2" + path, token: daemonOfACME, body: "{",
			}))
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"INVALID_INPUT"`) {
				t.Errorf("a body that is no JSON answered %d %s, want 400 INVALID_INPUT", response.Code, response.Body)
			}
		})
	}
}
