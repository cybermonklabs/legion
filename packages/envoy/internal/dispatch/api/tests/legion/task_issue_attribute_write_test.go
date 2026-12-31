//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func TestThisBuildWritesATasksIssueIntoAPlanThatHoldsNone(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreatePlainIssue(t, handler, "ACME")
	if child := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{"project": "ACME", "title": "Build the parser"}, "alice"); child.Code != http.StatusCreated {
		t.Fatalf("create %s's child: status=%d body=%s", issue, child.Code, child.Body.String())
	}
	plan := testserver.CreateIssueDocument(t, handler, issue, "plan.md", ":::plan_task{#child steps=\"implementer\"}\nBuild the parser.\n:::\n")
	if written := apitest.IssueDocumentUpload(t, handler, issue, "plan.md", apitest.QualifiedIssuePlan); written.Code != http.StatusCreated {
		t.Fatalf("this build putting issue into a plan that holds none: status=%d body=%s, want 201", written.Code, written.Body.String())
	}
	version := apitest.ReadVersionBlocks(t, handler, "/api/v1/artifacts/"+plan.ID+"/versions/2?blocks=true")
	apitest.RequireTaskAttribute(t, "version 2 of the plan", version, "issue", pmdoc.BlockAttributeIssue, map[string]string{"child": "dispatch://ACME-2"})
}
