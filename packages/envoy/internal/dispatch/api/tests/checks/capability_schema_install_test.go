//go:build testhooks

package checks_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestACapabilityCheckTwoInstallsOvertakeAnswers503(t *testing.T) {
	apitest.UseServedBlockSchema(t)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreateTestIssue(t, handler, "TEST", "A result judged across two installs")
	apitest.CloseCheckDocument(t, handler, issue, apitest.TwoChecks+strings.Repeat("\nA line of the plan.\n", 2000))
	judge := func() *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/me/capability-checks", map[string]any{
			"command": "dispatch_result", "targets": map[string]string{"issue": issue},
			"policy": map[string]any{
				"check": "dispatch://" + issue + "/artifact/verification-md#b-k1@v1", "verdict": "fail", "commit": apitest.HeadCommit,
			},
		}, "alice")
	}
	apitest.RequireTaken(t, "the capability check with no install", judge(), http.StatusOK)

	overtaken := apitest.WhileSchemasInstall(t, func() *httptest.ResponseRecorder {
		return testwait.Until(t, "two installs to overtake the read of the pinned version", func() (*httptest.ResponseRecorder, bool) {
			response := judge()
			return response, response.Code != http.StatusOK
		})
	})
	apitest.RequireSchemaOvertook(t, "the capability check", overtaken, docs.ErrSchemaChangedDuringRead)
	apitest.RequireTaken(t, "the same capability check with no install", judge(), http.StatusOK)
}
