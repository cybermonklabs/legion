package workflowstore

import (
	"context"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RecordedStepPass is a task's standing passing decision, with the end of its run and the time at which
// the task closed.
type RecordedStepPass struct {
	RunID        string
	At, ClosedAt *time.Time
}

// StandingPasses answers the standing pass of each task that attempts of the issue hold, without its
// time: that is the end of the run that the attempt and its node make together. attempted names each
// task of which an attempt began, and no task that step records alone hold.
func StandingPasses(ctx context.Context, q store.Queryer, issue string) (passes map[string]RecordedStepPass, attempted map[string]bool, err error) {
	held, err := IssueHasTaskAttempts(ctx, q, issue)
	if err != nil || !held {
		return nil, nil, err
	}
	w, err := readTaskWorkflowFacts(ctx, q, issue)
	if err != nil {
		return nil, nil, err
	}
	if w.Plan.TaskForm() {
		if err := w.deriveSelectedTaskStanding(ctx, q); err != nil {
			return nil, nil, err
		}
	}
	passes, attempted = make(map[string]RecordedStepPass), make(map[string]bool)
	for i := range w.Attempts {
		attempt := &w.Attempts[i]
		if attempt.Step == nil && slices.ContainsFunc(attempt.Launches, func(launch AttemptLaunch) bool { return launch.Session != "" }) {
			attempted[attempt.Task] = true
		}
		if slot := w.Slot(attempt.TaskKey); attempt.PlanID != "" && attempt.PassStands && slot != nil {
			passes[slot.ID] = RecordedStepPass{RunID: attempt.ID, ClosedAt: slot.ClosedAt}
		}
	}
	return passes, attempted, nil
}

// ProjectNativeSteps adds Step records for views of native attempts. It uses
// each attempt's own plan and the event that accepted its exact report, lays an imported attempt
// over its step node (OverNode), and gives each run the number that IssuesRuns gives it. visible answers whether
// the reader sees the project whose agents run an attempt, and writer whether the reader sees the node that an
// actor wrote: an attempt whose node is hidden gets the record of an attempt that has none.
func (w *TaskWorkflow) ProjectNativeSteps(ctx context.Context, q store.Queryer, visible func(string) bool, writer func(model.Actor) bool) error {
	var stored []storedTaskRun
	for _, attempt := range w.Attempts {
		run := storedTaskRun{issue: w.Issue, project: w.Project, attempt: attempt, decision: w.byAttempt[attempt.ID].decision}
		if attempt.Step != nil || !run.seen(visible) {
			continue
		}
		stored = append(stored, run)
	}
	if len(stored) == 0 {
		return nil
	}
	nodes, err := IssueStepsByWriter(ctx, q, w.Issue, writer)
	if err != nil {
		return err
	}
	plans, err := IssuesPlans(ctx, q, []string{w.Issue})
	if err != nil {
		return err
	}
	if err := acceptRunReports(ctx, q, stored); err != nil {
		return err
	}
	for _, run := range nativeRuns(stored, plans[w.Issue].Versions) {
		if !run.begun() {
			continue
		}
		if at := slices.IndexFunc(nodes, func(node StepRead) bool { return node.ID == run.ID }); at >= 0 {
			run = OverNode(nodes[at], run)
		}
		record := run.Record()
		w.Attempt(run.ID).Step = &record
	}
	return nil
}

type nativeStepOrdinal struct {
	generation int64
	task, kind string
}

func nativeStepPlacement(taskKey string) (kind string, place int) {
	if duty, generated := generatedTaskOf(taskKey); generated {
		switch duty.role {
		case generatedMerger:
			return StepKindMerge, 0
		case generatedRetro:
			return StepKindRetro, 0
		}
	}
	return StepKindStep, 1
}
