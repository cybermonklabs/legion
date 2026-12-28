//go:build testhooks

package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
)

// The repair pass, which restores the asks of an issue an older release reopened, leaves a broken
// approval request resolved with the findings, as a reopen does, and a second pass finds nothing
// left. Each of the seven fixture texts of v-form, and each of the two texts of a procedure, is
// sent through it one at a time, with the assertions of the six other paths: the reason names the
// node and the rule, the request is not opened again, no review is written, and the person's
// Approve of it is refused. The control of v-form, a statement of two sentences of 25 words each,
// beside a procedure of one instruction in 20 words, is restored open, and the person's Approve of
// it is taken.
// If this test fails because it is brittle, delete it.
func TestTheRepairPassDoesNotOpenABrokenRequestAgain(t *testing.T) {
	t.Parallel()
	f := newRepairFixtureFrom(t, "ACME-1", clocktest.New(time.Now()))
	tree := seedSpecFormTree(t, f.handler, f.database, f.deps)
	reopener := repairActor("session-reopener")
	repaired := func(t *testing.T, name, document string) (formIssue, string, int, IssueAskRepair) {
		t.Helper()
		issue := createFormIssue(t, f.handler, tree.outside, "Reopened by an older release: "+name, document)
		request := requireFormRequestOpened(t, requestFormApproval(t, f.handler, issue.PrimaryArtifactID, nil)).Ask.ID
		reparentFormIssue(t, f.handler, issue.Key, tree.root)
		closeIssue(t, f.handler, issue.Key)
		reopenWithoutRestoring(t, f, issue.Key, "todo", reopener)
		seq := lastIssueSeq(t, f.database, issue.Key)
		return issue, request, seq, repairNow(t, f)
	}
	for _, fault := range append(slices.Clone(formFaults), procedureFaults...) {
		t.Run(fault.name, func(t *testing.T) {
			issue, request, seq, repair := repaired(t, fault.name, fault.document(fault.broken))
			if repair.Restored != 0 || repair.LeftResolved != 1 {
				t.Fatalf("repair = %+v, want none restored and 1 left resolved", repair)
			}
			requireLeftResolved(t, f.handler, f.database, issue.Key, seq, request, strings.Join(fault.lines(1), "\n"), reopener)
			if again := repairNow(t, f); again != (IssueAskRepair{}) {
				t.Fatalf("second repair = %+v, want nothing found", again)
			}
			awaitSettled(t, f.database, issue.PrimaryArtifactID)
			reviews := readFormState(t, f.database, issue.Key).reviews
			answered := answerFormApproval(t, f.handler, request, docs.ApprovalOptionApprove, "")
			if answered.Code != http.StatusConflict || strings.Contains(answered.Body.String(), "SPEC_FORM") {
				t.Fatalf("approve the request the repair left resolved: status=%d body=%s, want 409 for a request that is not open",
					answered.Code, answered.Body.String())
			}
			awaitSettled(t, f.database, issue.PrimaryArtifactID)
			if after := readFormState(t, f.database, issue.Key).reviews; after != reviews {
				t.Fatalf("the refused answer wrote %d reviews", after-reviews)
			}
		})
	}
	t.Run("control: a statement of two sentences of 25 words each", func(t *testing.T) {
		statement := formFault{node: "show-person", kind: specform.KindStatement}
		procedure := formFault{node: "run-merge", kind: specform.KindProcedure}
		document := statement.document(twentyFiveWords) + strings.TrimPrefix(procedure.document(twentyWords), "# Spec\n")
		issue, request, seq, repair := repaired(t, "the control", document)
		if repair.Restored != 1 || repair.LeftResolved != 0 {
			t.Fatalf("repair = %+v, want 1 restored and none left resolved", repair)
		}
		requireRestoredOpen(t, specFormTree{handler: f.handler, database: f.database}, issue.Key, seq, request)
		if response := answerFormApproval(t, f.handler, request, docs.ApprovalOptionApprove, ""); response.Code != http.StatusOK {
			t.Fatalf("approve the restored request: status=%d body=%s, want 200", response.Code, response.Body.String())
		}
	})
}

func withdrawnByAnOlderRelease(t *testing.T, f repairFixture, tree specFormTree, document string) withdrawnRequest {
	t.Helper()
	issue := createFormIssue(t, f.handler, tree.outside, "Reopened by an older release", document)
	request := requireFormRequestOpened(t, requestFormApproval(t, f.handler, issue.PrimaryArtifactID, nil)).Ask.ID
	reparentFormIssue(t, f.handler, issue.Key, tree.root)
	closeIssue(t, f.handler, issue.Key)
	reopener := repairActor("session-reopener")
	reopenWithoutRestoring(t, f, issue.Key, "todo", reopener)
	return withdrawnRequest{issue: issue.Key, request: request, seq: lastIssueSeq(t, f.database, issue.Key), reopener: reopener}
}
