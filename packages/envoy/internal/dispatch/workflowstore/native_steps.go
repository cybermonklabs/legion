package workflowstore

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RecordedStepPass is a task's standing passing decision, with the end of its run and the time at which
// the task closed.
type RecordedStepPass struct {
	RunID        string
	At, ClosedAt *time.Time
}

// IssueNativeSteps answers the runs that the page shows of the issue's attempts that the reader may
// see, numbered for the page. IssueStepsByWriter reads the runs that step nodes hold. If held, observe
// receives the run of every attempt, numbered among all of them, and the answer then also gives the
// standing pass of each task, without its time: that is the end of the run that the attempt and its
// node make together. It gives the recorded targets of each failed test and review that it shows, too.
// For a legacy round with several receipts, each check counts only failed attempts it attested.
func IssueNativeSteps(ctx context.Context, q store.Queryer, issue string, plans []MadePlan, visible func(string) bool, observe func(StepRead)) ([]StepRead, map[string]RecordedStepPass, map[string][]string, error) {
	stored, err := readTaskRuns(ctx, q, `select issue_key as issue, id from workflow_task_attempts where issue_key = $1`, issue)
	if err != nil {
		return nil, nil, nil, err
	}
	if observe != nil {
		for _, run := range nativeRuns(stored, plans) {
			observe(run)
		}
	}
	shown := nativeRuns(slices.DeleteFunc(stored, func(attempt storedTaskRun) bool { return !attempt.seen(visible) }), plans)
	if observe == nil {
		return shown, nil, nil, nil
	}
	passes, failures, err := recordedDecisions(ctx, q, issue, shown)
	return shown, passes, failures, err
}

func recordedDecisions(ctx context.Context, q store.Queryer, issue string, shown []StepRead) (map[string]RecordedStepPass, map[string][]string, error) {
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
	passes := make(map[string]RecordedStepPass)
	for i := range w.Attempts {
		attempt := &w.Attempts[i]
		if slot := w.Slot(attempt.TaskKey); attempt.PlanID != "" && attempt.PassStands && slot != nil {
			passes[slot.ID] = RecordedStepPass{RunID: attempt.ID, ClosedAt: slot.ClosedAt}
		}
	}
	failures, err := w.failedCheckTargets(ctx, q, shown)
	return passes, failures, err
}

func (w *TaskWorkflow) failedCheckTargets(ctx context.Context, q store.Queryer, shown []StepRead) (map[string][]string, error) {
	failures := make(map[string][]string)
	legacyReceipts := make(map[string]*TaskAttempt)
	for _, run := range shown {
		attempt := w.Attempt(run.ID)
		if run.Result != ResultFailed || attempt == nil || attempt.PlanID == "" || attempt.Report == nil {
			continue
		}
		if phase := StepPhase(run.Kind, run.Role, run.Type); phase != "test" && phase != "review" {
			continue
		}
		targets := w.byAttempt[attempt.ID].failedAttempts
		if targets == nil && len(attempt.Report.FailedTasks) != 0 {
			if named, valid := TaskFailureTargets(w, attempt, attempt.Report.FailedTasks); valid {
				targets = named
			}
		}
		if targets == nil {
			legacyReceipts[attempt.Report.ID] = attempt
			targets = []string{}
		}
		failures[attempt.ID] = targets
	}
	if len(legacyReceipts) == 0 {
		return failures, nil
	}
	if err := readLegacyFailureTargets(ctx, q, w.Issue, legacyReceipts, failures); err != nil {
		return nil, fmt.Errorf("read recorded targets of older failed checks: %w", err)
	}
	return failures, nil
}

func readLegacyFailureTargets(ctx context.Context, q store.Queryer, issue string, receipts map[string]*TaskAttempt, failures map[string][]string) error {
	rows, err := q.Query(ctx, `
		select report_id::text, target::text, cardinality(r.reports) > 1
		from workflow_task_failure_rounds r
		cross join lateral unnest(r.reports) report_id
		cross join lateral unnest(r.failed) target
		where r.issue_key = $1 and report_id = any($2::text[]::uuid[])
		union all
		select d.receipt::text, d.attempt::text, false from workflow_task_defects d
		where d.issue_key = $1 and d.receipt = any($2::text[]::uuid[])`, issue, slices.Collect(maps.Keys(receipts)))
	if err != nil {
		return err
	}
	var receipt, target string
	var sharedRound bool
	_, err = pgx.ForEachRow(rows, []any{&receipt, &target, &sharedRound}, func() error {
		attempt := receipts[receipt]
		if sharedRound && !slices.Contains(attempt.Inputs, AttemptInput{Attempt: target, Attests: true}) {
			return nil
		}
		failures[attempt.ID] = append(failures[attempt.ID], target)
		return nil
	})
	return err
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
	nodes, err := IssueStepsByWriter(ctx, q, w.Issue, writer, nil)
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
