package workflowstore

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

// OutsideGrantRecoverable checks the eligibility of an existing grant after
// the caller and source approval have been checked. A team can retain custody
// of a selected plan without having started a planner.
func (w *TaskWorkflow) OutsideGrantRecoverable(a *TaskAttempt) bool {
	if a != nil && a.TaskKey == PlanningTaskKey && w.Plan != nil && a.LatestLaunch() == nil {
		slot := w.PlanCustody
		return w.Open && slot.Attempt == a.ID && slot.ClosedAt == nil && !slot.Cancelled &&
			a.Current && !w.RevokedByFold(a) && a.Report == nil && !w.InputsHeld(a.TaskKey, a.ID, a.Inputs)
	}
	return w.LaunchAllowed(a)
}

// RetainsOutsideLaunch identifies a confirmed launch that still belongs to a different
// executing issue after its source is cancelled. The caller checks that team's authority.
func (w *TaskWorkflow) RetainsOutsideLaunch(a *TaskAttempt, number int64) bool {
	latest := w.retainedOutsideLaunch(a, number)
	return latest != nil && latest.Session != ""
}

// RetainedOutsideLaunchReady checks that the original execution can keep using its inputs.
func (w *TaskWorkflow) RetainedOutsideLaunchReady(a *TaskAttempt, number int64) bool {
	return w.RetainsOutsideLaunch(a, number) && a.LatestLaunch().ScopeEndedAt == nil && w.launchAllowed(a, true, false)
}

// PreparedOutsideRegistrationReady permits the original holder to complete the existing launch binding.
func (w *TaskWorkflow) PreparedOutsideRegistrationReady(a *TaskAttempt, number, readiness int64) bool {
	latest := w.retainedOutsideLaunch(a, number)
	return latest != nil && latest.Session == "" && latest.Placement != nil &&
		latest.EndedAt == nil && latest.ScopeEndedAt == nil && latest.ReadinessRevision == readiness && w.launchAllowed(a, true, false)
}

func (w *TaskWorkflow) retainedOutsideLaunch(a *TaskAttempt, number int64) *AttemptLaunch {
	if !w.cancelledClose || a == nil || !a.Current || w.RevokedByFold(a) || a.Report != nil ||
		a.TeamIssue == "" || a.TeamIssue == w.Issue {
		return nil
	}
	latest := a.LatestLaunch()
	if latest == nil || latest.Number != number || latest.Retired {
		return nil
	}
	return latest
}

// LaunchAllowed reports whether the selected attempt can confirm a launch.
func (w *TaskWorkflow) LaunchAllowed(a *TaskAttempt) bool {
	return w.launchAllowed(a, false, false)
}

func (w *TaskWorkflow) launchAllowed(a *TaskAttempt, retainedOutside, replayMerger bool) bool {
	if a == nil || !a.Current || w.RevokedByFold(a) || a.Report != nil || w.InputsHeld(a.TaskKey, a.ID, a.Inputs) {
		return false
	}
	if w.HeldRetro(a) || retainedOutside && IsGeneratedRetro(a) {
		return w.retroMayLaunch(a)
	}
	if w.ConvertedMerger(a) && !w.convertedMergerMayLaunch(a) {
		return false
	}
	if !w.Open && !retainedOutside {
		return false
	}
	if a.TaskKey == PlanningTaskKey {
		return w.Plan == nil || a.LatestLaunch() != nil
	}
	slot, task := w.MatchTask(a.TaskKey)
	if task == nil || task.TaskKey() != a.TaskKey || w.heldForNextChange(slot) {
		return false
	}
	dependencies, ready := w.DependencyInputs(*task)
	if retained, ok := w.retainedDependencies[a.ID]; ok && task.ChildIssue == "" {
		dependencies, ready = retained.inputs, retained.ready
	}
	if !ready || !slices.Equal(dependencies, a.Definition.DependencyInputs) {
		return false
	}
	if slices.ContainsFunc(w.FailureRounds, func(r TaskFailureRound) bool {
		return slices.Contains(r.Members, a.ID) && !slices.Contains(r.Released, a.ID)
	}) {
		return true
	}
	expected, ready := w.taskInputs(*task, replayMerger)
	return ready && sameAttemptInputs(expected, a.Inputs)
}

// LaunchNeedsAssignedChecker checks the implementation type that only the repository could supply.
// Existing sessions keep the authority they had when they started.
func (w *TaskWorkflow) LaunchNeedsAssignedChecker(a *TaskAttempt, resolved PlanTask, launch RunLaunch) bool {
	if w.Plan == nil || !w.NeedsIndependentPass(resolved) || PlanTask(a.Definition).ProducesWork() ||
		slices.ContainsFunc(a.Launches, func(l AttemptLaunch) bool { return l.Session != "" }) {
		return false
	}
	// The daemon can start the process after typed confirmation and register its session later.
	if held := a.LatestLaunch(); held != nil && !held.Retired && held.Number == launch.Number &&
		report.IsProducerTask("", held.RoleType, nil) && w.LaunchHasBinding(a.ID, launch.Number, launch.BindingID) {
		return false
	}
	selected := w.Plan.TaskByKey(a.TaskKey)
	return selected != nil && !planAttestations(w.Plan)[selected.ID]
}

func (w *TaskWorkflow) MatchesCurrentInputs(a *TaskAttempt) bool {
	_, task := w.MatchTask(a.TaskKey)
	if task == nil || task.TaskKey() != a.TaskKey {
		return false
	}
	expected, ready := w.taskInputs(*task, false)
	return ready && sameAttemptInputs(expected, a.Inputs)
}

func (w *TaskWorkflow) taskInputs(task PlanTask, replayMerger bool) ([]AttemptInput, bool) {
	if duty, merge := w.explicitMergeDuty(task); merge {
		return w.generatedInputs(duty, replayMerger)
	}
	if duty, generated := generatedTaskOf(task.TaskKey()); generated {
		return w.generatedInputs(duty, replayMerger)
	}
	return w.CurrentInputs(task)
}

func (w *TaskWorkflow) readyForTaskInputs(slot *TaskSlot, inputs []AttemptInput) bool {
	if w.InputsHeld(slot.Key, "", inputs) || slot.Attempt == "" && w.byTaskKey[slot.Key].failedWhenClosed {
		return false
	}
	a := w.TaskResultAttempt(slot)
	if a == nil {
		if len(w.FailureRounds) > 0 {
			if released := w.releasedTaskAttempt(slot); released != nil {
				return !slices.ContainsFunc(w.FailureRounds, func(round TaskFailureRound) bool {
					return slices.Contains(round.Failed, released.ID)
				})
			}
		}
		return true
	}
	latest := a.LatestLaunch()
	// A report does not establish that a confirmed outside launch and its work have ended.
	if a.TeamIssue != "" && a.TeamIssue != w.Issue && slot.Attempt == a.ID && latest != nil && !latest.Retired {
		return false
	}
	if a.Report == nil {
		dependencies := w.dependencies[slot.Key].inputs
		retained, kept := w.retainedDependencies[a.ID]
		if kept {
			dependencies = retained.inputs
		}
		return (latest == nil || latest.Retired || latest.Session == "") && (kept && !retained.ready ||
			!sameAttemptInputs(inputs, a.Inputs) || !slices.Equal(dependencies, a.Definition.DependencyInputs))
	}
	if w.returnableAttempt(a) && slices.ContainsFunc(w.FailureRounds, func(round TaskFailureRound) bool {
		return slices.Contains(round.Failed, a.ID) && w.roundInputsCurrent(round)
	}) {
		return false
	}
	if a.PassStands || w.authoredFailureStands(a) {
		return false
	}
	if definition := w.TaskForAttempt(a); slot.Attempt == "" && slot.ReleaseID != "" && (latest == nil || latest.Retired) &&
		definition.Testing() && !definition.ProducesWork() && a.CheckSerial > 0 &&
		w.byAttempt[a.ID].decision == report.TaskPass && !w.testingInputsMatchPlan(a) {
		_, selected := w.MatchTask(slot.Key)
		return selected != nil && selected.withRoleTypeFrom(a).Testing() && !selected.ProducesWork()
	}
	// Run again on the same inputs, the test would read the same closed pull requests and wait for ever.
	if a.Decision == report.TaskStale && sameAttemptInputs(inputs, a.Inputs) && w.testReadsClosedPulls(a) {
		return false
	}
	// A waiting decision settles only while its inputs stand (SettleReviewChecks), or as an
	// unreleased member of an open failure round, which waits for it (FinishFailureRounds). Past
	// both it can never settle, so it no longer holds the slot. A changed check also releases it to
	// run again.
	member := slices.ContainsFunc(w.FailureRounds, func(round TaskFailureRound) bool {
		return slices.Contains(round.Members, a.ID) && !slices.Contains(round.Released, a.ID) && w.roundInputsCurrent(round)
	})
	return !a.Delivered && (a.Decision != report.TaskWaiting || w.changedCheckAwaitsRun(a) || !w.InputsCurrent(a) && !member)
}

func (w *TaskWorkflow) authoredFailureStands(a *TaskAttempt) bool {
	if a == nil || a.Definition.Check == nil || a.Report == nil || a.Decision != report.TaskFail {
		return false
	}
	task := w.Plan.TaskByKey(a.TaskKey)
	if task == nil || task.Check == nil {
		return false
	}
	before, selected := a.Definition.Check, task.Check
	return before.Issue == selected.Issue && before.Artifact == selected.Artifact && before.Block == selected.Block &&
		(before.BlockVersion == selected.BlockVersion || before.Words == selected.Words) && w.InputsCurrent(a)
}

func sameAttemptInputs(expected, saved []AttemptInput) bool {
	return len(expected) == len(saved) && !slices.ContainsFunc(expected, func(edge AttemptInput) bool {
		return !slices.Contains(saved, edge)
	})
}

// CheckInputRevisionMatches verifies the exact commit of each contribution on the bound pull request.
func (w *TaskWorkflow) CheckInputRevisionMatches(attempt *TaskAttempt, placement *report.Placement, task PlanTask) bool {
	if !task.Checking() || task.ProducesWork() || placement.PullRequest == 0 {
		return true
	}
	seen := make(map[string]bool)
	var matches func(*TaskAttempt) bool
	matches = func(input *TaskAttempt) bool {
		if input == nil || seen[input.ID] {
			return true
		}
		seen[input.ID] = true
		if pull := w.ReportedPull(input); pull != nil && w.suppliesPullOutput(input, pull) &&
			pull.Number == placement.PullRequest && strings.EqualFold(pull.Repository, placement.Repository) {
			return input.Report.Commit == placement.Revision
		}
		return !slices.ContainsFunc(input.Inputs, func(edge AttemptInput) bool {
			return !matches(w.Attempt(edge.Attempt))
		})
	}
	return matches(attempt)
}
