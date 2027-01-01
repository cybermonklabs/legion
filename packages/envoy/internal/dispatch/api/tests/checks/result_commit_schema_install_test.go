//go:build testhooks

package checks_test

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
)

// GitHub says that the repository does not hold the commit, and answers nothing after that. The
// second run of the write is judged by that first answer.
//
//nolint:paralleltest // it installs a process-wide block schema.
func TestAResultAnInstallOvertakesKeepsWhatGitHubSaidOfItsCommit(t *testing.T) {
	const repo = "acme/widgets"
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	installed := pmdoctest.CalloutKindCreatableSince(t, 1)
	var reads atomic.Int32
	options := testserver.ResultsGitHubOptions(t, map[string]bool{repo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" },
		apitest.GitHubRoute{Pattern: "GET /repos/" + repo + "/commits/" + apitest.NearHeadCommit, Handler: func(w http.ResponseWriter, _ *http.Request) {
			if reads.Add(1) > 1 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = fmt.Fprintf(w, `{"message":"No commit found for SHA: %s"}`, apitest.NearHeadCommit)
		}})
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	issue := testserver.IssueInRepository(t, handler, "RESQ", repo, "Unknown commit")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)
	runs := 0
	*api.ServerDecodedWriteSteppedForTest(served) = func() {
		if runs++; runs == 1 {
			if err := pmdoc.Install(installed); err != nil {
				t.Errorf("install after the first run of the write: %v", err)
			}
		}
	}
	refused := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.NearHeadCommit, nil))
	*api.ServerDecodedWriteSteppedForTest(served) = nil
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "RESULT_COMMIT_UNKNOWN" {
		t.Fatalf("the result = %d %s, want 400 RESULT_COMMIT_UNKNOWN", refused.Code, refused.Body.String())
	}
	if runs != 2 || reads.Load() != 1 {
		t.Errorf("the write ran %d times and read the commit %d times, want two runs and one read", runs, reads.Load())
	}
	if stored := apitest.CountRows(t, database, `select count(*) from check_results`); stored != 0 {
		t.Errorf("%d results are stored, want none", stored)
	}
}
