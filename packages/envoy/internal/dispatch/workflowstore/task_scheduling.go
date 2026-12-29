package workflowstore

import (
	"slices"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

// ProjectTaskScheduling records the graph inputs a daemon needs to choose task effects.
func (w *TaskWorkflow) ProjectTaskScheduling() {
	if w.Plan == nil || !w.Plan.TaskForm() {
		return
	}
	for i := range w.Tasks {
		slot := &w.Tasks[i]
		task := w.PlanTask(slot.ID)
		if task == nil || task.TaskKey() != slot.Key {
			continue
		}
		dependencies, ready := w.DependencyInputs(*task)
		facts := &report.TaskSchedulingFacts{
			Inputs: []report.TaskInputFacts{}, DependenciesStand: ready, HeldDependencyMatch: ready,
			NextChange: w.FixesDefect(slot) != "", PriorChangeOwed: w.nextChangeHeld, FailedWhenClosed: w.byTaskKey[slot.Key].failedWhenClosed,
		}
		if a := w.TaskResultAttempt(slot); a != nil {
			facts.ResultAttempt = a.ID
			facts.HeldDependencyMatch = ready && slices.Equal(dependencies, a.Definition.DependencyInputs)
			launch, definition := a.LatestLaunch(), PlanTask(a.Definition)
			facts.TestingInputsMoved = slot.Attempt == "" && slot.ReleaseID != "" && (launch == nil || launch.Retired) &&
				definition.Testing() && !definition.ProducesWork() && a.CheckSerial > 0 &&
				w.byAttempt[a.ID].decision == report.TaskPass && !w.testingInputsMatchPlan(a) &&
				task.Testing() && !task.ProducesWork()
		}
		if released := w.releasedTaskAttempt(slot); released != nil {
			facts.ReleasedAttempt = released.ID
		}
		if duty, generated := generatedTaskOf(slot.Key); generated {
			facts.InputGraphComplete = true
			facts.Generated, facts.Inputs = w.generatedScheduling(duty)
		} else {
			facts.InputGraphComplete = w.visitLocalTaskInputs(*task, func(input *PlanTask, attests bool) bool {
				observed := report.TaskInputFacts{Attests: attests, RequiresDelivery: w.needsTaskDelivery(*task, *input)}
				if input.ChildIssue != "" {
					observed.Delegated = true
					observed.DelegatedStands = w.dependencies[input.TaskKey()].delegated != nil
				} else {
					source := w.Slot(input.TaskKey())
					observed.WithoutCommit = w.completedWithoutCommitSatisfies(*task, *input, source, attests)
					if result := w.TaskResultAttempt(source); result != nil {
						observed.Attempt = result.ID
						observed.ReviewOwed = !w.reviewReadyForSuccessor(result)
					}
				}
				facts.Inputs = append(facts.Inputs, observed)
				return true
			})
		}
		slot.Scheduling = facts
	}
}

func (w *TaskWorkflow) generatedScheduling(duty generatedTask) (*report.GeneratedTaskFacts, []report.TaskInputFacts) {
	facts := &report.GeneratedTaskFacts{Duty: duty.role}
	inputs := []report.TaskInputFacts{}
	task, source := w.generatedSource(duty)
	if source == nil {
		return facts, inputs
	}
	facts.Source = source.ID
	inputs = append(inputs, report.TaskInputFacts{Attempt: source.ID, ReviewOwed: !w.reviewReadyForSuccessor(source)})
	if source.Delivered || duty.role == generatedProduction {
		return facts, inputs
	}
	pull := w.ReportedPull(source)
	facts.CurrentPull = pull == nil && ResultPullRequest(source) == nil && task.Merges != nil ||
		pull != nil && pull.State == "open" && w.pullHoldsReport(pull, source.Report)
	facts.MergeChecksStand = pull == nil || w.PullChecksAllowMerge(pull) || w.forwardMergeKeepsChecks(source, pull)
	facts.JoinedCarryOwed = pull != nil && w.NeedsJoinedCarry(source, pull)
	included, checks := mergePlanTasks(w.Plan, *task)
	for _, check := range checks {
		slot := w.Slot(check.TaskKey())
		if slot == nil || slot.Cancelled {
			continue
		}
		observed := report.TaskInputFacts{Independent: check.Role != "acceptance"}
		if a := w.TaskResultAttempt(slot); a != nil {
			observed.Attempt = a.ID
			observed.ReviewOwed = !w.reviewReadyForSuccessor(a) || pull != nil && !w.pullHoldsReport(pull, a.Report)
		}
		inputs = append(inputs, observed)
	}
	for _, contribution := range included {
		if w.NeedsIndependentPass(contribution) {
			facts.IndependentRequired = append(facts.IndependentRequired, contribution.TaskKey())
		}
	}
	return facts, inputs
}

func (w *TaskWorkflow) projectOpenRoundStanding() {
	if len(w.FailureRounds) == 0 {
		return
	}
	for i := range w.Attempts {
		a := &w.Attempts[i]
		a.InputsSuperseded = a.Report != nil && a.Decision == report.TaskFail && !w.InputsCurrent(a)
	}
	failed := make(map[string]bool)
	for _, round := range w.FailureRounds {
		for _, id := range round.Members {
			member := w.Attempt(id)
			if member == nil || !member.InputsSuperseded {
				continue
			}
			for _, target := range round.Failed {
				if w.roundMemberFailure(round, member, target) {
					member.ContinuingFailures = unionTaskIDs(member.ContinuingFailures, []string{target})
				}
			}
		}
		for _, id := range round.Failed {
			a := w.Attempt(id)
			if a == nil || a.Delivered || !w.currentRoundFailure(round, id) {
				continue
			}
			if w.TaskResultAttempt(w.Slot(a.TaskKey)) == a || !w.inputStillStands(a) {
				failed[id] = true
			}
		}
	}
	if len(failed) == 0 {
		return
	}
	seen := make(map[string]bool)
	var reachesFailure func(*TaskAttempt) bool
	reachesFailure = func(a *TaskAttempt) bool {
		if a == nil || a.Delivered {
			return false
		}
		if seen[a.ID] {
			return failed[a.ID]
		}
		seen[a.ID] = true
		failed[a.ID] = failed[a.ID] || slices.ContainsFunc(a.Inputs, func(edge AttemptInput) bool {
			return reachesFailure(w.Attempt(edge.Attempt))
		})
		return failed[a.ID]
	}
	for i := range w.Attempts {
		a := &w.Attempts[i]
		if a.PassStands && reachesFailure(a) {
			a.PassStands = false
		}
	}
}
