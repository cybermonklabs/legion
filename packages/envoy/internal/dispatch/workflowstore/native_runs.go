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

// NativeRun is a native attempt as a step record. Undated names the members of the record whose
// value at the cut of the read no record gives. OfItsStep says that only the run's step record shows
// that Dispatch held it at the cut.
type NativeRun struct {
	model.StepRecord
	Undated   []string
	OfItsStep bool
}

// IssueNativeRuns reads every native attempt of an issue of project that a reader who sees the projects
// that visible admits may see. It reads each table once for the whole issue, and q is one snapshot. It
// refuses to leave an attempt out: one without a launch, without a session or without a plan is a run with
// those members empty, one that its task let go before any launch, or whose task left the plan then, is a
// stopped run, and an attempt that names no task or no role fails the read. IssueNativeSteps lists fewer.
//
// With a cut it reads them as they stood then: an attempt from its start, or from the import that
// brought it, a report from its acceptance, and a launch's end from the end's own time. An attempt
// that a continued import brought is OfItsStep until a report of it is accepted, since that import has no
// time. Until then the attempt's step record, which was there before it, answers for the run, and the
// attempt gives its id alone: its end, its model and its result are Undated where its launch had ended
// by then, is retired or is not the only one. No
// record gives the time of a launch's confirmation, its retirement or its execution model, of a task's
// decision, or of the moment at which a task let an attempt go or left the plan.
func IssueNativeRuns(ctx context.Context, q store.Queryer, issue, project string, cut *time.Time, plans []MadePlan, visible func(string) bool) ([]NativeRun, error) {
	facts, err := readNativeRunFacts(ctx, q, issue, project, cut)
	if err != nil {
		return nil, fmt.Errorf("read the native runs of %s: %w", issue, err)
	}
	w := facts.workflow
	if err := readConvertedRetroRatings(ctx, q, map[string]*TaskWorkflow{issue: w}, facts.accepted); err != nil {
		return nil, fmt.Errorf("read the original retrospective ratings of %s: %w", issue, err)
	}
	projection := w.nativeStepProjection(plans, facts.accepted)
	runs := make([]NativeRun, 0, len(w.Attempts))
	for index := range w.Attempts {
		attempt := &w.Attempts[index]
		if !w.attemptVisible(attempt, visible) {
			continue
		}
		if attempt.Task == "" || attempt.Definition.Role == "" {
			return nil, fmt.Errorf("the native run %s of %s names the task %q and the role %q, and a run needs both", attempt.ID, issue, attempt.Task, attempt.Definition.Role)
		}
		launch := cmp.Or(shownLaunch(attempt), &AttemptLaunch{Retired: facts.attemptOfSlot[attempt.TaskKey] != attempt.ID})
		run := NativeRun{StepRecord: *projection.step(attempt, launch, projection.generation(attempt))}
		if cut != nil {
			if run.EndedAt != nil && run.EndedAt.After(*cut) {
				run.EndedAt = nil
			}
			unreported := attempt.Report == nil
			if run.OfItsStep = unreported && facts.continued[attempt.ID]; run.OfItsStep {
				run.Undated = nativeRunUnknowns{latestLaunch: run.EndedAt != nil || launch.Retired || len(attempt.Launches) > 1}.members()
				run.StepRecord = model.StepRecord{ID: run.ID}
				runs = append(runs, run)
				continue
			}
			run.Undated = nativeRunUnknowns{
				launch: unreported && len(attempt.Launches) > 0, latestLaunch: unreported && len(attempt.Launches) > 1,
				report: facts.undatedReports[attempt.ID], model: run.Model != "", result: !unreported || launch.Retired || len(attempt.Launches) == 0,
			}.members()
		}
		runs = append(runs, run)
	}
	return runs, nil
}

type nativeRunFacts struct {
	workflow                  *TaskWorkflow
	attemptOfSlot             map[string]string
	accepted                  map[string]time.Time
	undatedReports, continued map[string]bool
}

func readNativeRunFacts(ctx context.Context, q store.Queryer, issue, project string, cut *time.Time) (nativeRunFacts, error) {
	w := &TaskWorkflow{TaskWorkflow: report.TaskWorkflow{Issue: issue, Project: project}, byAttempt: map[string]taskAttemptState{}}
	facts := nativeRunFacts{workflow: w, attemptOfSlot: map[string]string{}, undatedReports: map[string]bool{}, continued: map[string]bool{}}
	imported := map[string]time.Time{}
	if cut != nil {
		if err := facts.readImports(ctx, q, imported); err != nil {
			return facts, err
		}
	}
	if err := readTaskRows(ctx, q, issue, `
		select task_key, attempt::text from public.workflow_task_slots
		where issue_key = $1 and attempt is not null and not cancelled`, func(row pgx.Rows) error {
		var key, attempt string
		err := row.Scan(&key, &attempt)
		facts.attemptOfSlot[key] = attempt
		return err
	}); err != nil {
		return facts, err
	}
	if err := readTaskRows(ctx, q, issue, `
		select a.id::text, a.task_id, a.task_key, a.team_project, a.plan_id, a.plan_version, a.task, a.started_at, coalesce(a.fix_check, '')
		from public.workflow_task_attempts a where a.issue_key = $1 order by a.started_at, a.id`, func(row pgx.Rows) error {
		var attempt TaskAttempt
		var stored storedTaskDefinition
		if err := row.Scan(&attempt.ID, &attempt.Task, &attempt.TaskKey, &attempt.TeamProject, &attempt.PlanID, &attempt.PlanVersion,
			&stored, &attempt.StartedAt, &attempt.FixCheck); err != nil {
			return err
		}
		if cut != nil && (attempt.StartedAt.After(*cut) || imported[attempt.ID].After(*cut)) {
			return nil
		}
		attempt.Definition = report.AttemptPlanTask(stored.PlanTask)
		w.byAttempt[attempt.ID] = taskAttemptState{index: len(w.Attempts), launchRoleTypes: stored.LaunchRoleTypes}
		w.Attempts = append(w.Attempts, attempt)
		return nil
	}); err != nil || len(w.Attempts) == 0 {
		return facts, err
	}
	if err := readTaskRows(ctx, q, issue, `
		select run_id::text, launch, session, retired, agent_key, placement, execution_model, ended_at
		from public.workflow_run_launches where issue_key = $1 order by run_id, launch`, func(row pgx.Rows) error {
		var run string
		var launch AttemptLaunch
		if err := row.Scan(&run, &launch.Number, &launch.Session, &launch.Retired, &launch.Agent, &launch.Placement,
			&launch.ExecutionModel, &launch.EndedAt); err != nil {
			return err
		}
		if attempt := w.Attempt(run); attempt != nil {
			launch.RoleType = w.byAttempt[run].launchRoleTypes[launch.Number]
			attempt.Launches = append(attempt.Launches, launch)
		}
		return nil
	}); err != nil {
		return facts, err
	}
	err := facts.readReports(ctx, q, cut)
	return facts, err
}

func (facts *nativeRunFacts) readImports(ctx context.Context, q store.Queryer, imported map[string]time.Time) error {
	issue := facts.workflow.Issue
	if err := readTaskRows(ctx, q, issue, `
		select i.imported_at, coalesce(imported.attempt->>'id', '') from public.workflow_task_imports i
		cross join lateral jsonb_array_elements(nullif(i.contents->'attempts', 'null'::jsonb)) imported(attempt)
		where i.issue_key = $1`, func(row pgx.Rows) error {
		var at time.Time
		var attempt string
		err := row.Scan(&at, &attempt)
		imported[attempt] = at
		return err
	}); err != nil {
		return err
	}
	return readTaskRows(ctx, q, issue, `select run_id::text from public.workflow_task_import_continuations where issue_key = $1`, func(row pgx.Rows) error {
		var run string
		err := row.Scan(&run)
		facts.continued[run] = true
		return err
	})
}

func (facts *nativeRunFacts) readReports(ctx context.Context, q store.Queryer, cut *time.Time) error {
	w := facts.workflow
	type standing struct {
		report.Receipt
		decision report.TaskDecision
		received time.Time
	}
	var reports []standing
	receipts := map[string]nativeStepReceipt{}
	if err := readTaskRows(ctx, q, w.Issue, `
		select id::text, run_id::text, launch, coalesce(handoff_id::text, ''), commit_id, result_pull_request, rating, rating_reason, state, coalesce(task_decision, ''), received_at
		from public.workflow_run_reports where issue_key = $1 and state in ('accepted', 'applied')`, func(row pgx.Rows) error {
		var held standing
		var launch int64
		if err := row.Scan(&held.ID, &held.Run, &launch, &held.HandoffID, &held.Commit, &held.PullRequest, &held.Rating, &held.RatingReason,
			&held.Status, &held.decision, &held.received); err != nil {
			return err
		}
		attempt := w.Attempt(held.Run)
		if attempt == nil {
			return nil
		}
		held.Launch = uint64(launch)
		for _, reported := range attempt.Launches {
			if reported.Number == launch {
				held.Session = reported.Session
			}
		}
		reports, receipts[held.ID] = append(reports, held), nativeStepReceipt{w.Issue, held.Run}
		return nil
	}); err != nil {
		return err
	}
	var err error
	if facts.accepted, err = readListedNativeStepReportTimes(ctx, q, receipts); err != nil {
		return err
	}
	for _, held := range reports {
		at, dated := facts.accepted[held.ID]
		if !dated {
			at = held.received
		}
		if cut != nil && at.After(*cut) {
			facts.undatedReports[held.Run] = !dated
			continue
		}
		state := w.byAttempt[held.Run]
		state.decision = held.decision
		w.byAttempt[held.Run] = state
		attempt := w.Attempt(held.Run)
		attempt.Report, attempt.Decision = &held.Receipt, held.decision
	}
	return nil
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
