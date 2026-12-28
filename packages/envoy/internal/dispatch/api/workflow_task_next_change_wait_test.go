package api

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// R22 (spec.md:187): "Dispatch records a failed check after delivery as a defect for a new task. ...
// The next change does not interrupt current tasks. It does not start while any current task is
// unfinished, including a waiting task." The current change's join is delivered (its pull request
// merged), and a review of it then fails, which records a defect. Reviewer c is still unfinished and
// reviewer w waits on c. The architect then records the next change on the same issue: x, which needs
// nothing and fixes the recorded defect. x must be neither ready nor launch-ready, so no daemon takes
// or launches it. The control: with no current task left unfinished, the same next change makes x
// ready at once.
//
// The fault it catches is a ready-slot condition that reads only the slot's own inputs and ignores the
// current change's unfinished and waiting tasks.
func TestTheNextChangeDoesNotStartWhileACurrentTaskIsUnfinished(t *testing.T) {
	for _, waits := range []bool{true, false} {
		name := "a current task is unfinished and another waits"
		if !waits {
			name = "control: every current task finished"
		}
		t.Run(name, func(t *testing.T) {
			const repo = mergewindowtest.Repo
			current := []map[string]any{joinedTask(), reviewOfJoin("review")}
			if waits {
				current = append(current,
					map[string]any{"id": "c", "role": "reviewer"},
					map[string]any{"id": "w", "role": "reviewer", "needs": []string{"c"}})
			}
			f := newTaskSettlementFixture(t, current...)
			h := mergewindowtest.NewHarness(t, f.database)
			joined := f.take(t, "join", f.team)
			joiner := f.worker(t, "session-joiner")
			f.reportFor(t, joined, f.confirm(t, joined, f.team, joiner), joiner, report.Facts{
				Summary: "Joined work", Commit: taskWorkflowHead, PullRequest: &report.ResultPullRequest{Repository: repo, Number: settlementPull},
			})
			review := f.take(t, "review", f.team)
			reviewer := f.worker(t, "session-reviewer")
			binding := f.confirm(t, review, f.team, reviewer)
			writeTaskCarryHead(t, f, repo, taskWorkflowHead, h.Origin.SHA("main"))
			if got := taskAttemptIn(t, f.workflow(t), joined); !got.Delivered {
				t.Fatalf("UNKNOWN: setup did not deliver the join: %+v", got)
			}
			late := f.reportReview(t, review, binding, reviewer, "fail")
			closeReportedTask(t, f, "review", review)
			recorded := f.workflow(t)
			if !slices.ContainsFunc(recorded.Defects, func(d report.TaskDefect) bool { return d.Attempt == joined && d.Receipt == late.ID }) {
				t.Fatalf("UNKNOWN: the failed review of delivered work recorded no defect: %+v", recorded.Defects)
			}
			if waits {
				if c, w := taskSlotIn(t, recorded, "c"), taskSlotIn(t, recorded, "w"); c.Attempt != "" || w.Ready || w.Attempt != "" {
					t.Fatalf("UNKNOWN: setup wants c unfinished and w waiting, got c %+v, w %+v", c, w)
				}
			}
			f.setPlan(t, append(slices.Clone(current), map[string]any{"id": "x", "role": "reviewer", "fixes_defect": late.ID})...)
			x := taskSlotIn(t, f.workflow(t), "x")
			t.Logf("after the next change: x ready %t, launch-ready %t, attempt %q", x.Ready, x.LaunchReady, x.Attempt)
			if waits && (x.Ready || x.LaunchReady || x.Attempt != "") {
				t.Errorf("the next change's x is ready %t, launch-ready %t, attempt %q while c is unfinished and w waits; want it held until the current tasks finish (R22)",
					x.Ready, x.LaunchReady, x.Attempt)
			}
			if !waits && !x.Ready {
				t.Errorf("control: with every current task finished the next change's x is not ready: %+v", x)
			}
		})
	}
}
