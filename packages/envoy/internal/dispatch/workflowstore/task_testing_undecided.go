package workflowstore

import (
	"fmt"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

// TestingWait says what keeps a tester's launch waiting at the head it tested.
type TestingWait struct {
	// Head is the tested revision, empty where neither the report nor the launch names one.
	Head string
	// Bound is false where the launch's checks cannot all be placed yet: the work it attests
	// names no pull request at Head, or a result of that work is not known.
	Bound bool
	// Undecided names the applicable checks with no decisive state.
	Undecided []string
	// Unscoped names each target, a repository and its pull request where one applies, where no
	// current check set at Head names the applicable checks yet.
	Unscoped []string
}

// TestingWaitOf visits the check targets that TestingDecision visits and judges each applicable
// check alone by the rule it applies (testingCheckVerdicts), so a target whose scope is not known
// still leaves the checks known elsewhere named. It reads the commit the report's decision reads.
func (w *TaskWorkflow) TestingWaitOf(a *TaskAttempt, placement *report.Placement) TestingWait {
	wait := TestingWait{Head: testedHead(a, placement)}
	wait.Bound = w.visitTestingCheckTargets(a, placement, wait.Head, func(repo string, pull *TaskPull, number int) {
		target := repo
		if number > 0 {
			target = fmt.Sprintf("%s#%d", repo, number)
		}
		set := w.checkSet(repo, wait.Head)
		facts := w.checkFacts(set)
		if !scopeCurrent(set, facts) || set.Serial == 0 {
			wait.Unscoped = append(wait.Unscoped, target)
			return
		}
		var ids []string
		if number > 0 {
			var scoped bool
			if ids, scoped = w.taskPullChecks(set, facts, pull, number); !scoped {
				wait.Unscoped = append(wait.Unscoped, target)
				return
			}
		}
		if ids == nil {
			for _, check := range set.Checks {
				ids = append(ids, check.ID)
			}
		}
		for _, id := range ids {
			if waiting, _, _ := testingCheckVerdicts(set, []string{id}); waiting && !slices.Contains(wait.Undecided, id) {
				wait.Undecided = append(wait.Undecided, id)
			}
		}
	})
	return wait
}
