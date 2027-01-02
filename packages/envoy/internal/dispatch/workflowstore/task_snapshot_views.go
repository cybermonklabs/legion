package workflowstore

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ProjectGoalTasks describes the selected plan's slots and their own runtime movements.
func (w *TaskWorkflow) ProjectGoalTasks() {
	if !w.Plan.TaskForm() {
		return
	}
	movements := make(map[string]*time.Time, len(w.Plan.Tasks))
	for _, task := range w.Plan.Tasks {
		movements[task.TaskKey()] = nil
	}
	for i := range w.Attempts {
		attempt := &w.Attempts[i]
		at, selected := movements[attempt.TaskKey]
		if !selected || attempt.PlanID != w.Plan.ID {
			continue
		}
		at = laterTaskMovement(at, attempt.StartedAt)
		for _, launch := range attempt.Launches {
			at = laterTaskMovement(at, launch.EndedAt)
		}
		if attempt.Step != nil {
			at = laterTaskMovement(at, attempt.Step.EndedAt)
		}
		movements[attempt.TaskKey] = laterTaskMovement(at, w.goalTaskMergeTime(attempt))
	}
	for _, task := range w.Plan.Tasks {
		if slot := w.Slot(task.TaskKey()); slot != nil {
			slot.State = w.goalTaskState(slot)
			if at := movements[slot.Key]; at != nil {
				slot.LastMovedAt = new(at.UTC())
			}
		}
	}
}

func laterTaskMovement(latest, at *time.Time) *time.Time {
	if at != nil && (latest == nil || at.After(*latest)) {
		return at
	}
	return latest
}

func (w *TaskWorkflow) goalTaskMergeTime(attempt *TaskAttempt) *time.Time {
	if !PlanTask(attempt.Definition).ProducesWork() && attempt.Definition.Role != "merger" {
		return nil
	}
	if attempt.Report != nil {
		return w.pullFacts(w.DeliveryPull(attempt)).mergedAt
	}
	launch := attempt.LatestLaunch()
	if launch == nil || launch.Placement == nil || launch.Placement.RepositoryID <= 0 || launch.Placement.PullID <= 0 {
		return nil
	}
	var merged *time.Time
	for pull := range w.pullObservations() {
		facts := w.pullFacts(pull)
		if facts.repositoryID == launch.Placement.RepositoryID && facts.pullRequestID == launch.Placement.PullID &&
			facts.mergedAt != nil && (merged == nil || facts.mergedAt.Before(*merged)) {
			merged = facts.mergedAt
		}
	}
	return merged
}

func (w *TaskWorkflow) goalTaskState(slot *TaskSlot) string {
	attempt := w.TaskResultAttempt(slot)
	switch {
	case slot.Cancelled:
		return "left"
	case !w.Open || slot.CompletedWithoutCommit || slot.Child != nil && !slot.Child.Open && slot.Child.Status == "done":
		return "done"
	case slot.ClosedAt != nil:
		return "stopped"
	case slot.ReleaseRequired:
		return "held"
	case attempt == nil:
		return "waiting"
	case attempt.PassStands:
		if !slot.Ready && !slot.LaunchReady && (slot.DeliveryReady == nil || *slot.DeliveryReady) && !w.AttestationPending(slot, attempt) {
			return "done"
		}
		return "passed"
	case attempt.Current && attempt.Report == nil:
		if launch := attempt.LatestLaunch(); launch != nil && !launch.Retired && launch.EndedAt == nil && launch.ScopeEndedAt == nil {
			return "running"
		}
	}
	return "waiting"
}

// AttestationPending reports whether attempt, the passing result of slot, can still be failed by a
// task that attests the slot. A pass stands as soon as it is recorded, but an attesting report of
// verdict fail that names the slot ends the attempt and gives the slot another (TaskFailureTargets),
// so while an attester can still do that the slot has passed and not ended. The board's state
// (goalTaskState) and the daemon's task-finished notice, which reads that state, rest on this one
// rule. It holds in either of two cases.
//
// (A) An attempt that took attempt as an attested input can still report on it (attestationOpen).
// This reads the attempt's saved inputs and not the plan. A plan edit that removes the attests edge
// keeps the attester's slot and its launch, the report path still takes that launch, and a fail
// resolves its targets from the attempt's saved inputs, so the plan alone would read the slot done
// while that attester can still fail it.
//
// (B) A local task of the selected plan that attests the slot has still to take an attempt that
// attests attempt: its slot runs (taskSlotRuns), its result attempt (TaskResultAttempt) is missing
// or its pass does not stand, and the attempt its slot holds is not stuck (attestationStuck). (B)
// counts such a task also where one of its attempts already took attempt as an attested input. That
// attempt can stop being current without settling attempt: a release clears the slot's attempt
// before it reports (OpenTask), and a stale decision leaves it a report with no pass. In both the
// task takes another attempt over attempt (readyForTaskInputs), and (A) no longer sees the first.
//
// Each exclusion is a task that will fail no pass of the slot. A task that is cancelled, closed or
// completed without a commit runs no more. A delegated task (ChildIssue) takes no attempt in this
// issue. A task whose result stands is not taken again, also where it took the slot only as a need
// before a plan edit made it attest the slot, so that pass is all the attestation the slot gets. An
// attempt the fold revoked may no longer report. A review whose pass waits for CI at a head its pull
// request has left waits for evidence that can never arrive (reviewPassAtALeftHead, read as
// FinishFailureRounds reads it), and its task takes no other attempt while its slot holds that one.
func (w *TaskWorkflow) AttestationPending(slot *TaskSlot, attempt *TaskAttempt) bool {
	if slot == nil || attempt == nil || !w.Plan.TaskForm() {
		return false
	}
	attested := AttemptInput{Attempt: attempt.ID, Attests: true}
	for i := range w.Attempts {
		if a := &w.Attempts[i]; slices.Contains(a.Inputs, attested) && w.attestationOpen(a) {
			return true
		}
	}
	for _, task := range w.Plan.Tasks {
		if task.ChildIssue != "" || !slices.ContainsFunc(task.Attests, func(slug string) bool {
			input := w.PlanTask(slug)
			return input != nil && input.TaskKey() == slot.Key
		}) {
			continue
		}
		attester := w.Slot(task.TaskKey())
		if !taskSlotRuns(attester) || w.attestationStuck(w.Attempt(attester.Attempt)) {
			continue
		}
		if result := w.TaskResultAttempt(attester); result == nil || !result.PassStands {
			return true
		}
	}
	return false
}

func (w *TaskWorkflow) attestationOpen(a *TaskAttempt) bool {
	if !a.Current || !taskSlotRuns(w.Slot(a.TaskKey)) || w.attestationStuck(a) {
		return false
	}
	return a.Report == nil || a.Decision == report.TaskWaiting
}

func (w *TaskWorkflow) attestationStuck(a *TaskAttempt) bool {
	return a != nil && (w.RevokedByFold(a) || a.Decision == report.TaskWaiting && w.reviewPassAtALeftHead(a))
}

func taskSlotRuns(slot *TaskSlot) bool {
	return slot != nil && !slot.Cancelled && slot.ClosedAt == nil && !slot.CompletedWithoutCommit
}

// ReadTaskRoles fills the slot's displayed role. For a removed slot it also
// shows whether a plan document supplied its task definition.
func (w *TaskWorkflow) ReadTaskRoles(ctx context.Context, q store.Queryer) error {
	var missing map[string]*TaskSlot
	for i := range w.Tasks {
		slot := &w.Tasks[i]
		if task := w.PlanTask(slot.ID); task != nil && task.TaskKey() == slot.Key {
			slot.Role = task.Role
		} else {
			if missing == nil {
				missing = make(map[string]*TaskSlot)
			}
			missing[slot.Key] = slot
		}
	}
	if len(missing) == 0 {
		return nil
	}
	plans, err := IssuesPlans(ctx, q, []string{w.Issue})
	if err != nil {
		return err
	}
	for _, version := range slices.Backward(plans[w.Issue].Versions) {
		for _, task := range version.Plan.Tasks {
			key := task.TaskKey()
			if slot := missing[key]; slot != nil && task.Role != "" {
				slot.Role = task.Role
				slot.Authored = slot.Cancelled && task.BlockID != ""
				delete(missing, key)
			}
		}
		if len(missing) == 0 {
			break
		}
	}
	for _, slot := range missing {
		if attempt := w.ReleaseOwner(slot); attempt != nil {
			slot.Role = attempt.Definition.Role
		}
	}
	return nil
}

// KeepStepsByWriter keeps of the historical runs those whose maker is visible, and numbers them anew. It is for an answer
// alone: a decision needs every run.
func (w *TaskWorkflow) KeepStepsByWriter(visible func(model.Actor) bool) {
	if len(w.positionalSteps) == 0 {
		return
	}
	var left []Step
	for _, step := range w.positionalSteps {
		if visible(step.MadeBy) {
			left = append(left, step.Step)
		}
	}
	records := make(map[string]model.StepRecord, len(left))
	for _, step := range withAttempts(left) {
		records[step.ID] = step.Record()
	}
	kept := make([]TaskAttempt, 0, len(w.Attempts))
	for _, attempt := range w.Attempts {
		if attempt.Step != nil && attempt.TaskKey == "" {
			record, shown := records[attempt.ID]
			if !shown {
				continue
			}
			attempt.Step = &record
		}
		state := w.byAttempt[attempt.ID]
		state.index = len(kept)
		w.byAttempt[attempt.ID] = state
		kept = append(kept, attempt)
	}
	w.Attempts = kept
	maps.DeleteFunc(w.byAttempt, func(id string, state taskAttemptState) bool {
		return state.index >= len(kept) || kept[state.index].ID != id
	})
}

func (w *TaskWorkflow) FilterTaskTeamIdentity(visible func(string) bool) {
	for i := range w.Attempts {
		attempt := &w.Attempts[i]
		if attempt.TeamProject != "" && attempt.TeamProject != w.Project && !visible(attempt.TeamProject) {
			attempt.TeamProject, attempt.TeamIssue, attempt.TeamRun = "", "", ""
			attempt.CustodyPrevious, attempt.PreparedPlacement, attempt.Definition.Agent = nil, nil, ""
			for j := range attempt.Launches {
				launch := &attempt.Launches[j]
				launch.Session, launch.Agent, launch.Placement = "", "", nil
			}
			if attempt.Report != nil {
				attempt.Report.Session = ""
			}
			if slot := w.Slot(attempt.TaskKey); slot != nil && slot.Attempt == attempt.ID {
				slot.TeamRun = ""
			}
		}
	}
}

func (w *TaskWorkflow) ExposeOutsideLaunchBindings(ownsProject func(string) bool) {
	for i := range w.Attempts {
		attempt := &w.Attempts[i]
		if attempt.TeamProject == "" || attempt.TeamIssue == "" || attempt.TeamIssue == w.Issue || !ownsProject(attempt.TeamProject) {
			continue
		}
		for j := range attempt.Launches {
			launch := &attempt.Launches[j]
			launch.BindingID = w.launchBinding(attempt.ID, launch.Number)
		}
	}
}

// launchBinding is the binding saved with an attempt's launch. The snapshot serves it only
// through ExposeOutsideLaunchBindings.
func (w *TaskWorkflow) launchBinding(attempt string, number int64) string {
	return w.byAttempt[attempt].launchBindings[number]
}

// LaunchHasBinding compares an input with the saved binding without exposing it on the snapshot.
func (w *TaskWorkflow) LaunchHasBinding(attempt string, number int64, binding string) bool {
	return binding != "" && w.launchBinding(attempt, number) == binding
}
