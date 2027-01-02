package workflowstore

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// IssueNativeRuns reads every native attempt of an issue of project that a reader who sees the projects
// that visible admits may see. It reads each table once for the whole issue, and q is one snapshot. It
// refuses to leave an attempt out: one without a launch, without a session or without a plan is a run with
// those members empty, one that its task let go before any launch, or whose task left the plan then, is a
// stopped run, and an attempt that names no task or no role fails the read. IssueNativeSteps lists fewer.
//
// With a cut it reads them as they stood then: an attempt from its start, or from the import that
// brought it, a report from its acceptance, and a launch's end from the end's own time. An attempt
// that a continued import brought counts for the places of the others and is left out until a report of
// it is accepted, since that import has no time: until then the attempt's step record, which was there
// before it, answers for the run. No record gives the time of a launch's confirmation, its retirement or
// its execution model, of a task's decision, or of the moment at which a task let an attempt go or left
// the plan. undated names, by the id of a run, the members of its record whose value at the cut no record
// gives: of a run that is left out, its end, its model and its result, where its launch had ended by then,
// is retired or is not the only one.
func IssueNativeRuns(ctx context.Context, q store.Queryer, issue, project string, cut *time.Time, plans []MadePlan, visible func(string) bool) (runs []StepRead, undated map[string][]string, err error) {
	facts, err := readNativeRunFacts(ctx, q, issue, project, cut)
	if err != nil {
		return nil, nil, fmt.Errorf("read the native runs of %s: %w", issue, err)
	}
	stored := slices.DeleteFunc(facts.runs, func(run storedTaskRun) bool { return !run.seen(visible) })
	for _, run := range stored {
		if attempt := run.attempt; attempt.Task == "" || attempt.Definition.Role == "" {
			return nil, nil, fmt.Errorf("the native run %s of %s names the task %q and the role %q, and a run needs both", attempt.ID, issue, attempt.Task, attempt.Definition.Role)
		}
	}
	runs = numberedRuns(stored, plans, func(run *storedTaskRun) (StepRead, bool) {
		return run.taken(facts.attemptOfSlot[run.attempt.TaskKey] != run.attempt.ID), true
	})
	if cut == nil {
		return runs, nil, nil
	}
	undated = make(map[string][]string, len(runs))
	for index := range runs {
		run, attempt := &runs[index], &stored[index].attempt
		if run.EndedAt != nil && run.EndedAt.After(*cut) {
			run.EndedAt = nil
		}
		unreported := attempt.Report == nil
		if unreported && facts.continued[run.ID] {
			undated[run.ID] = nativeRunUnknowns{latestLaunch: run.Ended() || len(attempt.Launches) > 1}.members()
			continue
		}
		delete(facts.continued, run.ID)
		undated[run.ID] = nativeRunUnknowns{
			launch: unreported && len(attempt.Launches) > 0, latestLaunch: unreported && len(attempt.Launches) > 1,
			report: facts.undatedReports[attempt.ID], model: run.Model != "",
			result: !unreported || run.Result == ResultStopped || len(attempt.Launches) == 0,
		}.members()
	}
	return slices.DeleteFunc(runs, func(run StepRead) bool { return facts.continued[run.ID] }), undated, nil
}

type nativeRunFacts struct {
	issue                     string
	runs                      []storedTaskRun
	places                    map[string]int
	attemptOfSlot             map[string]string
	undatedReports, continued map[string]bool
}

func (facts *nativeRunFacts) run(id string) *storedTaskRun {
	if place, held := facts.places[id]; held {
		return &facts.runs[place]
	}
	return nil
}

func readNativeRunFacts(ctx context.Context, q store.Queryer, issue, project string, cut *time.Time) (nativeRunFacts, error) {
	facts := nativeRunFacts{issue: issue, places: map[string]int{}, attemptOfSlot: map[string]string{}, undatedReports: map[string]bool{}, continued: map[string]bool{}}
	roleTypes := map[string]map[int64]string{}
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
		attempt.Definition, roleTypes[attempt.ID] = report.AttemptPlanTask(stored.PlanTask), stored.LaunchRoleTypes
		facts.places[attempt.ID] = len(facts.runs)
		facts.runs = append(facts.runs, storedTaskRun{issue: issue, project: project, attempt: attempt})
		return nil
	}); err != nil || len(facts.runs) == 0 {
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
		if held := facts.run(run); held != nil {
			launch.RoleType = roleTypes[run][launch.Number]
			held.attempt.Launches = append(held.attempt.Launches, launch)
		}
		return nil
	}); err != nil {
		return facts, err
	}
	err := facts.readReports(ctx, q, cut)
	return facts, err
}

func (facts *nativeRunFacts) readImports(ctx context.Context, q store.Queryer, imported map[string]time.Time) error {
	if err := readTaskRows(ctx, q, facts.issue, `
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
	return readTaskRows(ctx, q, facts.issue, `select run_id::text from public.workflow_task_import_continuations where issue_key = $1`, func(row pgx.Rows) error {
		var run string
		err := row.Scan(&run)
		facts.continued[run] = true
		return err
	})
}

func (facts *nativeRunFacts) readReports(ctx context.Context, q store.Queryer, cut *time.Time) error {
	type standing struct {
		report.Receipt
		decision report.TaskDecision
		received time.Time
	}
	var reports []standing
	receipts := map[string]runReceipt{}
	if err := readTaskRows(ctx, q, facts.issue, `
		select id::text, run_id::text, launch, summary, coalesce(handoff_id::text, ''), commit_id, result_pull_request, rating, rating_reason, coalesce(task_decision, ''), received_at
		from public.workflow_run_reports where issue_key = $1 and state in ('accepted', 'applied')`, func(row pgx.Rows) error {
		var held standing
		var launch int64
		if err := row.Scan(&held.ID, &held.Run, &launch, &held.Summary, &held.HandoffID, &held.Commit, &held.PullRequest, &held.Rating, &held.RatingReason,
			&held.decision, &held.received); err != nil {
			return err
		}
		if facts.run(held.Run) == nil {
			return nil
		}
		held.Launch = uint64(launch)
		reports, receipts[held.ID] = append(reports, held), runReceipt{facts.issue, held.Run}
		return nil
	}); err != nil {
		return err
	}
	accepted, err := readRunReportTimes(ctx, q, receipts)
	if err != nil {
		return err
	}
	for _, held := range reports {
		at, dated := accepted[held.ID]
		if cut != nil && (dated && at.After(*cut) || !dated && held.received.After(*cut)) {
			facts.undatedReports[held.Run] = !dated
			continue
		}
		run := facts.run(held.Run)
		run.attempt.Report, run.decision = &held.Receipt, held.decision
		if dated {
			run.accepted = &at
		}
	}
	return nil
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
