//go:build testhooks

package checks_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestACapabilityCheckTwoInstallsOvertakeAnswersAsACheckWithNone(t *testing.T) {
	uncreatable := pmdoc.BuiltSchemaVersion() + 1
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, uncreatable))
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreateTestIssue(t, handler, "TEST", "A result judged across two installs")
	apitest.CloseCheckDocument(t, handler, issue, apitest.TwoChecks)
	judge := func() string {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/me/capability-checks", map[string]any{
			"command": "dispatch_result", "targets": map[string]string{"issue": issue},
			"policy": map[string]any{
				"check": "dispatch://" + issue + "/artifact/verification-md#b-k1@v1", "verdict": "fail", "commit": apitest.HeadCommit,
			},
		}, "alice")
		apitest.RequireTaken(t, "the capability check", response, http.StatusOK)
		return response.Body.String()
	}
	want := judge()
	runs := apitest.InstallAtSchemaRun(t, pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, uncreatable))
	got := judge()
	if runs.Load() < 3 {
		t.Fatalf("the check read its pinned version %d times, want a third read after the second install", runs.Load())
	}
	if got != want {
		t.Errorf("the check two installs overtook answered\n  %s\nwant what a check with no install answers\n  %s", got, want)
	}
}
