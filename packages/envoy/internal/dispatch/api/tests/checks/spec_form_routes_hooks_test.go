//go:build testhooks

package checks_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specform"
)

func TestTheRepairPassDoesNotOpenABrokenRequestAgain(t *testing.T) {
	t.Parallel()
	f := newRepairFixtureFrom(t, "ACME-1", clocktest.New(time.Now()))
	tree := testserver.SeedSpecFormTree(t, f.Handler, f.Database, f.Deps)
	reopener := apitest.RepairActor("session-reopener")
	repaired := func(t *testing.T, name, document string) (apitest.FormIssue, string, int, issuekit.IssueAskRepair) {
		t.Helper()
		issue := apitest.CreateFormIssue(t, f.Handler, tree.Outside, "Reopened by an older release: "+name, document)
		request := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, f.Handler, issue.PrimaryArtifactID, nil)).Ask.ID
		apitest.ReparentFormIssue(t, f.Handler, issue.Key, tree.Root)
		handled := testserver.HandledIssueWakes(t, f, issue.Key)
		apitest.CloseIssue(t, f.Handler, issue.Key)
		testserver.AwaitIssueWake(t, f, issue.Key, handled)
		testserver.ReopenWithoutRestoring(t, f, issue.Key, "todo", reopener)
		seq := apitest.LastIssueSeq(t, f.Database, issue.Key)
		return issue, request, seq, testserver.RepairNow(t, f)
	}
	for _, fault := range append(slices.Clone(testserver.FormFaults), procedureFaults...) {
		t.Run(fault.Name, func(t *testing.T) {
			issue, request, seq, repair := repaired(t, fault.Name, fault.Document(fault.Broken))
			if repair.Restored != 0 || repair.LeftResolved != 1 {
				t.Fatalf("repair = %+v, want none restored and 1 left resolved", repair)
			}
			testserver.RequireLeftResolved(t, f.Handler, f.Database, issue.Key, seq, request, strings.Join(fault.Lines(1), "\n"), reopener)
			if again := testserver.RepairNow(t, f); again != (issuekit.IssueAskRepair{}) {
				t.Fatalf("second repair = %+v, want nothing found", again)
			}
			testserver.AwaitSettled(t, f.Database, issue.PrimaryArtifactID)
			reviews := readFormState(t, f.Database, issue.Key).reviews
			answered := answerFormApproval(t, f.Handler, request, docs.ApprovalOptionApprove, "")
			if answered.Code != http.StatusConflict || strings.Contains(answered.Body.String(), "SPEC_FORM") {
				t.Fatalf("approve the request the repair left resolved: status=%d body=%s, want 409 for a request that is not open",
					answered.Code, answered.Body.String())
			}
			testserver.AwaitSettled(t, f.Database, issue.PrimaryArtifactID)
			if after := readFormState(t, f.Database, issue.Key).reviews; after != reviews {
				t.Fatalf("the refused answer wrote %d reviews", after-reviews)
			}
		})
	}
	t.Run("control: a statement of two sentences of 25 words each", func(t *testing.T) {
		statement := testserver.FormFault{Node: "show-person", Kind: specform.KindStatement}
		procedure := testserver.FormFault{Node: "run-merge", Kind: specform.KindProcedure}
		document := statement.Document(twentyFiveWords) + strings.TrimPrefix(procedure.Document(twentyWords), "# Spec\n")
		issue, request, seq, repair := repaired(t, "the control", document)
		if repair.Restored != 1 || repair.LeftResolved != 0 {
			t.Fatalf("repair = %+v, want 1 restored and none left resolved", repair)
		}
		requireRestoredOpen(t, testserver.SpecFormTree{Handler: f.Handler, Database: f.Database}, issue.Key, seq, request)
		if response := answerFormApproval(t, f.Handler, request, docs.ApprovalOptionApprove, ""); response.Code != http.StatusOK {
			t.Fatalf("approve the restored request: status=%d body=%s, want 200", response.Code, response.Body.String())
		}
	})
}

type withdrawnRequest struct {
	issue, request string
	seq            int
	reopener       model.Actor
}

func withdrawnByAnOlderRelease(t *testing.T, f testserver.RepairFixture, tree testserver.SpecFormTree, document string) withdrawnRequest {
	t.Helper()
	issue := apitest.CreateFormIssue(t, f.Handler, tree.Outside, "Reopened by an older release", document)
	request := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, f.Handler, issue.PrimaryArtifactID, nil)).Ask.ID
	apitest.ReparentFormIssue(t, f.Handler, issue.Key, tree.Root)
	handled := testserver.HandledIssueWakes(t, f, issue.Key)
	apitest.CloseIssue(t, f.Handler, issue.Key)
	testserver.AwaitIssueWake(t, f, issue.Key, handled)
	reopener := apitest.RepairActor("session-reopener")
	testserver.ReopenWithoutRestoring(t, f, issue.Key, "todo", reopener)
	return withdrawnRequest{issue: issue.Key, request: request, seq: apitest.LastIssueSeq(t, f.Database, issue.Key), reopener: reopener}
}
