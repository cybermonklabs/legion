//go:build testhooks

package issuestate_test

import (
    "net/http"
    "testing"

    "github.com/sjawhar/envoy/internal/dispatch/api/apitest"
    "github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
    "github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
)

func TestTheInternalRoleHolderPublicationSharesTheWholeSessionSet(t *testing.T) {
    t.Parallel()
    handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
    issue := testserver.RoleHolderIssue(t, handler)
    holders := []legionkit.IssueRoleHolderSetEntryForTest{
        {Role: "tester", Session: "ses-own", Claim: testserver.ClaimTokenOf(issue, "tester")},
        {Role: "tester", Session: "ses-keyed", Claim: testserver.ClaimTokenOf(issue, "implementer"), WorksStep: true},
    }
    body := map[string]any{"holders": holders, "actor": apitest.DaemonSessionOf("ACME")}
    address := "/api/internal/issues/" + issue + "/role-holders"
    first := apitest.BearerRequest(t, handler, http.MethodPut, address, body)
    apitest.RequireTaken(t, "the internal whole-set publication", first, http.StatusOK)
    stored := apitest.DecodeBody[legionkit.IssueRoleHolderSetForTest](t, first)
    if len(stored.Holders) != 2 || stored.Holders[0].Session != "ses-keyed" || !stored.Holders[0].WorksStep {
        t.Fatalf("the internal publication answered %+v, want both testers and the keyed step holder", stored)
    }
    repeated := apitest.BearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-session-set", body)
    apitest.RequireTaken(t, "the same set at the public address", repeated, http.StatusOK)
    if got := apitest.DecodeBody[legionkit.IssueRoleHolderSetForTest](t, repeated); !testserver.SameRoleHolderSetAnswer(got, stored) {
        t.Errorf("the public repeat answered %+v, want the stored set %+v", got, stored)
    }
    if events := roleHolderEvents(t, handler, issue); len(events) != 1 {
        t.Errorf("the two publications recorded %d changes, want one", len(events))
    }
    refused := apitest.BearerRequest(t, handler, http.MethodPut, address+"?unknown=1", body)
    if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "QUERY_KEY_UNKNOWN" {
        t.Errorf("an undeclared query key answered %d %s, want 400 QUERY_KEY_UNKNOWN", refused.Code, refused.Body.String())
    }
}
