//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func projectScopedMissingProblem(t *testing.T, missing, existing *httptest.ResponseRecorder) string {
	t.Helper()
	if code, _ := testserver.RefusalOf(t, missing); missing.Code != http.StatusForbidden || code != apicode.ProjectScope.Name() {
		return fmt.Sprintf("a key of no project answered %d %s, want 403 %s", missing.Code, missing.Body.String(), apicode.ProjectScope.Name())
	}
	if existing.Code != missing.Code || existing.Body.String() != missing.Body.String() {
		return fmt.Sprintf("an existing key of another project answered %d %s, and a key of no project %d %s: the answers tell which keys exist",
			existing.Code, existing.Body.String(), missing.Code, missing.Body.String())
	}
	return ""
}
