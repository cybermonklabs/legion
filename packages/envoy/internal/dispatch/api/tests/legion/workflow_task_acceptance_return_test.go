//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

// Verification v-return, case 4: architect acceptance that depends on a passed test fails and names
// that test, so the test returns to its own task and the implementation it attested stays.
func TestTaskAcceptanceFailureReturnsTheNamedTestNotItsImplementer(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(),
		map[string]any{"id": "test", "role": "tester", "attests": []string{"join"}},
		map[string]any{"id": "accept", "role": "acceptance", "attests": []string{"test"}})
	source := f.Take(t, "join", f.Team)
	f.ReportJoin(t, source, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	test := f.Take(t, "test", f.Team)
	tester := f.Worker(t, "session-tester")
	binding := f.ConfirmAt(t, test, tester, apitest.TaskWorkflowHead)
	proof := *delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "no_result", Version: 1})
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	tested := f.ReportFor(t, test, binding, tester,
		report.Facts{Summary: "The test passed", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	(*delivery.CheckStateAtStateForTest(&proof)), (*delivery.CheckStateAtReasonForTest(&proof)), (*delivery.CheckStateAtRolesForTest(&proof)) = "yes", "", []string{"tester"}
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	f.RequireStoredDecision(t, tested.ID, "pass")

	owner := f.Worker(t, "session-architect")
	apitest.WantStatus(t, "the daemon names the architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
	accept := f.Take(t, "accept", f.Team)
	accepting := f.ConfirmAt(t, accept, owner, apitest.TaskWorkflowHead)

	implementer := report.Facts{Summary: "The implementation is wrong", Verdict: "fail", Commit: apitest.TaskWorkflowHead,
		FailedTasks: []string{"join"}}
	apitest.RequireRefused(t, f.Submit(t, accept, accepting, owner, implementer), http.StatusBadRequest, "RUN_REPORT_INPUT")
	if before := f.Workflow(t); apitest.TaskSlotIn(t, before, "join").Attempt != source || apitest.TaskSlotIn(t, before, "test").Attempt != test ||
		len(before.FailureRounds) != 0 {
		t.Fatalf("a refused acceptance report changed the work: %+v", before)
	}

	f.ReportFor(t, accept, accepting, owner, report.Facts{Summary: "The test missed the regression", Verdict: "fail",
		Commit: apitest.TaskWorkflowHead, FailedTasks: []string{"test"}})
	after := f.Workflow(t)
	next := apitest.TaskSlotIn(t, after, "test").Attempt
	if next == test || apitest.TaskAttemptIn(t, after, next).Previous != test {
		t.Fatalf("acceptance's failure did not return the named test %s: %+v", test, after.Tasks)
	}
	if apitest.TaskSlotIn(t, after, "join").Attempt != source {
		t.Fatalf("acceptance's failure returned the implementation %s instead of only the named test: %+v", source, after.Tasks)
	}
}
