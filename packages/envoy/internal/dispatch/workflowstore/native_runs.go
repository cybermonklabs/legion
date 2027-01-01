package workflowstore

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// NativeRun is a native attempt as the step record that IssueNativeSteps gives of it. Undated names
// the members of the record whose value at the cut of the read no record gives.
type NativeRun struct {
	model.StepRecord
	Undated []string
}

// IssueNativeRuns reads, in one statement, the native attempts of an issue of project that
// IssueNativeSteps lists for a reader who sees the projects that visible admits. With a cut it
// reads them as they stood then: an attempt from its start, a report from its acceptance, and a
// launch's end from the end's own time. No record gives the time of a launch's confirmation, its
// retirement or its execution model, or of a task's decision.
func IssueNativeRuns(ctx context.Context, q store.Queryer, issue, project string, cut *time.Time, plans []MadePlan, visible func(string) bool) ([]NativeRun, error) {
	rows, err := q.Query(ctx, `
		select a.id::text, a.task_id, a.task_key, a.team_project, a.plan_id, a.plan_version, a.task, a.started_at, coalesce(a.fix_check, ''),
		       l.launch, l.session, l.retired, l.agent_key, l.placement, l.execution_model, l.ended_at,
		       coalesce(r.id::text, ''), coalesce(r.summary, ''), coalesce(r.commit_id, ''), r.result_pull_request,
		       r.rating, r.rating_reason, coalesce(r.task_decision, ''), r.received_at, accepted.at
		from public.workflow_task_attempts a
		join public.workflow_run_launches l on l.issue_key = a.issue_key and l.run_id = a.id
		left join public.workflow_run_reports r on r.issue_key = l.issue_key and r.run_id = l.run_id and r.launch = l.launch
			and r.state in ('accepted', 'applied')
		left join lateral (
			select min(e.created_at) as at from public.events e
			where e.issue_key = r.issue_key and e.type = '`+report.Event+`'
				and e.payload->>'receipt' = r.id::text and e.payload->>'run' = r.run_id::text
		) accepted on true
		where a.issue_key = $1 and a.plan_id <> '' and a.started_at <= coalesce($2::timestamptz, 'infinity')
		order by a.started_at, a.id, l.launch
	`, issue, cut)
	if err != nil {
		return nil, fmt.Errorf("read the native runs of %s: %w", issue, err)
	}
	defer rows.Close()
	w := &TaskWorkflow{TaskWorkflow: report.TaskWorkflow{Issue: issue, Project: project}, byAttempt: map[string]taskAttemptState{}}
	accepted := map[string]time.Time{}
	undatedReports := map[string]bool{}
	for rows.Next() {
		var attempt TaskAttempt
		var launch AttemptLaunch
		var stored storedTaskDefinition
		var receipt report.Receipt
		var decision report.TaskDecision
		var received, event *time.Time
		if err := rows.Scan(&attempt.ID, &attempt.Task, &attempt.TaskKey, &attempt.TeamProject, &attempt.PlanID, &attempt.PlanVersion,
			&stored, &attempt.StartedAt, &attempt.FixCheck,
			&launch.Number, &launch.Session, &launch.Retired, &launch.Agent, &launch.Placement, &launch.ExecutionModel, &launch.EndedAt,
			&receipt.ID, &receipt.Summary, &receipt.Commit, &receipt.PullRequest, &receipt.Rating, &receipt.RatingReason, &decision,
			&received, &event); err != nil {
			return nil, fmt.Errorf("read the native runs of %s: %w", issue, err)
		}
		if last := len(w.Attempts) - 1; last < 0 || w.Attempts[last].ID != attempt.ID {
			attempt.Definition = report.AttemptPlanTask(stored.PlanTask)
			w.Attempts = append(w.Attempts, attempt)
		}
		held := &w.Attempts[len(w.Attempts)-1]
		launch.RoleType = stored.LaunchRoleTypes[launch.Number]
		held.Launches = append(held.Launches, launch)
		if receipt.ID == "" {
			continue
		}
		switch {
		case cut == nil, event != nil && !event.After(*cut), event == nil && !received.After(*cut):
			receipt.Session, receipt.Launch = launch.Session, uint64(launch.Number)
			held.Report = &receipt
			w.byAttempt[held.ID] = taskAttemptState{decision: decision}
			if event != nil {
				accepted[receipt.ID] = *event
			}
		case event == nil:
			undatedReports[held.ID] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the native runs of %s: %w", issue, err)
	}
	w.projectNativeSteps(plans, accepted, w.nativeStepExposed(visible))
	runs := make([]NativeRun, 0, len(w.Attempts))
	for index := range w.Attempts {
		attempt := &w.Attempts[index]
		if attempt.Step == nil {
			continue
		}
		run := NativeRun{StepRecord: *attempt.Step}
		if cut != nil {
			if run.EndedAt != nil && run.EndedAt.After(*cut) {
				run.EndedAt = nil
			}
			run.Undated = undatedNativeMembers(attempt, undatedReports[attempt.ID])
		}
		runs = append(runs, run)
	}
	return runs, nil
}

func undatedNativeMembers(attempt *TaskAttempt, reportUndated bool) []string {
	var members []string
	launchUndated := attempt.Report == nil && len(attempt.Launches) > 1
	if launchUndated {
		members = append(members, "agent", "ended_at", "session", "start_commit", "type")
	}
	if launchUndated || attempt.Step.Model != "" {
		members = append(members, "model")
	}
	if launchUndated || reportUndated {
		members = append(members, "pull_request", "repo")
	}
	if reportUndated {
		members = append(members, "end_commit", "rating", "rating_reason", "report")
	}
	if launchUndated || reportUndated || attempt.Report != nil || attempt.LatestLaunch().Retired {
		members = append(members, "result")
	}
	return members
}
