package workflowstore

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// NativeRun is a native attempt as a step record. Undated names the members of the record whose
// value at the cut of the read no record gives.
type NativeRun struct {
	model.StepRecord
	Undated []string
}

// IssueNativeRuns reads, in one statement, every native attempt of an issue of project that a reader
// who sees the projects that visible admits may see. It refuses to leave one out: an attempt without a
// launch, without a session or without a plan is a run with those members empty, one that its task let
// go before any launch, or whose task left the plan then, is a stopped run, and an attempt that names
// no task or no role fails the read. IssueNativeSteps lists fewer.
//
// With a cut it reads them as they stood then: an attempt from its start, or from the import that
// brought it, a report from its acceptance, and a launch's end from the end's own time. An attempt
// that a continued import brought counts for the places of the others and is left out, since that
// import has no time and the attempt's step record, which was there before it, answers for the run. No
// record gives the time of a launch's confirmation, its retirement or its execution model, of a task's
// decision, or of the moment at which a task let an attempt go or left the plan.
func IssueNativeRuns(ctx context.Context, q store.Queryer, issue, project string, cut *time.Time, plans []MadePlan, visible func(string) bool) ([]NativeRun, error) {
	rows, err := q.Query(ctx, `
		select a.id::text, a.task_id, a.task_key, a.team_project, a.plan_id, a.plan_version, a.task, a.started_at, coalesce(a.fix_check, ''),
		       l.launch, coalesce(l.session, ''), coalesce(l.retired, false), coalesce(l.agent_key, ''), l.placement, l.execution_model, l.ended_at,
		       coalesce(r.id::text, ''), coalesce(r.summary, ''), coalesce(r.commit_id, ''), r.result_pull_request,
		       r.rating, r.rating_reason, coalesce(r.task_decision, ''), r.received_at, accepted.at, slot.cancelled or slot.attempt is distinct from a.id,
		       exists (select 1 from public.workflow_task_import_continuations c where c.issue_key = a.issue_key and c.run_id = a.id)
		from public.workflow_task_attempts a
		left join public.workflow_run_launches l on l.issue_key = a.issue_key and l.run_id = a.id
		left join public.workflow_run_reports r on r.issue_key = l.issue_key and r.run_id = l.run_id and r.launch = l.launch
			and r.state in ('accepted', 'applied')
		left join lateral (
			select min(e.created_at) as at from public.events e
			where e.issue_key = r.issue_key and e.type = '`+report.Event+`'
				and e.payload->>'receipt' = r.id::text and e.payload->>'run' = r.run_id::text
		) accepted on true
		left join public.workflow_task_slots slot on slot.issue_key = a.issue_key and slot.task_key = a.task_key
		where a.issue_key = $1 and a.started_at <= coalesce($2::timestamptz, 'infinity') and not exists (
			select 1 from public.workflow_task_imports i
			cross join lateral jsonb_array_elements(nullif(i.contents->'attempts', 'null'::jsonb)) imported(attempt)
			where i.issue_key = a.issue_key and i.imported_at > $2::timestamptz and imported.attempt->>'id' = a.id::text
		)
		order by a.started_at, a.id, l.launch
	`, issue, cut)
	if err != nil {
		return nil, fmt.Errorf("read the native runs of %s: %w", issue, err)
	}
	defer rows.Close()
	w := &TaskWorkflow{TaskWorkflow: report.TaskWorkflow{Issue: issue, Project: project}, byAttempt: map[string]taskAttemptState{}}
	accepted := map[string]time.Time{}
	undatedReports, letGo, continued := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for rows.Next() {
		var attempt TaskAttempt
		var launch AttemptLaunch
		var number *int64
		var stored storedTaskDefinition
		var receipt report.Receipt
		var decision report.TaskDecision
		var received, event *time.Time
		var gone, byContinuation bool
		if err := rows.Scan(&attempt.ID, &attempt.Task, &attempt.TaskKey, &attempt.TeamProject, &attempt.PlanID, &attempt.PlanVersion,
			&stored, &attempt.StartedAt, &attempt.FixCheck,
			&number, &launch.Session, &launch.Retired, &launch.Agent, &launch.Placement, &launch.ExecutionModel, &launch.EndedAt,
			&receipt.ID, &receipt.Summary, &receipt.Commit, &receipt.PullRequest, &receipt.Rating, &receipt.RatingReason, &decision,
			&received, &event, &gone, &byContinuation); err != nil {
			return nil, fmt.Errorf("read the native runs of %s: %w", issue, err)
		}
		if last := len(w.Attempts) - 1; last < 0 || w.Attempts[last].ID != attempt.ID {
			attempt.Definition = report.AttemptPlanTask(stored.PlanTask)
			w.Attempts = append(w.Attempts, attempt)
			continued[attempt.ID] = byContinuation
		}
		if number == nil {
			letGo[attempt.ID] = gone
			continue
		}
		launch.Number = *number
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
	projection := w.nativeStepProjection(plans, accepted)
	runs := make([]NativeRun, 0, len(w.Attempts))
	for index := range w.Attempts {
		attempt := &w.Attempts[index]
		if !w.attemptVisible(attempt, visible) || cut != nil && continued[attempt.ID] {
			continue
		}
		if attempt.Task == "" || attempt.Definition.Role == "" {
			return nil, fmt.Errorf("the native run %s of %s names the task %q and the role %q, and a run needs both", attempt.ID, issue, attempt.Task, attempt.Definition.Role)
		}
		launch := cmp.Or(shownLaunch(attempt), &AttemptLaunch{Retired: letGo[attempt.ID]})
		run := NativeRun{StepRecord: *projection.step(attempt, launch, projection.generation(attempt))}
		if cut != nil {
			if continued[attempt.ID] {
				continue
			}
			if run.EndedAt != nil && run.EndedAt.After(*cut) {
				run.EndedAt = nil
			}
			unreported := attempt.Report == nil
			run.Undated = nativeRunUnknowns{
				launch: unreported && len(attempt.Launches) > 0, latestLaunch: unreported && len(attempt.Launches) > 1,
				report: undatedReports[attempt.ID], model: run.Model != "", result: !unreported || launch.Retired || len(attempt.Launches) == 0,
			}.members()
		}
		runs = append(runs, run)
	}
	return runs, nil
}

func (projection nativeStepProjection) generation(attempt *TaskAttempt) int64 {
	if plan, known := projection.plans[attempt.PlanID]; known {
		return plan.Generation
	}
	duty, _ := generatedTaskOf(attempt.TaskKey)
	return duty.generation
}

func shownLaunch(attempt *TaskAttempt) *AttemptLaunch {
	shown := func(launch AttemptLaunch) bool { return launch.Session != "" }
	if attempt.Report != nil {
		shown = func(launch AttemptLaunch) bool { return uint64(launch.Number) == attempt.Report.Launch }
	}
	for index := range slices.Backward(attempt.Launches) {
		if shown(attempt.Launches[index]) {
			return &attempt.Launches[index]
		}
	}
	return attempt.LatestLaunch()
}

type nativeRunUnknowns struct {
	launch, latestLaunch, report, model, result bool
}

var undatedNativeMembers = map[string]func(nativeRunUnknowns) bool{
	"agent":         nativeRunUnknowns.ofLaunch,
	"session":       nativeRunUnknowns.ofLaunch,
	"start_commit":  nativeRunUnknowns.ofLaunch,
	"type":          nativeRunUnknowns.ofLaunch,
	"ended_at":      func(unknown nativeRunUnknowns) bool { return unknown.latestLaunch },
	"model":         func(unknown nativeRunUnknowns) bool { return unknown.latestLaunch || unknown.model },
	"pull_request":  nativeRunUnknowns.ofLaunchOrReport,
	"repo":          nativeRunUnknowns.ofLaunchOrReport,
	"end_commit":    nativeRunUnknowns.ofReport,
	"rating":        nativeRunUnknowns.ofReport,
	"rating_reason": nativeRunUnknowns.ofReport,
	"report":        nativeRunUnknowns.ofReport,
	"result": func(unknown nativeRunUnknowns) bool {
		return unknown.latestLaunch || unknown.report || unknown.result
	},
}

func (unknown nativeRunUnknowns) ofLaunch() bool         { return unknown.launch }
func (unknown nativeRunUnknowns) ofReport() bool         { return unknown.report }
func (unknown nativeRunUnknowns) ofLaunchOrReport() bool { return unknown.launch || unknown.report }

func (unknown nativeRunUnknowns) members() []string {
	return slices.DeleteFunc(UndatedNativeMembers(), func(member string) bool { return !undatedNativeMembers[member](unknown) })
}

// UndatedNativeMembers is every member of a native run that a read at a cut can name as undated, sorted.
func UndatedNativeMembers() []string { return slices.Sorted(maps.Keys(undatedNativeMembers)) }
