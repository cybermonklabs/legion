package workflowstore

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RecordedStepPass is a task's standing passing decision and its stored clocks.
type RecordedStepPass struct {
	RunID        string
	At, ClosedAt *time.Time
}

// IssueNativeSteps returns the caller's visible attempts. When observe is set,
// it also observes every projected run and returns the standing passes and recorded failure targets.
// For a legacy round with several receipts, each check counts only failed attempts it attested.
func IssueNativeSteps(ctx context.Context, q store.Queryer, issue string, plans []MadePlan, visible func(string) bool, observe func(model.StepRecord), hiddenPull func(string, StepPullRequest)) ([]model.StepRecord, map[string]RecordedStepPass, map[string][]string, error) {
	held, err := IssueHasTaskAttempts(ctx, q, issue)
	if err != nil || !held {
		return nil, nil, nil, err
	}
	w, err := readTaskWorkflowFacts(ctx, q, issue)
	if err != nil {
		return nil, nil, nil, err
	}
	if observe != nil && w.Plan.TaskForm() {
		if err := w.deriveSelectedTaskStanding(ctx, q); err != nil {
			return nil, nil, nil, err
		}
	}
	projectionSight := visible
	if observe != nil {
		projectionSight = func(string) bool { return true }
	}
	if err := w.ProjectNativeSteps(ctx, q, plans, projectionSight); err != nil {
		return nil, nil, nil, err
	}
	if hiddenPull != nil {
		for i := range w.Attempts {
			attempt := &w.Attempts[i]
			if attempt.PlanID == "" || w.attemptVisible(attempt, visible) {
				continue
			}
			if launch := nativeStepLaunch(attempt); launch != nil && launch.Session != "" {
				if pull := nativeStepPull(attempt, launch); pull != nil {
					hiddenPull(attempt.Task, *pull)
				}
			}
		}
	}
	steps := make([]model.StepRecord, 0, len(w.Attempts))
	var passes map[string]RecordedStepPass
	var failures map[string][]string
	legacyReceipts := make(map[string]*TaskAttempt)
	ordinals := make(map[nativeStepOrdinal]int)
	for i := range w.Attempts {
		attempt := &w.Attempts[i]
		if attempt.PlanID == "" {
			continue
		}
		if observe != nil {
			if attempt.Step != nil {
				observe(*attempt.Step)
			}
			if slot := w.Slot(attempt.TaskKey); attempt.PassStands && slot != nil {
				if passes == nil {
					passes = make(map[string]RecordedStepPass)
				}
				pass := RecordedStepPass{RunID: attempt.ID, ClosedAt: slot.ClosedAt}
				if attempt.Step != nil {
					pass.At = attempt.Step.EndedAt
				}
				passes[slot.ID] = pass
			}
		}
		if attempt.Step != nil && w.attemptVisible(attempt, visible) {
			step := *attempt.Step
			key := nativeStepOrdinal{step.Generation, step.Task, step.Kind}
			ordinals[key]++
			step.Attempt = ordinals[key]
			steps = append(steps, step)
			if observe == nil || step.Result != ResultFailed || attempt.Report == nil {
				continue
			}
			phase := StepPhase(step.Kind, step.Role, step.Type)
			if phase != "test" && phase != "review" {
				continue
			}
			if failures == nil {
				failures = make(map[string][]string)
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
			failures[step.ID] = targets
		}
	}
	if len(legacyReceipts) != 0 {
		if err := readLegacyFailureTargets(ctx, q, issue, legacyReceipts, failures); err != nil {
			return nil, nil, nil, fmt.Errorf("read recorded targets of older failed checks: %w", err)
		}
	}
	return steps, passes, failures, nil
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
// each attempt's own plan and the event that accepted its exact report.
func (w *TaskWorkflow) ProjectNativeSteps(ctx context.Context, q store.Queryer, plans []MadePlan, visible func(string) bool) error {
	expose := w.nativeStepExposed(visible)
	if !slices.ContainsFunc(w.Attempts, func(attempt TaskAttempt) bool { return expose(&attempt) }) {
		return nil
	}
	if plans == nil {
		held, err := IssuesPlans(ctx, q, []string{w.Issue})
		if err != nil {
			return err
		}
		plans = held[w.Issue].Versions
	}
	var receipts []string
	runs := make(map[string]string)
	for i := range w.Attempts {
		a := &w.Attempts[i]
		if expose(a) && a.Report != nil {
			receipts = append(receipts, a.Report.ID)
			runs[a.Report.ID] = a.ID
		}
	}
	accepted := make(map[string]time.Time, len(receipts))
	if len(receipts) != 0 {
		rows, err := q.Query(ctx, `
			select payload->>'receipt', payload->>'run', min(created_at)
			from events
			where issue_key = $1 and type = '`+report.Event+`' and payload->>'receipt' = any($2::text[])
			group by payload->>'receipt', payload->>'run'`, w.Issue, receipts)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var receipt string
			var run *string
			var at time.Time
			if err := rows.Scan(&receipt, &run, &at); err != nil {
				return err
			}
			if run != nil && *run == runs[receipt] {
				accepted[receipt] = at
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
	}
	w.projectNativeSteps(plans, accepted, expose)
	return nil
}

func (w *TaskWorkflow) nativeStepExposed(visible func(string) bool) func(*TaskAttempt) bool {
	return func(attempt *TaskAttempt) bool {
		return attempt.Step == nil && attempt.PlanID != "" && len(attempt.Launches) != 0 && w.attemptVisible(attempt, visible)
	}
}

func (w *TaskWorkflow) attemptVisible(attempt *TaskAttempt, visible func(string) bool) bool {
	return attempt.TeamProject == "" || attempt.TeamProject == w.Project || visible(attempt.TeamProject)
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

func nativeStepLaunch(attempt *TaskAttempt) *AttemptLaunch {
	if attempt.Report == nil {
		return attempt.LatestLaunch()
	}
	return reportingTaskLaunch(attempt)
}

func nativeStepPull(attempt *TaskAttempt, launch *AttemptLaunch) *StepPullRequest {
	if attempt.Report != nil && attempt.Report.PullRequest != nil {
		pull := attempt.Report.PullRequest
		return &StepPullRequest{Repo: pull.Repository, Number: pull.Number}
	}
	if placement := launch.Placement; placement != nil && placement.PullRequest > 0 {
		return &StepPullRequest{Repo: placement.Repository, Number: placement.PullRequest}
	}
	return nil
}

type planVersion struct {
	id      string
	version int
}

type nativeStepProjection struct {
	workflow  *TaskWorkflow
	plans     map[string]Plan
	documents map[planVersion]*report.StepPlanDocument
	accepted  map[string]time.Time
	ordinals  map[nativeStepOrdinal]int
}

func (w *TaskWorkflow) nativeStepProjection(plans []MadePlan, accepted map[string]time.Time) nativeStepProjection {
	projection := nativeStepProjection{workflow: w, plans: make(map[string]Plan), documents: make(map[planVersion]*report.StepPlanDocument),
		accepted: accepted, ordinals: make(map[nativeStepOrdinal]int)}
	for _, made := range plans {
		p := made.Plan
		projection.plans[p.ID] = p
		if d := p.Document; d != nil {
			projection.documents[planVersion{p.ID, d.Version}] = &report.StepPlanDocument{ArtifactID: d.ArtifactID, Version: d.Version}
		}
	}
	return projection
}

func (w *TaskWorkflow) projectNativeSteps(plans []MadePlan, accepted map[string]time.Time, expose func(*TaskAttempt) bool) {
	projection := w.nativeStepProjection(plans, accepted)
	for i := range w.Attempts {
		a := &w.Attempts[i]
		if !expose(a) {
			continue
		}
		plan, known := projection.plans[a.PlanID]
		if !known || plan.Generation <= 0 {
			continue
		}
		launch := nativeStepLaunch(a)
		if launch == nil || launch.Session == "" {
			continue
		}
		a.Step = projection.step(a, launch, plan.Generation)
	}
}

func (projection nativeStepProjection) step(a *TaskAttempt, launch *AttemptLaunch, generation int64) *model.StepRecord {
	kind, place := nativeStepPlacement(a.TaskKey)
	key := nativeStepOrdinal{generation, a.Task, kind}
	projection.ordinals[key]++
	step := model.StepRecord{
		ID: a.ID, Issue: projection.workflow.Issue, Task: a.Task, Step: place, Kind: kind,
		Role: a.Definition.Role, Type: cmp.Or(launch.RoleType, a.Definition.Type),
		Agent: launch.Agent, Session: launch.Session, SetModel: a.Definition.Model,
		Attempt: projection.ordinals[key], StartedAt: a.StartedAt, EndedAt: launch.EndedAt,
		Generation: generation, PlanDocument: projection.documents[planVersion{a.PlanID, a.PlanVersion}],
		FixCheck: textOrNull(a.FixCheck),
	}
	if m := launch.ExecutionModel; m != nil {
		step.Model = *m
	}
	if placement := launch.Placement; placement != nil {
		step.StartCommit = textOrNull(placement.Revision)
	}
	if pull := nativeStepPull(a, launch); pull != nil {
		step.Repo, step.PullRequest = textOrNull(pull.Repo), &pull.Number
	}
	if r := a.Report; r != nil {
		if at, known := projection.accepted[r.ID]; known {
			step.EndedAt = &at
		}
		step.Report, step.EndCommit = textOrNull(r.HandoffID), textOrNull(r.Commit)
		step.Rating, step.RatingReason = r.Rating, r.RatingReason
		switch projection.workflow.byAttempt[a.ID].decision {
		case report.TaskPass:
			step.Result = "passed"
		case report.TaskFail:
			step.Result = "failed"
		}
	} else if launch.Retired {
		step.Result = "stopped"
	}
	return &step
}
