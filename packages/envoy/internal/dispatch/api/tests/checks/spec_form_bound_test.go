//go:build testhooks

package checks_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestARefusalOfMoreFindingsThanItHoldsNamesWhatTheReadRouteLists(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1"})
	issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Seventy broken statements", apitest.BoundStatements(apitest.BoundBroken, 70))
	response := apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, nil)
	if response.Code != http.StatusConflict {
		t.Fatalf("request: status=%d body=%.300s, want 409", response.Code, response.Body.String())
	}
	refused := apitest.DecodeBody[api.SpecFormErrorForTest](t, response)
	if refused.FindingsTotal <= api.SpecFormFindingsHeldForTest || len(refused.Findings) != api.SpecFormFindingsHeldForTest {
		t.Errorf("the refusal holds %d of %d findings, want %d of more than %d",
			len(refused.Findings), refused.FindingsTotal, api.SpecFormFindingsHeldForTest, api.SpecFormFindingsHeldForTest)
	}
	read := apitest.DecodeBody[api.SpecFormReadForTest](t, apitest.DispatchRequest(t, tree.Handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/spec-form", nil, "alice"))
	if len(read.Findings) != api.SpecFormFindingsHeldForTest || read.FindingsTotal != refused.FindingsTotal {
		t.Errorf("the read route answers %d findings and findings_total %d, want %d and %d", len(read.Findings), read.FindingsTotal, api.SpecFormFindingsHeldForTest, refused.FindingsTotal)
	}
}
