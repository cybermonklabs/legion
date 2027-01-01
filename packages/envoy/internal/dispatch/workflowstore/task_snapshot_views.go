package workflowstore

import (
	"context"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReadTaskRoles fills the snapshot's displayed roles, including cancelled tasks
// that never had an attempt. Only the selected slot may use the current plan role.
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
