package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

// Verification v-return, case 4: architect acceptance that depends on a passed test fails and names
// that test, so the test returns to its own task and the implementation it attested stays.
func TestTaskAcceptanceFailureReturnsTheNamedTestNotItsImplementer(t *testing.T) {
	t.Parallel()
	f := newTaskSettlementFixture(t, joinedTask(),
		map[string]any{"id": "test", "role": "tester", "attests": []string{"join"}},
		map[string]any{"id": "accept", "role": "acceptance", "attests": []string{"test"}})
	source := f.take(t, "join", f.team)
	f.reportJoin(t, source, taskWorkflowHead, taskWorkflowHead)
	test := f.take(t, "test", f.team)
	tester := f.worker(t, "session-tester")
	binding := f.confirmAt(t, test, tester, taskWorkflowHead)
	proof := checkStateAt{check: "proof", state: "no", reason: "no_result", version: 1}
	f.publishAt(t, taskWorkflowHead, nil, proof)
	tested := f.reportFor(t, test, binding, tester,
		report.Facts{Summary: "The test passed", Verdict: "pass", Commit: taskWorkflowHead, Body: "{}"})
	proof.state, proof.reason, proof.roles = "yes", "", []string{"tester"}
	f.publishAt(t, taskWorkflowHead, nil, proof)
	f.requireStoredDecision(t, tested.ID, "pass")

	owner := f.worker(t, "session-architect")
	wantStatus(t, "the daemon names the architect", f.call(t, http.MethodPut, "/role-holder-session-set", f.daemon,
		map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
	accept := f.take(t, "accept", f.team)
	accepting := f.confirmAt(t, accept, owner, taskWorkflowHead)

	implementer := report.Facts{Summary: "The implementation is wrong", Verdict: "fail", Commit: taskWorkflowHead,
		FailedTasks: []string{"join"}}
	requireRefused(t, f.submit(t, accept, accepting, owner, implementer), http.StatusBadRequest, "RUN_REPORT_INPUT")
	if before := f.workflow(t); taskSlotIn(t, before, "join").Attempt != source || taskSlotIn(t, before, "test").Attempt != test ||
		len(before.FailureRounds) != 0 {
		t.Fatalf("a refused acceptance report changed the work: %+v", before)
	}

	f.reportFor(t, accept, accepting, owner, report.Facts{Summary: "The test missed the regression", Verdict: "fail",
		Commit: taskWorkflowHead, FailedTasks: []string{"test"}})
	after := f.workflow(t)
	next := taskSlotIn(t, after, "test").Attempt
	if next == test || taskAttemptIn(t, after, next).Previous != test {
		t.Fatalf("acceptance's failure did not return the named test %s: %+v", test, after.Tasks)
	}
	if taskSlotIn(t, after, "join").Attempt != source {
		t.Fatalf("acceptance's failure returned the implementation %s instead of only the named test: %+v", source, after.Tasks)
	}
}
