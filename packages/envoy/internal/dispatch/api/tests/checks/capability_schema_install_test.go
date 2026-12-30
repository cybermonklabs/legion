//go:build testhooks

package checks_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestACapabilityCheckTwoInstallsOvertakeAnswers503(t *testing.T) {
	useServedBlockSchema(t)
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

	schemas := []pmdoc.BlockSchema{
		pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1),
	}
	judged := make(chan struct{})
	var installing sync.WaitGroup
	installing.Go(func() {
		for at := 0; ; at++ {
			select {
			case <-judged:
				return
			default:
			}
			if err := pmdoc.Install(schemas[at%2]); err != nil {
				t.Errorf("install %d during the capability check: %v", at, err)
				return
			}
		}
	})
	overtaken := func() *httptest.ResponseRecorder {
		defer installing.Wait()
		defer close(judged)
		return testwait.Until(t, "two installs to overtake the read of the pinned version", func() (*httptest.ResponseRecorder, bool) {
			response := judge()
			return response, response.Code != http.StatusOK
		})
	}()
	apitest.RequireSchemaOvertook(t, "the capability check", overtaken, docs.ErrSchemaChangedDuringRead)
	apitest.RequireTaken(t, "the same capability check with no install", judge(), http.StatusOK)
}
