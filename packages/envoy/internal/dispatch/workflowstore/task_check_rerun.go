package workflowstore

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// DecidedCheckSerial is the check serial at commit when a is a review whose work no testing task
// attests, so the review decides that work's checks, and they all pass there. Otherwise it is 0.
func (w *TaskWorkflow) DecidedCheckSerial(a *TaskAttempt, placement *report.Placement, commit string) int64 {
	if !w.reviewDecidesChecks(a) {
		return 0
	}
	decision, serial, _ := w.TestingDecision(a, placement, commit)
	if decision != report.TaskPass {
		return 0
	}
	return serial
}

func (w *TaskWorkflow) reviewDecidesChecks(a *TaskAttempt) bool {
	task := PlanTask(a.Definition)
	if !task.ReviewsWork() || w.Plan == nil {
		return false
	}
	return !slices.ContainsFunc(w.Plan.Tasks, func(other PlanTask) bool {
		return other.Testing() && (len(other.Attests) == 0 || slices.ContainsFunc(other.Attests, func(id string) bool { return slices.Contains(task.Attests, id) }))
	})
}

func (w *TaskWorkflow) reviewCheckRunOwed(a *TaskAttempt) bool {
	latest := a.LatestLaunch()
	return a.Report != nil && a.CheckSerial > 0 && w.byAttempt[a.ID].decision == report.TaskPass &&
		latest != nil && latest.Placement != nil && uint64(latest.Number) == a.Report.Launch &&
		!slices.ContainsFunc(w.FailureRounds, func(round TaskFailureRound) bool { return slices.Contains(round.Members, a.ID) }) &&
		w.reviewDecidesChecks(a) && w.checkAwaitsRun(a, latest.Placement, a.Report.Commit)
}

func (w *TaskWorkflow) changedCheckAwaitsRun(a *TaskAttempt) bool {
	latest := a.LatestLaunch()
	if a.Decision != report.TaskWaiting || w.byAttempt[a.ID].decision != report.TaskPass ||
		latest == nil || latest.Placement == nil || uint64(latest.Number) != a.Report.Launch {
		return false
	}
	if PlanTask(a.Definition).Testing() {
		return w.checkAwaitsRun(a, latest.Placement, testedHead(a, latest.Placement))
	}
	return w.reviewCheckRunOwed(a)
}

func (w *TaskWorkflow) checkAwaitsRun(a *TaskAttempt, placement *report.Placement, head string) bool {
	awaits := false
	w.visitTestingCheckTargets(a, placement, head, func(repo string, pull *TaskPull, number int) {
		set := w.checkSet(repo, head)
		if set == nil {
			return
		}
		facts := w.checkFacts(set)
		if !scopeCurrent(set, facts) {
			return
		}
		var ids []string
		if number > 0 {
			var known bool
			if ids, known = w.taskPullChecks(set, facts, pull, number); !known {
				return
			}
		}
		awaits = awaits || slices.ContainsFunc(set.Checks, func(check TaskCheck) bool {
			return (ids == nil || slices.Contains(ids, check.ID)) && check.CI == "" && check.Cursor != 0 &&
				check.State == model.PassStandsNo && check.Reason == model.PassSubjectReasonNoResult
		})
	})
	return awaits
}
