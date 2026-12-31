//go:build testhooks

package checks_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
)

func TestARefusalOfMoreFindingsThanItHoldsNamesWhatTheReadRouteLists(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1"})
	issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Seventy broken statements", apitest.BoundStatements(apitest.BoundBroken, 70))
	response := apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, nil)
	if response.Code != http.StatusConflict {
		t.Fatalf("request: status=%d body=%.300s, want 409", response.Code, response.Body.String())
	}
	refused := apitest.DecodeBody[core.SpecFormErrorForTest](t, response)
	if refused.FindingsTotal <= core.SpecFormFindingsHeldForTest || len(refused.Findings) != core.SpecFormFindingsHeldForTest {
		t.Errorf("the refusal holds %d of %d findings, want %d of more than %d",
			len(refused.Findings), refused.FindingsTotal, core.SpecFormFindingsHeldForTest, core.SpecFormFindingsHeldForTest)
	}
	read := apitest.DecodeBody[documents.SpecFormReadForTest](t, apitest.DispatchRequest(t, tree.Handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/spec-form", nil, "alice"))
	if len(read.Findings) != core.SpecFormFindingsHeldForTest || read.FindingsTotal != refused.FindingsTotal {
		t.Errorf("the read route answers %d findings and findings_total %d, want %d and %d", len(read.Findings), read.FindingsTotal, core.SpecFormFindingsHeldForTest, refused.FindingsTotal)
	}
}
