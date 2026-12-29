package workflowstore

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type nativeStepReceipt struct {
	issue, run string
}

// IssuesNativeSteps reads the visible native records of the listed issues in attempt order.
// The caller reads the plans and historical prefix in the same snapshot. A historical row
// owns its ID even beyond the prefix. A twin in a task-form plan still takes its ordinal,
// while a positional plan attaches the historical record before projecting new attempts.
func IssuesNativeSteps(ctx context.Context, q store.Queryer, keys []string, plans map[string]IssuePlans, visible func(string) bool) (map[string][]model.StepRecord, error) {
	rows, err := q.Query(ctx, `
		select a.issue_key, i.project_key, a.id::text, a.task_id, a.task_key, a.team_project,
		       a.plan_id, a.plan_version, a.task, a.started_at, coalesce(a.fix_check, ''),
		       l.launch, l.session, l.retired, l.agent_key, l.placement, l.execution_model, l.ended_at,
		       coalesce(r.id::text, ''), coalesce(r.summary, ''), coalesce(r.commit_id, ''),
		       r.result_pull_request, r.rating, r.rating_reason, coalesce(r.task_decision, ''),
		       exists (select from workflow_step_order o where o.id = a.id::text collate "C" and o.issue = a.issue_key)
		from workflow_task_attempts a
		join issues i on i.key = a.issue_key
		left join workflow_run_reports r on r.issue_key = a.issue_key and r.run_id = a.id
		    and r.state in ('accepted', 'applied')
		join workflow_run_launches l on l.issue_key = a.issue_key and l.run_id = a.id
		    and l.launch = coalesce(r.launch, (
		        select latest.launch from workflow_run_launches latest
		        where latest.issue_key = a.issue_key and latest.run_id = a.id
		        order by latest.launch desc limit 1
		    ))
		where a.issue_key = any($1) and a.plan_id <> '' and l.session <> ''
		order by a.issue_key, a.started_at, a.id
	`, keys)
	if err != nil {
		return nil, fmt.Errorf("read native steps of %d issues: %w", len(keys), err)
	}
	defer rows.Close()
	workflows := map[string]*TaskWorkflow{}
	historical := map[nativeStepReceipt]bool{}
	receipts := map[string]nativeStepReceipt{}
	for rows.Next() {
		var issue, project string
		var attempt TaskAttempt
		var launch AttemptLaunch
		var stored storedTaskDefinition
		var receipt report.Receipt
		var decision report.TaskDecision
		var twin bool
		if err := rows.Scan(&issue, &project, &attempt.ID, &attempt.Task, &attempt.TaskKey, &attempt.TeamProject,
			&attempt.PlanID, &attempt.PlanVersion, &stored, &attempt.StartedAt, &attempt.FixCheck,
			&launch.Number, &launch.Session, &launch.Retired, &launch.Agent, &launch.Placement, &launch.ExecutionModel, &launch.EndedAt,
			&receipt.ID, &receipt.Summary, &receipt.Commit, &receipt.PullRequest, &receipt.Rating, &receipt.RatingReason, &decision, &twin); err != nil {
			return nil, fmt.Errorf("read native steps of %d issues: %w", len(keys), err)
		}
		if attempt.TeamProject != "" && attempt.TeamProject != project && !visible(attempt.TeamProject) {
			continue
		}
		run := nativeStepReceipt{issue, attempt.ID}
		if twin {
			newest := plans[issue].newest
			if newest == nil || !newest.Plan.TaskForm() {
				continue
			}
			historical[run] = true
		}
		if receipt.ID != "" {
			receipt.Session, receipt.Launch = launch.Session, uint64(launch.Number)
			attempt.Report = &receipt
			receipts[receipt.ID] = run
		}
		attempt.Definition = report.AttemptPlanTask(stored.PlanTask)
		launch.RoleType = stored.LaunchRoleTypes[launch.Number]
		attempt.Launches = []AttemptLaunch{launch}
		w := workflows[issue]
		if w == nil {
			w = &TaskWorkflow{TaskWorkflow: report.TaskWorkflow{Issue: issue}, byAttempt: map[string]taskAttemptState{}}
			workflows[issue] = w
		}
		w.Attempts = append(w.Attempts, attempt)
		w.byAttempt[attempt.ID] = taskAttemptState{decision: decision}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read native steps of %d issues: %w", len(keys), err)
	}
	accepted, err := readListedNativeStepReportTimes(ctx, q, receipts)
	if err != nil {
		return nil, err
	}
	steps := make(map[string][]model.StepRecord, len(workflows))
	for issue, w := range workflows {
		w.projectNativeSteps(plans[issue].Versions, accepted, func(*TaskAttempt) bool { return true })
		for _, attempt := range w.Attempts {
			if attempt.Step != nil && !historical[nativeStepReceipt{issue, attempt.ID}] {
				steps[issue] = append(steps[issue], *attempt.Step)
			}
		}
	}
	return steps, nil
}

func readListedNativeStepReportTimes(ctx context.Context, q store.Queryer, receipts map[string]nativeStepReceipt) (map[string]time.Time, error) {
	if len(receipts) == 0 {
		return nil, nil
	}
	ids := make([]string, 0, len(receipts))
	issues := map[string]bool{}
	for id, run := range receipts {
		ids = append(ids, id)
		issues[run.issue] = true
	}
	keys := make([]string, 0, len(issues))
	for issue := range issues {
		keys = append(keys, issue)
	}
	rows, err := q.Query(ctx, `
		select issue_key, payload->>'run', payload->>'receipt', min(created_at)
		from events
		where issue_key = any($1) and type = $2 and payload->>'receipt' = any($3::text[])
		group by issue_key, payload->>'run', payload->>'receipt'
	`, keys, report.Event, ids)
	if err != nil {
		return nil, fmt.Errorf("read native step report times: %w", err)
	}
	defer rows.Close()
	accepted := make(map[string]time.Time, len(receipts))
	for rows.Next() {
		var issue, receipt string
		var run *string
		var at time.Time
		if err := rows.Scan(&issue, &run, &receipt, &at); err != nil {
			return nil, fmt.Errorf("read native step report times: %w", err)
		}
		if run != nil && receipts[receipt] == (nativeStepReceipt{issue, *run}) {
			accepted[receipt] = at
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read native step report times: %w", err)
	}
	return accepted, nil
}
