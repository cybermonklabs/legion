//go:build testhooks

package checks_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAReopenATighteningInstallOvertakesLeavesItsApprovalRequestResolved(t *testing.T) {
	for _, path := range []string{"the reopen", "the repair pass"} {
		t.Run(path, func(t *testing.T) {
			apitest.UseServedBlockSchema(t)
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{SpecRoots: "ACME-1", Settle: time.Hour})
			tree := testserver.SeedSpecFormTree(t, handler, database, deps)
			documents := testserver.DocumentServiceIn(t, deps.Docs)
			issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "A request that a reopen judges across an install",
				"# Spec\n\n"+apitest.FormRequirement("clean", "Dispatch shows each record.")+calloutListSpecTail)
			request := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, nil)).Ask.ID
			apitest.CloseIssueThroughPatch(t, tree.Handler, database, issue.Key)
			if err := documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
				t.Fatal(err)
			}
			testserver.AwaitSettled(t, database, issue.PrimaryArtifactID)
			tightened := pmdoctest.CalloutContentSchema(t, pmdoc.BlockContentParagraphs)
			var checks *int
			if path == "the reopen" {
				checks = apitest.InstallAtDirectCommit(t, tightened)
				if response := apitest.DispatchRequest(t, tree.Handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); response.Code != http.StatusOK {
					t.Fatalf("reopen %s: status=%d body=%s", issue.Key, response.Code, response.Body.String())
				}
			} else {
				repair := testserver.RepairFixture{Handler: tree.Handler, Database: database, Documents: documents, Deps: deps}
				if _, err := database.Pool.Exec(context.Background(), `update issues set status = 'todo', closed_at = null, updated_at = now() where key = $1`, issue.Key); err != nil {
					t.Fatalf("reopen %s: %v", issue.Key, err)
				}
				testserver.AppendIssueEvent(t, repair, issue.Key, "issue.updated", "todo", apitest.RepairActor("session-reopener"))
				checks = apitest.InstallAtDirectCommit(t, tightened)
				testserver.RepairNow(t, repair)
			}
			docs.OnTransactionSchemaCheckForTest(nil)
			if *checks < 2 {
				t.Errorf("%s reached %d commits, want the one that the install overtook and its repeat", path, *checks)
			}
			if state := testserver.ReadBlockAsk(t, tree.Handler, request).State; state != "resolved" {
				t.Fatalf("%s left the approval request %s, want it resolved: its document breaks the form under the installed schema", path, state)
			}
		})
	}
}
