//go:build testhooks

package workflow_test

import (
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
)

// TestAReviewerDecidesTheChecksOfItsWorkBesideATesterOfOtherWork is v-rerun-checks-candidate's
// rule that, when no tester covers the work, its assigned reviewer decides its checks, even when a
// tester covers other work. The plan holds join, review (the reviewer of join), the implementer
// other and the tester test. Where test attests other alone, no tester covers join, so review
// decides join's checks with test on the issue: its pass at the work's head carries the serial of
// proof's pass there, and when a person approves a changed proof, which reads no result there,
// review's pass stops standing and its task is ready to run the changed proof. Where test attests
// join, the tester decides, and review's pass carries no serial and stays standing.
//
// Negative control: reviewDecidesChecks counting every tester of the plan, whatever work it
// attests, takes the decision from review beside a tester of other work, so that row fails at the
// serial of review's pass.
func TestAReviewerDecidesTheChecksOfItsWorkBesideATesterOfOtherWork(t *testing.T) {
	t.Parallel()
	const head = apitest.TaskWorkflowHead
	for _, row := range []struct {
		name, tested  string
		reviewDecides bool
		serial, rerun string
	}{
		{
			name: "a tester of other work", tested: "other", reviewDecides: true,
			serial: "proof's serial, as no tester covers join and a tester of other work does not take the decision from its reviewer",
			rerun:  "review waiting with no standing pass and its task ready to run the changed proof, as the reviewer decides join's checks",
		},
		{
			name: "a tester of the work", tested: "join",
			serial: "no serial, as the tester of join decides its checks",
			rerun:  "review's pass standing and its task not ready, as the tester of join runs the changed proof",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("review"),
				map[string]any{"id": "other", "role": "implementer", "merges": false},
				map[string]any{"id": "test", "role": "tester", "attests": []string{row.tested}})
			f.ReportJoin(t, f.Take(t, "join", f.Team), head, head)
			attempt := f.Take(t, "review", f.Team)
			reviewer := f.Worker(t, "session-reviewer")
			binding := f.ConfirmAt(t, attempt, reviewer, head)
			f.PublishAt(t, head, nil, *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 1}))
			f.ReportFor(t, attempt, binding, reviewer, report.Facts{Summary: "Reviewed join and ran proof", Verdict: "pass", Commit: head, Body: "{}"})

			passed := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
			if !passed.PassStands {
				t.Fatalf("with %s, review's pass at %s does not stand: %+v", row.name, head, passed)
			}
			if (passed.CheckSerial > 0) != row.reviewDecides {
				t.Fatalf("with %s, review's pass at %s carries check serial %d; want %s", row.name, head, passed.CheckSerial, row.serial)
			}

			f.PublishAt(t, head, nil,
				*apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "no_result", Version: 2}))
			after := f.Workflow(t)
			a, slot := apitest.TaskAttemptIn(t, after, attempt), apitest.TaskSlotIn(t, after, "review")
			rerunOwed := !a.PassStands && a.Current && a.Decision == report.TaskWaiting && slot.Ready
			kept := a.PassStands && !slot.Ready
			if row.reviewDecides && !rerunOwed || !row.reviewDecides && !kept {
				t.Fatalf("with %s, after a person approved a changed proof, review's attempt is %+v and its task ready=%t; want %s",
					row.name, a, slot.Ready, row.rerun)
			}
		})
	}
}
