//go:build testhooks

package legion_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

// TestARepeatReviewThatPushesCannotPassAndOneThatDoesNotCounts starts from the approval-commit
// rig's passed candidate. A behavior-neutral test edit is an ordinary commit: join returns and
// reports the edit, and review runs again to read it. That first repeat reviewer pushes a commit
// of its own before it reports: a pass naming the pushed commit is refused, and a pass naming the
// requested revision waits for CI at a head the pull request left. While join's attempt that it
// read is current, that waiting pass holds the review slot, so no second review of the same head
// starts. The push then sends join back, the waiting pass does not stand, and the Dispatch check
// at the pushed head fails. Once join reports the pushed head, the waiting pass no longer holds
// the slot (TaskWorkflow.readyForTaskInputs): the second repeat reads the head it was requested at
// and pushes nothing, its pass stands, and once test and accept run again the Dispatch check
// passes at that head.
func TestARepeatReviewThatPushesCannotPassAndOneThatDoesNotCounts(t *testing.T) {
	t.Parallel()
	r := newApprovalCommitRig(t)
	f := r.f
	neutral := r.h.Origin.Commit(t, r.worktree, r.reported, "A behavior-neutral test edit", map[string]string{"own_test.txt": "neutral\n"})
	r.readHead(t, neutral, "main")
	r.Settle(t)
	if got := r.Decision(t); got != "stale" {
		t.Fatalf("join's receipt is %q after the behavior-neutral edit %s; want stale", got, neutral)
	}
	r.Run(t, f.Take(t, "join", f.Team), f.Worker(t, "session-repeat-joiner"), neutral, true, "")

	review := f.Take(t, "review", f.Team)
	reviewer := f.Worker(t, "session-repeat-reviewer")
	binding := r.launch(t, review, reviewer, neutral, true)
	pushed := r.h.Origin.Commit(t, r.worktree, neutral, "The repeat reviewer's own commit", map[string]string{"own_test.txt": "pushed\n"})
	r.h.Origin.Push(t, r.worktree, pushed)
	r.readHead(t, pushed, "main")
	pass := func(commit string) report.Facts {
		return report.Facts{Summary: "Pass", Verdict: "pass", Commit: commit, Body: "{}"}
	}
	apitest.RequireRefused(t, f.Submit(t, review, binding, reviewer, pass(pushed)), http.StatusBadRequest, "RUN_REPORT_INPUT")
	waiting := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "the pushing reviewer reports the requested revision",
		f.Submit(t, review, binding, reviewer, pass(neutral)), http.StatusOK))
	if _, decision := r.reportRow(t, waiting.ID); report.TaskDecision(decision) != report.TaskWaiting {
		t.Fatalf("the pass at %s, which the pull request left for %s, has decision %q; want %q", neutral, pushed, decision, report.TaskWaiting)
	}
	if slot := apitest.TaskSlotIn(t, f.Workflow(t), "review"); slot.Ready || slot.Attempt != review {
		t.Fatalf("the waiting review %s of join's current attempt does not hold its slot: %+v", review, slot)
	}
	apitest.WantStatus(t, "refuse a second review of the same head", f.Call(t, http.MethodPost, "/tasks/review/take", f.Daemon,
		apitest.TakeTaskBody(f.Team, uuid.NewString(), f.Revision(t, "review"))), http.StatusConflict)
	r.Settle(t)
	w := f.Workflow(t)
	if a := apitest.TaskAttemptIn(t, w, review); a.PassStands {
		t.Fatalf("the repeat review that pushed %s stands: %+v", pushed, a)
	}
	if got := approvalReady(w); !slices.Equal(got, []string{"join"}) {
		t.Fatalf("ready after the repeat reviewer pushed %s = %q; want join alone", pushed, got)
	}
	r.requireGate(t, "after the repeat reviewer pushed", pushed, false)

	r.Run(t, f.Take(t, "join", f.Team), f.Worker(t, "session-repeat-joiner-2"), pushed, true, "")
	if got := approvalReady(f.Workflow(t)); !slices.Equal(got, []string{"review", "test"}) {
		t.Fatalf("ready after join reported %s = %q; want review and test, not held by the waiting review %s", pushed, got, review)
	}
	again := f.Take(t, "review", f.Team)
	counted := r.Run(t, again, f.Worker(t, "session-repeat-reviewer-2"), pushed, true, "{}")
	if _, decision := r.reportRow(t, counted.ID); decision != "pass" || !apitest.TaskAttemptIn(t, f.Workflow(t), again).PassStands {
		t.Fatalf("the repeat review at the unchanged head %s has decision %q and does not stand", pushed, decision)
	}
	r.prove(t, pushed)
	r.Settle(t)
	r.Run(t, f.Take(t, "test", f.Team), f.Worker(t, "session-repeat-tester"), pushed, true, "{}")
	r.Settle(t)
	r.Run(t, f.Take(t, "accept", f.Team), r.owner, pushed, false, "")
	r.requireGate(t, "after the repeat review that did not push", pushed, true)
}
