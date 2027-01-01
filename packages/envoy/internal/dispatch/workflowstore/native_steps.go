package workflowstore

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// IssueNativeSteps answers the runs that the page shows of the issue's attempts that the reader may
// see, numbered for the page. IssueStepsByWriter reads the runs that step nodes hold.
func IssueNativeSteps(ctx context.Context, q store.Queryer, issue string, plans []MadePlan, visible func(string) bool) ([]StepRead, error) {
	stored, err := readTaskRuns(ctx, q, `select issue_key as issue, id from workflow_task_attempts where issue_key = $1`, issue)
	if err != nil {
		return nil, err
	}
	return nativeRuns(slices.DeleteFunc(stored, func(attempt storedTaskRun) bool { return !attempt.seen(visible) }), plans), nil
}

// ProjectNativeSteps adds Step records for views of native attempts. It uses
// each attempt's own plan and the event that accepted its exact report, lays an imported attempt
// over its step node (OverNode), and numbers the attempts alone. visible answers whether the reader
// sees the project whose agents run an attempt, and writer whether the reader sees the node that an
// actor wrote.
func (w *TaskWorkflow) ProjectNativeSteps(ctx context.Context, q store.Queryer, visible func(string) bool, writer func(model.Actor) bool) error {
	var stored []storedTaskRun
	for _, attempt := range w.Attempts {
		run := storedTaskRun{issue: w.Issue, project: w.Project, attempt: attempt, decision: w.byAttempt[attempt.ID].decision}
		if attempt.Step != nil || len(attempt.Launches) == 0 || !run.seen(visible) {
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
		if at := slices.IndexFunc(nodes, func(node StepRead) bool { return node.ID == run.ID }); at >= 0 {
			attempt := run.Attempt
			run = OverNode(nodes[at], run)
			run.Attempt = attempt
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
