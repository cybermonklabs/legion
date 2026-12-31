package workflowstore

import (
	"slices"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

// TestingUndecided names what keeps a tester's launch waiting at the head it tested: the
// applicable checks there that hold no decisive state, judged one by one by the rule that
// TestingDecision applies (testingCheckVerdicts). known is false where the launch names no tested
// head, or where no current check set there names which checks apply yet.
func (w *TaskWorkflow) TestingUndecided(a *TaskAttempt, placement *report.Placement, commit string) (head string, undecided []string, known bool) {
	head = TestedHead(placement, commit)
	known = true
	bound := w.visitTestingCheckTargets(a, placement, head, func(repo string, pull *TaskPull, number int) {
		set := w.checkSet(repo, head)
		facts := w.checkFacts(set)
		if !scopeCurrent(set, facts) || set.Serial == 0 {
			known = false
			return
		}
		var ids []string
		if number > 0 {
			var scoped bool
			if ids, scoped = w.taskPullChecks(set, facts, pull, number); !scoped {
				known = false
				return
			}
		}
		if ids == nil {
			for _, check := range set.Checks {
				ids = append(ids, check.ID)
			}
		}
		for _, id := range ids {
			if waiting, _ := testingCheckVerdicts(set, []string{id}); waiting && !slices.Contains(undecided, id) {
				undecided = append(undecided, id)
			}
		}
	})
	return head, undecided, bound && known
}
