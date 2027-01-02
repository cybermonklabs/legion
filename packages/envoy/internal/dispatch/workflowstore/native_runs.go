package workflowstore

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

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
	facts, err := readNativeRunFacts(ctx, q, issue, cut)
	if err != nil {
		return nil, nil, fmt.Errorf("read the native runs of %s: %w", issue, err)
	}
	attempts := make(map[string]*TaskAttempt, len(facts.runs))
	for i := range facts.runs {
		run := &facts.runs[i]
		run.project = project
		attempts[run.attempt.ID] = &run.attempt
	}
	stored := slices.DeleteFunc(slices.Clone(facts.runs), func(run storedTaskRun) bool { return !run.seen(visible) })
	for _, run := range stored {
		if attempt := run.attempt; attempt.Task == "" || attempt.Definition.Role == "" {
			return nil, nil, fmt.Errorf("the native run %s of %s names the task %q and the role %q, and a run needs both", attempt.ID, issue, attempt.Task, attempt.Definition.Role)
		}
	}
	placeInPlans(stored, plans)
	runs = numberedRuns(stored)
	if cut == nil {
		return runs, nil, nil
	}
	undated = make(map[string][]string, len(runs))
	for index := range runs {
		run := &runs[index]
		if run.EndedAt != nil && run.EndedAt.After(*cut) {
			run.EndedAt = nil
		}
		attempt := attempts[run.ID]
		unreported := attempt.Report == nil
		if unreported && facts.continued[run.ID] {
			undated[run.ID] = nativeRunUnknowns{latestLaunch: run.Ended() || len(attempt.Launches) > 1}.members()
			continue
		}
		delete(facts.continued, run.ID)
		undated[run.ID] = nativeRunUnknowns{
			launch: unreported && len(attempt.Launches) > 0, latestLaunch: unreported && len(attempt.Launches) > 1,
			report: facts.undatedReports[run.ID], model: run.Model != "",
			result: !unreported || run.Result == ResultStopped || len(attempt.Launches) == 0,
		}.members()
	}
	return slices.DeleteFunc(runs, func(run StepRead) bool { return facts.continued[run.ID] }), undated, nil
}

type nativeRunFacts struct {
	runs                      []storedTaskRun
	undatedReports, continued map[string]bool
}

func readNativeRunFacts(ctx context.Context, q store.Queryer, issue string, cut *time.Time) (nativeRunFacts, error) {
	facts := nativeRunFacts{undatedReports: map[string]bool{}, continued: map[string]bool{}}
	var err error
	if facts.runs, err = readTaskRuns(ctx, q, `select issue_key as issue, id from public.workflow_task_attempts where issue_key = $1`, issue); err != nil || len(facts.runs) == 0 {
		return facts, err
	}
	holders := map[string]string{}
	if err := readTaskRows(ctx, q, issue, `
		select task_key, attempt::text from public.workflow_task_slots
		where issue_key = $1 and attempt is not null and not cancelled`, func(row pgx.Rows) error {
		var key, attempt string
		err := row.Scan(&key, &attempt)
		holders[key] = attempt
		return err
	}); err != nil {
		return facts, err
	}
	for i := range facts.runs {
		run := &facts.runs[i]
		run.letGo = holders[run.attempt.TaskKey] != run.attempt.ID
	}
	if cut == nil {
		return facts, nil
	}
	imported, err := facts.readImports(ctx, q, issue)
	if err != nil {
		return facts, err
	}
	facts.runs = slices.DeleteFunc(facts.runs, func(run storedTaskRun) bool {
		return run.attempt.StartedAt.After(*cut) || imported[run.attempt.ID].After(*cut)
	})
	for i := range facts.runs {
		run := &facts.runs[i]
		if run.attempt.Report != nil && cmp.Or(run.accepted, run.received).After(*cut) {
			facts.undatedReports[run.attempt.ID] = run.accepted == nil
			run.attempt.Report, run.decision, run.accepted = nil, "", nil
		}
	}
	return facts, nil
}

func (facts *nativeRunFacts) readImports(ctx context.Context, q store.Queryer, issue string) (map[string]time.Time, error) {
	imported := map[string]time.Time{}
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
		return nil, err
	}
	return imported, readTaskRows(ctx, q, issue, `select run_id::text from public.workflow_task_import_continuations where issue_key = $1`, func(row pgx.Rows) error {
		var run string
		err := row.Scan(&run)
		facts.continued[run] = true
		return err
	})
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
