//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAReopenATighteningInstallOvertakesLeavesItsApprovalRequestResolved(t *testing.T) {
	for _, path := range []string{"the reopen", "the repair pass"} {
		overtaken := 0
		for at := 1; ; at++ {
			installed := false
			t.Run(fmt.Sprintf("%s, an install at commit %d", path, at), func(t *testing.T) {
				installed = reopenWithAnInstallAt(t, path, at)
			})
			if !installed || t.Failed() {
				break
			}
			overtaken++
		}
		if overtaken == 0 {
			t.Fatalf("no install overtook %s", path)
		}
	}
}

func reopenWithAnInstallAt(t *testing.T, path string, at int) (installed bool) {
	t.Helper()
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
	repair := testserver.RepairFixture{Handler: tree.Handler, Database: database, Documents: documents, Deps: deps}
	if path == "the repair pass" {
		if _, err := database.Pool.Exec(context.Background(), `update issues set status = 'todo', closed_at = null, updated_at = now() where key = $1`, issue.Key); err != nil {
			t.Fatalf("reopen %s: %v", issue.Key, err)
		}
		testserver.AppendIssueEvent(t, repair, issue.Key, "issue.updated", "todo", apitest.RepairActor("session-reopener"))
	}
	commits := 0
	docs.OnTransactionSchemaCheckForTest(func() {
		if commits++; commits != at {
			return
		}
		installed = true
		if err := pmdoc.Install(tightened); err != nil {
			t.Errorf("install the tightened schema at commit %d: %v", at, err)
		}
	})
	testcleanup.Add(t, func() { docs.OnTransactionSchemaCheckForTest(nil) })
	if path == "the repair pass" {
		testserver.RepairNow(t, repair)
	} else if response := apitest.DispatchRequest(t, tree.Handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("reopen %s: status=%d body=%s", issue.Key, response.Code, response.Body.String())
	}
	docs.OnTransactionSchemaCheckForTest(nil)
	want := "open"
	if installed {
		want = "resolved"
		if commits <= at {
			t.Errorf("%s reached %d commits, want a repeat of the one that the install overtook", path, commits)
		}
	}
	if state := testserver.ReadBlockAsk(t, tree.Handler, request).State; state != want {
		t.Fatalf("%s left the approval request %s, want %s (an install at commit %d of %d: %t)", path, state, want, at, commits, installed)
	}
	return installed
}
