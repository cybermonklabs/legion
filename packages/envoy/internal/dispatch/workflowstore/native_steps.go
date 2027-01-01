package workflowstore

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// IssueNativeSteps reads the native attempt records used by the mounted Steps
// routes. The positional reader remains the source of historical positional rows.
func IssueNativeSteps(ctx context.Context, q store.Queryer, issue string, plans []MadePlan, visible func(string) bool) ([]model.StepRecord, error) {
	held, err := IssueHasTaskAttempts(ctx, q, issue)
	if err != nil || !held {
		return nil, err
	}
	w, err := readTaskWorkflowFacts(ctx, q, issue)
	if err != nil {
		return nil, err
	}
	if err := w.ProjectNativeSteps(ctx, q, plans, visible); err != nil {
		return nil, err
	}
	steps := make([]model.StepRecord, 0, len(w.Attempts))
	for _, attempt := range w.Attempts {
		if attempt.PlanID != "" && attempt.Step != nil {
			steps = append(steps, *attempt.Step)
		}
	}
	return steps, nil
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
		launch := a.LatestLaunch()
		if a.Report != nil {
			at := slices.IndexFunc(a.Launches, func(l AttemptLaunch) bool {
				return uint64(l.Number) == a.Report.Launch && l.Session == a.Report.Session
			})
			if at < 0 {
				continue
			}
			launch = &a.Launches[at]
		}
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
		if placement.PullRequest > 0 {
			step.Repo, step.PullRequest = textOrNull(placement.Repository), new(placement.PullRequest)
		}
	}
	if r := a.Report; r != nil {
		if at, known := projection.accepted[r.ID]; known {
			step.EndedAt = &at
		}
		step.Report, step.Summary, step.EndCommit = textOrNull(r.HandoffID), textOrNull(r.Summary), textOrNull(r.Commit)
		step.Rating, step.RatingReason = r.Rating, r.RatingReason
		if pull := r.PullRequest; pull != nil {
			step.Repo, step.PullRequest = textOrNull(pull.Repository), new(pull.Number)
		}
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
