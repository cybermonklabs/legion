package workflowstore

import (
	"cmp"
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

type listedNativeStepBudget struct {
	listedNativeTask
	Slots int `json:"slots"`
}

// Steps loads only the native payloads that fit in the listed issues' prefixes.
// The ordered per-task index probes select keys before any wide lookup.
func (read ListedNativeStepRead) Steps(ctx context.Context, q store.Queryer, budgets map[string]map[string]int) (map[string][]model.StepRecord, error) {
	var selected []listedNativeStepBudget
	for issue, tasks := range budgets {
		for task, slots := range tasks {
			selected = append(selected, listedNativeStepBudget{listedNativeTask{issue, task}, slots})
		}
	}
	if len(selected) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		with picked as materialized (
			select i.key as issue, chosen.id, chosen.started_at, chosen.launch
			from jsonb_to_recordset($1::jsonb) b(issue text, task text, slots integer)
			join issues i on i.key = b.issue
			cross join lateral (
				select k.id, k.started_at, bound.launch
				from workflow_task_attempt_keys k `+listedNativeStepLaunch+`
				where k.issue_key = i.key and k.task_id = b.task
					and `+listedNativeStepVisible+` and not `+listedNativeStepTwin+`
				order by k.started_at, k.id
				limit b.slots
			) chosen
		)
		select p.issue, p.id::text, a.task_id, a.task_key,
		       a.plan_id, a.plan_version, a.task, p.started_at, coalesce(a.fix_check, ''),
		       p.launch, l.session, l.retired, l.agent_key, l.placement, l.execution_model, l.ended_at, l.scope_ended_at,
		       coalesce(s.attempt::text, ''), coalesce(s.release_id::text, ''), s.closed_at,
		       coalesce(r.id::text, ''), coalesce(r.summary, ''), coalesce(r.commit_id, ''),
		       r.result_pull_request, r.rating, r.rating_reason, coalesce(r.task_decision, '')
		from picked p
		cross join lateral (
			select a.task_id, a.task_key, a.plan_id, a.plan_version, a.task, a.fix_check
			from workflow_task_attempts a where a.issue_key = p.issue and a.id = p.id
			limit 1
		) a
		cross join lateral (
			select l.session, l.retired, l.agent_key, l.placement, l.execution_model, l.ended_at,
			       (l.scope_end->>'at')::timestamptz as scope_ended_at
			from workflow_run_launches l where l.issue_key = p.issue and l.run_id = p.id and l.launch = p.launch
			limit 1
		) l
		left join workflow_task_slots s on s.issue_key = p.issue and s.task_key = a.task_key
		left join lateral (
			select r.id, r.summary, r.commit_id, r.result_pull_request, r.rating, r.rating_reason, r.task_decision
			from workflow_run_reports r where r.issue_key = p.issue and r.run_id = p.id and r.launch = p.launch
				and r.state in ('accepted', 'applied')
			limit 1
		) r on true
		order by p.issue, p.started_at, p.id
	`, selected, read.generations, read.visibleProjects)
	if err != nil {
		return nil, fmt.Errorf("read native steps of %d issues: %w", len(budgets), err)
	}
	defer rows.Close()
	workflows := map[string]*TaskWorkflow{}
	receipts := map[string]nativeStepReceipt{}
	cursors := map[listedNativeTask]listedNativeCursor{}
	for rows.Next() {
		var issue string
		var attempt TaskAttempt
		var launch AttemptLaunch
		var stored storedTaskDefinition
		var receipt report.Receipt
		var decision report.TaskDecision
		var slot TaskSlot
		if err := rows.Scan(&issue, &attempt.ID, &attempt.Task, &attempt.TaskKey,
			&attempt.PlanID, &attempt.PlanVersion, &stored, &attempt.StartedAt, &attempt.FixCheck,
			&launch.Number, &launch.Session, &launch.Retired, &launch.Agent, &launch.Placement, &launch.ExecutionModel, &launch.EndedAt, &launch.ScopeEndedAt,
			&slot.Attempt, &slot.ReleaseID, &slot.ClosedAt,
			&receipt.ID, &receipt.Summary, &receipt.Commit, &receipt.PullRequest, &receipt.Rating, &receipt.RatingReason, &decision); err != nil {
			return nil, fmt.Errorf("read native steps of %d issues: %w", len(budgets), err)
		}
		if receipt.ID != "" {
			receipt.Session, receipt.Launch = launch.Session, uint64(launch.Number)
			attempt.Report = &receipt
			receipts[receipt.ID] = nativeStepReceipt{issue, attempt.ID}
		}
		attempt.Definition, attempt.TeamIssue = report.AttemptPlanTask(stored.PlanTask), stored.TeamIssue
		launch.RoleType = stored.LaunchRoleTypes[launch.Number]
		attempt.Launches = []AttemptLaunch{launch}
		w := workflows[issue]
		if w == nil {
			w = &TaskWorkflow{TaskWorkflow: report.TaskWorkflow{Issue: issue}, byAttempt: map[string]taskAttemptState{}, byTaskKey: map[string]taskSlotState{}}
			workflows[issue] = w
		}
		slot.Key = attempt.TaskKey
		w.keepListedSlot(slot)
		w.Attempts = append(w.Attempts, attempt)
		w.byAttempt[attempt.ID] = taskAttemptState{decision: decision}
		if newest := read.plans[issue].newest; newest != nil && newest.Plan.TaskForm() {
			task := listedNativeTask{issue, attempt.Task}
			cursors[task] = listedNativeCursor{task, *attempt.StartedAt, attempt.ID}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read native steps of %d issues: %w", len(budgets), err)
	}
	twins, err := read.twins(ctx, q, cursors)
	if err != nil {
		return nil, err
	}
	accepted, err := readListedNativeStepReportTimes(ctx, q, receipts)
	if err != nil {
		return nil, err
	}
	steps := make(map[string][]model.StepRecord, len(workflows))
	for issue, w := range workflows {
		w.projectNativeSteps(read.plans[issue].Versions, accepted, func(*TaskAttempt) bool { return true })
		steps[issue] = listedNativeStepRecords(w.Attempts, twins[issue])
	}
	return steps, nil
}

// keepListedSlot keeps the custody facts of a listed attempt's task slot once, so a listed record
// reads its result by the rule of the issue's own workflow read.
func (w *TaskWorkflow) keepListedSlot(slot TaskSlot) {
	if _, kept := w.byTaskKey[slot.Key]; kept {
		return
	}
	if slot.Key == PlanningTaskKey {
		w.PlanCustody = &slot
		w.byTaskKey[slot.Key] = taskSlotState{index: -1}
		return
	}
	w.byTaskKey[slot.Key] = taskSlotState{index: len(w.Tasks)}
	w.Tasks = append(w.Tasks, slot)
}

func listedNativeStepRecords(attempts []TaskAttempt, twins []listedNativeTwin) []model.StepRecord {
	records := make([]model.StepRecord, 0, len(attempts))
	offsets := map[nativeStepOrdinal]int{}
	for _, attempt := range attempts {
		if attempt.Step == nil {
			continue
		}
		for len(twins) > 0 && cmp.Or(twins[0].started.Compare(*attempt.StartedAt), cmp.Compare(twins[0].id, attempt.ID)) < 0 {
			twin := twins[0]
			kind, _ := nativeStepPlacement(twin.key)
			offsets[nativeStepOrdinal{twin.generation, twin.task, kind}]++
			twins = twins[1:]
		}
		step := *attempt.Step
		step.Attempt += offsets[nativeStepOrdinal{step.Generation, step.Task, step.Kind}]
		records = append(records, step)
	}
	return records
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
