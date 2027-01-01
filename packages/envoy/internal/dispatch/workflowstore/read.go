package workflowstore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pglisten"
)

// IssueSteps answers every run of every step of one issue, each with its attempt, in the order
// the runs happened: by generation, then by start, a run whose start never arrived first, then by
// id. The attempt is the place of a run among the issue's runs of the same task, step and kind in
// that order, from 1, so the retro and the merge, both at step 0, each count from 1. An issue
// Legion never ran answers none. It reads as IssuesStepReads reads.
func IssueSteps(ctx context.Context, q store.Queryer, issue string) ([]StepRead, error) {
	reads, err := IssuesStepReads(ctx, q, []string{issue})
	if err != nil {
		return nil, err
	}
	return reads[issue], nil
}

// IssueStepsByWriter numbers visible positional records. If held, observe receives
// every record with its full attempt number and whether the caller may see it.
func IssueStepsByWriter(ctx context.Context, q store.Queryer, issue string, visible func(model.Actor) bool, observe func(StepRead, bool)) ([]StepRead, error) {
	read, err := readSteps(ctx, q, []string{issue}, false)
	if err != nil {
		return nil, err
	}
	steps := read[issue].Steps
	if observe != nil {
		for _, step := range withAttempts(steps) {
			observe(step, visible(step.MadeBy))
		}
	}
	return withAttempts(slices.DeleteFunc(steps, func(step Step) bool {
		return !visible(step.MadeBy)
	})), nil
}

// IssuesStepReads answers, by issue, each issue of keys as IssueSteps answers one, an issue Legion
// never ran with an empty list. It reads every issue's runs in one statement, as IssuesSteps reads
// them, and counts none of their tuples, which its readers do not read.
func IssuesStepReads(ctx context.Context, q store.Queryer, keys []string) (map[string][]StepRead, error) {
	runs, err := readSteps(ctx, q, keys, false)
	if err != nil {
		return nil, err
	}
	reads := make(map[string][]StepRead, len(keys))
	for _, issue := range keys {
		reads[issue] = withAttempts(runs[issue].Steps)
	}
	return reads, nil
}

func withAttempts(steps []Step) []StepRead {
	type place struct {
		task, kind string
		step       int
	}
	reads := make([]StepRead, 0, len(steps))
	attempts := map[place]int{}
	for _, step := range steps {
		key := place{step.Task, step.Kind, step.Place}
		attempts[key]++
		reads = append(reads, StepRead{Step: step, Attempt: attempts[key]})
	}
	return reads
}

// IssueFirstRuns is what IssuesFirstStepReads answers of one issue: the runs it read, in the order
// they happened (compareRuns), each with its attempt, and Runs, how many runs the issue holds.
type IssueFirstRuns struct {
	Steps []StepRead
	Runs  int
}

// IssuesFirstStepReads answers the historical runs that fit in each issue's first limit steps,
// and the exact historical total. Planned gives each issue's newest task order. Native counts
// the visible, nonduplicate native attempts by issue and task. History precedes native attempts
// within each task. Unplanned tasks with history follow in the order of their first historical
// run, then unplanned native-only tasks, which do not reduce the historical budget.
//
// The order indexes bound each task's run read before it fetches the node payloads. Group counts,
// the issue's exact total and the retained nodes come from one statement snapshot. Each task's
// historical prefix preserves the attempt numbers of IssuesStepReads.
func IssuesFirstStepReads(ctx context.Context, q store.Queryer, keys []string, planned map[string][]string, limit int, native map[string]map[string]int, visibleProjects []string) (map[string]IssueFirstRuns, error) {
	order, groups, counts := "workflow_step_order", "workflow_step_groups", "workflow_step_counts"
	args := []any{keys, planned, limit, native}
	visible := ""
	if visibleProjects != nil {
		order, groups, counts = "visible_step_order", "visible_step_groups", "visible_step_counts"
		args = append(args, visibleProjects)
		visible = `with visible_step_order as not materialized (
				select o.issue, o.task, o.generation, o.started, o.id
				from workflow_step_order o join issues i on i.key = o.issue
				where o.issue = any($1) and ` + listedStepWriterVisible("$5") + `
			), visible_step_groups as materialized (
				select distinct on (issue, task) issue, task, generation, started, id,
					count(*) over (partition by issue, task) as runs
				from visible_step_order
				order by issue, task, generation, started, id
			), visible_step_counts as (
				select issue, sum(runs)::bigint as runs from visible_step_groups group by issue
			)`
	}
	rows, err := q.Query(ctx, `
		with selected as materialized (
			`+visible+`
			select c.issue, c.runs, chosen.id
			from `+counts+` c
			left join lateral (
				with planned as materialized (
					select task, max(place) as place
					from jsonb_array_elements_text($2::jsonb->c.issue) with ordinality as p(task, place)
					group by task
				), planned_groups as materialized (
					select p.task, g.generation, g.started, g.id, p.place,
						coalesce(g.runs, 0) + coalesce(($4::jsonb->c.issue->>p.task)::bigint, 0) as runs
					from planned p left join lateral (
						select * from `+groups+` where issue = c.issue and task = p.task limit 1
					) g on true
				), unplanned_groups as (
					select g.task, g.generation, g.started, g.id, null::bigint as place,
						g.runs + coalesce(($4::jsonb->c.issue->>g.task)::bigint, 0) as runs
					from `+groups+` g
					where g.issue = c.issue and g.task <> all(array(select task from planned))
					order by g.generation, g.started, g.id
					limit greatest(0, $3::bigint - (select coalesce(sum(runs), 0) from planned_groups))
				), ranked_groups as (
					select task, $3::bigint - coalesce(sum(runs) over (
						order by place nulls last, generation, started, id
						rows between unbounded preceding and 1 preceding
					), 0) as remaining
					from (select * from planned_groups union all select * from unplanned_groups) groups
				)
				select r.id
				from ranked_groups g
				cross join lateral (
					select o.id from `+order+` o where o.issue = c.issue and o.task = g.task
					order by o.generation, o.started, o.id
					limit greatest(0, g.remaining)
				) r
				where g.remaining > 0
			) chosen on true
			where c.issue = any($1)
		)
		select r.issue, n.id, n.attributes, n.made_by, n.made_at, r.runs
		from selected r
		left join lateral (
			select id, attributes, made_by, made_at from workflow_nodes
			where r.id is not null and kind = '`+KindStep+`' and id = r.id collate "default"
			limit 1
		) n on true
	`, args...)
	if err != nil {
		return nil, fmt.Errorf("read the first steps of %d issues: %w", len(keys), err)
	}
	defer rows.Close()
	steps, runs := map[string][]Step{}, map[string]int{}
	for rows.Next() {
		var issue string
		var id pgtype.Text
		var attributes, madeBy pgtype.DriverBytes
		var madeAt pgtype.Timestamptz
		var count int
		if err := rows.Scan(&issue, &id, &attributes, &madeBy, &madeAt, &count); err != nil {
			return nil, fmt.Errorf("read the first steps of %d issues: %w", len(keys), err)
		}
		runs[issue] = count
		if !id.Valid {
			continue
		}
		step, err := stepFrom(id.String, attributes, madeBy, madeAt.Time)
		if err != nil {
			return nil, err
		}
		steps[issue] = append(steps[issue], step)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the first steps of %d issues: %w", len(keys), err)
	}
	first := make(map[string]IssueFirstRuns, len(runs))
	for issue, count := range runs {
		held := steps[issue]
		slices.SortFunc(held, compareRuns)
		first[issue] = IssueFirstRuns{Steps: withAttempts(held), Runs: count}
	}
	return first, nil
}

// Record is the run as every reader outside Dispatch is given it, by the step routes and by
// `envoy-dispatch issue-records`: an absent ReturnedTo, an empty report, commit or fix_check, a nil
// Rating, a nil Experiment and a nil PullRequest are a run that has none, which the record carries
// as null, the rating and its reason both, the experiment and the variant both, and the repo and
// the pull_request both; a return to place 0 carries 0. Answers the node does not hold are null,
// and an empty list of them is [].
func (step StepRead) Record() model.StepRecord {
	record := model.StepRecord{
		ID: step.ID, Issue: step.Issue, Task: step.Task, Step: step.Place, Kind: step.Kind,
		Role: step.Role, Type: step.Type, Agent: step.Agent, Session: step.Session, Model: step.Model,
		SetModel: step.SetModel, Profile: textOrNull(step.Profile), Generation: step.Generation, Attempt: step.Attempt,
		StartedAt: step.StartedAt, EndedAt: step.EndedAt, Result: step.Result, ReturnedTo: step.ReturnedTo,
		Report: textOrNull(step.Report), StartCommit: textOrNull(step.StartCommit),
		EndCommit: textOrNull(step.EndCommit), FixCheck: textOrNull(step.FixCheck),
	}
	if step.Answers != nil {
		record.Answers = make([]model.StepAnswer, len(*step.Answers))
		for index, answer := range *step.Answers {
			record.Answers[index] = model.StepAnswer(answer)
		}
	}
	if step.Rating != nil {
		rating := *step.Rating
		record.Rating, record.RatingReason = &rating.Rating, &rating.Reason
	}
	if step.Experiment != nil {
		drawn := *step.Experiment
		record.Experiment, record.Variant = &drawn.Experiment, &drawn.Variant
	}
	if step.PullRequest != nil {
		pulled := *step.PullRequest
		record.Repo, record.PullRequest = &pulled.Repo, &pulled.Number
	}
	return record
}

func textOrNull(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

// IssueRuns is what IssuesSteps answers of one issue: every run of every step of it, in the order
// the runs happened (compareRuns), and Tuples, how many tuples those runs hold (RunTuplesOf),
// counted in the statement that read them, so the count is of exactly the runs read.
type IssueRuns struct {
	Steps  []Step
	Tuples int64
}

// IssuesSteps answers, by issue, every run of every step of each issue of keys, in the order the
// runs happened (compareRuns), and the count of the tuples of the issue's runs. An issue Legion
// never ran answers none. It reads the `part_of` tuples into those issues through
// workflow_tuples_inbound, whose predicate the literal to_kind implies, and joins each to its node
// row, so it costs their own runs and nothing else. The metrics' fallback timeline reads it for
// the runs of the steps of the roles the issues' plans define, and the Legion facts consumer keeps the
// count (legionfacts' run_tuples).
// The rollup does not read MadeAt; acceptance uses IssueSteps instead.
func IssuesSteps(ctx context.Context, q store.Queryer, keys []string) (map[string]IssueRuns, error) {
	return readSteps(ctx, q, keys, true)
}

// StepWrittenSince is a predicate of a statement over issueKey, the SQL of an issue's key: that the
// issue has a run of a step written at or after since, the SQL of a timestamptz. Each write of a
// run appends its facts as `value` tuples of the run's node stamped with the write's moment
// (appendTuples), so a start, an end, a rating, an experiment or a commit counts from when it was
// written, whatever time it states. It reads the `part_of` tuples into the issue as IssuesSteps
// does. A run's write appends no event of the issue (the step.recorded its route appends is a row
// no issue owns), so it moves no issues.updated_at, and a read of the issues changed since a time
// asks this beside that column.
func StepWrittenSince(issueKey, since string) string {
	return `exists (select 1 from workflow_tuples t
			join workflow_tuples v on v.from_kind = t.from_kind and v.from_id = t.from_id
				and v.to_kind = '` + KindValue + `' and v.asserted and v.at >= ` + since + `
			where t.to_kind = '` + KindIssue + `' and t.to_id = ` + issueKey + ` and t.kind = '` + RelationPartOf + `'
				and t.from_kind = '` + KindStep + `' and t.asserted)`
}

// readSteps reads the runs of each issue of keys as IssuesSteps answers them and, where counted,
// the count of the tuples of each run in the same statement, so the count sees the snapshot the
// runs are read in: a run write that commits while the statement runs is in both or in neither.
// Each row counts its own run's tuples (nodeTuples) and the read adds them up by issue, which is
// RunTuplesOf's count: a term that counted the issue's every run on each row would read the
// issue's run tuples once for each of its runs.
func readSteps(ctx context.Context, q store.Queryer, keys []string, counted bool) (map[string]IssueRuns, error) {
	lastColumn := `n.made_at`
	if counted {
		// legionfacts' TestAPassKeepsMainsOtherStatements compares this query with its recorded SQL.
		lastColumn = `(select count(*) from (` + nodeTuples("n.kind", "n.id") + `) own)`
	}
	rows, err := q.Query(ctx, `
		select t.to_id, n.id, n.attributes, n.made_by, `+lastColumn+`
		from workflow_tuples t
		join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
		where t.to_kind = '`+KindIssue+`' and t.to_id = any($1) and t.kind = '`+RelationPartOf+`'
			and t.from_kind = '`+KindStep+`' and t.asserted
	`, keys)
	if err != nil {
		return nil, fmt.Errorf("read the steps of %d issues: %w", len(keys), err)
	}
	defer rows.Close()
	runs := map[string]IssueRuns{}
	for rows.Next() {
		var issue, id string
		var attributes, madeBy []byte
		var tuples int64
		var madeAt time.Time
		var err error
		if counted {
			err = rows.Scan(&issue, &id, &attributes, &madeBy, &tuples)
		} else {
			err = rows.Scan(&issue, &id, &attributes, &madeBy, &madeAt)
		}
		if err != nil {
			return nil, fmt.Errorf("read the steps of %d issues: %w", len(keys), err)
		}
		step, err := stepFrom(id, attributes, madeBy, madeAt)
		if err != nil {
			return nil, err
		}
		held := runs[issue]
		held.Steps = append(held.Steps, step)
		held.Tuples += tuples
		runs[issue] = held
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the steps of %d issues: %w", len(keys), err)
	}
	for _, held := range runs {
		slices.SortFunc(held.Steps, compareRuns)
	}
	return runs, nil
}

// NewestPlan answers the plan of one issue's newest run, nil where the issue has none, as
// NewestPlans picks it.
func NewestPlan(ctx context.Context, q store.Queryer, issue string) (*Plan, error) {
	plans, err := NewestPlans(ctx, q, []string{issue})
	if err != nil {
		return nil, err
	}
	return plans[issue], nil
}

// NewestPlans answers, by issue, the plan of the newest run of each named issue that has one: the
// plan node of the issue of the highest generation, as ProjectPlans picks it (MadePlan.newerThan).
// It reads the `part_of` tuples into the issues as IssuesSteps does, in one statement, so it costs
// those issues' own plans alone.
func NewestPlans(ctx context.Context, q store.Queryer, issues []string) (map[string]*Plan, error) {
	rows, err := q.Query(ctx, `
		select t.to_id, n.id, n.attributes, n.made_at
		from workflow_tuples t
		join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
		where t.to_kind = '`+KindIssue+`' and t.to_id = any($1) and t.kind = '`+RelationPartOf+`'
			and t.from_kind = '`+KindPlan+`' and t.asserted
	`, issues)
	if err != nil {
		return nil, fmt.Errorf("read the newest plans of %d issues: %w", len(issues), err)
	}
	defer rows.Close()
	newest := make(map[string]*MadePlan)
	for rows.Next() {
		var issue, id string
		var attributes []byte
		var made time.Time
		if err := rows.Scan(&issue, &id, &attributes, &made); err != nil {
			return nil, fmt.Errorf("read the newest plans of %d issues: %w", len(issues), err)
		}
		plan, err := planFrom(id, attributes)
		if err != nil {
			return nil, err
		}
		if candidate := (MadePlan{Plan: plan, Made: made}); candidate.newerThan(newest[issue]) {
			newest[issue] = &candidate
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the newest plans of %d issues: %w", len(issues), err)
	}
	plans := make(map[string]*Plan, len(newest))
	for issue, made := range newest {
		plans[issue] = &made.Plan
	}
	return plans, nil
}

// compareRuns is the order the runs of an issue happened in: by generation, then by start, a run
// whose start never arrived first, then by id.
func compareRuns(left, right Step) int {
	if order := cmp.Compare(left.Generation, right.Generation); order != 0 {
		return order
	}
	switch {
	case left.StartedAt == nil && right.StartedAt != nil:
		return -1
	case left.StartedAt != nil && right.StartedAt == nil:
		return 1
	case left.StartedAt != nil:
		if order := left.StartedAt.Compare(*right.StartedAt); order != 0 {
			return order
		}
	}
	return cmp.Compare(left.ID, right.ID)
}

// PlanOfIssue answers the plan id of issue as its node holds it, and false where issue holds no
// plan of that id: none was written under it, or it is the plan of another issue. id is a plan's id
// in its canonical spelling, as PutPlan stores it. It reads the one node row by its key.
func PlanOfIssue(ctx context.Context, q store.Queryer, issue, id string) (Plan, bool, error) {
	rows, err := q.Query(ctx, `
		select attributes from workflow_nodes where kind = '`+KindPlan+`' and id = $1
	`, id)
	if err != nil {
		return Plan{}, false, fmt.Errorf("read plan %s of %s: %w", id, issue, err)
	}
	attributes, err := pgx.CollectOneRow(rows, pgx.RowTo[[]byte])
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Plan{}, false, nil
	case err != nil:
		return Plan{}, false, fmt.Errorf("read plan %s of %s: %w", id, issue, err)
	}
	plan, err := planFrom(id, attributes)
	switch {
	case err != nil:
		return Plan{}, false, err
	case plan.Issue != issue:
		return Plan{}, false, nil
	}
	return plan, true, nil
}

// IssueRunsRevision answers the revision of one issue's runs: the count of the workflow_tuples rows
// of every run a `part_of` tuple ties to the issue, 0 for an issue Legion never ran. Nothing updates
// a tuple and nothing deletes one, and every write that moves a run appends one or more (putNode),
// so the count rises with each commit of such a write and never falls. The live view of the issue's
// Legion state carries it, and moves on RunsChannel, which the same writes signal.
//
// It is a count and not the newest seq of those tuples, which would miss a run: two writes of one
// issue's runs hold the issue's owner lock shared (api/steps.go's lockRecordedIssue), so neither
// waits for the other, and seq is a bigserial drawn before the commit, so the write that drew the
// earlier seq can commit after the one that drew the later. A read between the two commits sees
// the later seq, and the newest seq then stays where it was when the other write lands.
//
// It reads RunTuplesOf of the issue, which IssuesSteps counts beside the runs as well, so the
// count costs the issue's own runs' tuples and nothing else.
func IssueRunsRevision(ctx context.Context, q store.Queryer, issue string) (int64, error) {
	rows, err := q.Query(ctx, `select `+RunTuplesOf("$1"), issue)
	if err != nil {
		return 0, fmt.Errorf("read the runs' revision of %s: %w", issue, err)
	}
	revision, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[int64])
	if err != nil {
		return 0, fmt.Errorf("read the runs' revision of %s: %w", issue, err)
	}
	return revision, nil
}

// ProjectPlans answers the finished issues of project that filter keeps, an issue whose status is
// done and whose closed_at is set, newest close first, its close within window ([Since, Until),
// each nil for no bound, each rounded up to the microsecond). Each issue carries its plan (the node
// of its newest generation, nil where it has none), every selection each of its plan nodes recorded
// (recordedPlanSelections), the rating of each retro in the order the retros ran, and what its runs
// hold. A run is a step node or an attempt of the task path (workflow_task_attempts), and an
// attempt that both records hold, an imported one, is one run. Attempts counts the runs, Failures
// the runs of kind step that failed, and Fixes the runs that name a fix_check. StartedAt and
// EndedAt hold the earliest start and latest end. FailedSteps counts failed step nodes of kind
// step, and the experiment and variant are those the step nodes of
// its newest generation name (nil where none of them names one); SetModelSteps counts its step
// nodes that name an agent against their set model. A finished issue Legion never ran is listed
// with none of these. Beside the issues it counts every one the window and PlannedOrRated keep, and
// every finished issue of the window.
//
// An attempt ends at the first event that accepted its standing report, else at the end of that
// report's launch. With no standing report the latest launch supplies the end. The merge and retro
// kinds come from generatedTaskOf. When a step node and an attempt have the same ID, the step node's
// recorded times and rating take precedence.
//
// It is one statement for the whole project, whatever the number of issues, and the statement
// keeps and bounds the issues itself, so it answers the rows of the issues it lists and no others:
// the project's finished issues, those of them with a plan node, a run whose rating is not 0 or a
// retro attempt whose standing report holds a rating when PlannedOrRated asks (stepFrom's reading
// of a rating), the requested page by close, each left-joined through the `part_of` tuples into it
// (workflow_tuples_inbound, whose predicate the literal to_kind implies) to the node rows of its
// runs and plans, and by its key to its attempts, each with its standing report, that report's
// launch, its latest launch and its plan node. Its one row of counts stands alone when it lists no
// issue.
func ProjectPlans(ctx context.Context, q store.Queryer, project string, window Window, filter PlansFilter) (PlansRead, error) {
	// A null limit, which a Limit of 0 sends, keeps every issue.
	var limit *int
	if filter.Limit > 0 {
		limit = &filter.Limit
	}
	partOf := `t.to_kind = '` + KindIssue + `' and t.kind = '` + RelationPartOf + `' and t.asserted`
	standing := `r.issue_key = a.issue_key and r.run_id = a.id and r.state in ('accepted', 'applied')`
	nativeVisible := `($7::text[] is null or a.team_project in ('', $1) or a.team_project = any($7))`
	// Positional records name the writer, not a team_project column. Use the same
	// provenance as DispatchWorkflowActor.HiddenFrom.
	daemonProject := func(session string) string {
		return `substring(` + session + ` from '^` + contracts.LegionDaemonSessionPrefix + `(.*)$')`
	}
	positionalVisible := `($7::text[] is null or n.made_by->>'kind' <> 'session' or not exists (
		select from unnest(array[n.made_by->>'project', ` + daemonProject("n.made_by->>'id'") + `,
			` + daemonProject("n.made_by#>>'{act,session}'") + `]) as named(project)
		where named.project not in ('', $1) and named.project <> all($7)
	))`
	rows, err := q.Query(ctx, `
		with finished as (
			select i.key, i.title, i.closed_at
			from issues i
			where i.project_key = $1 and i.status = 'done' and i.closed_at is not null
				and ($2::timestamptz is null or i.closed_at >= $2)
				and ($3::timestamptz is null or i.closed_at < $3)
		), kept as (
			select f.key, f.title, f.closed_at
			from finished f
			where not $4::boolean or exists (
				select 1
				from workflow_tuples t join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
				where `+partOf+` and t.to_id = f.key
					and (t.from_kind = '`+KindPlan+`'
						or (t.from_kind = '`+KindStep+`' and `+positionalVisible+` and (n.attributes->>'`+AttributeRating+`')::int <> 0))
			) or exists (
				select 1
				from workflow_task_attempts a join workflow_run_reports r on `+standing+`
				where a.issue_key = f.key and a.task_key like '`+generatedTaskPrefix+generatedRetro+`/%' and r.rating is not null
					and `+nativeVisible+`
			)
		), listed as (
			select k.key, k.title, k.closed_at
			from kept k
			order by k.closed_at desc, k.key
			limit $5::int offset $6::bigint
		), records as (
			select l.key as issue, n.kind, n.id, n.attributes, n.made_by, n.made_at,
				case when n.kind = '`+KindPlan+`' then (
					select json_agg(json_build_object('kind', v.kind, 'value', v.to_id) order by v.seq)
					from workflow_tuples v
					where v.from_kind = n.kind and v.from_id = n.id and v.to_kind = '`+KindValue+`' and v.asserted
						and v.kind in ('`+AttributeSource+`', '`+AttributeArtifactID+`', '`+AttributeVersion+`', '`+AttributePlanGroup+`',
							'`+AttributeProductionCheckRole+`', '`+attributePlanTextEditReceipt+`', '`+AttributeTasks+`')
				) end as history,
				null::text as task_key, null::timestamptz as ended_at, null::bigint as generation,
				null::text as decision, null::bigint as rating, null::text as rating_reason, null::text as fix_check
			from listed l
			join workflow_tuples t on `+partOf+` and t.to_id = l.key and t.from_kind in ('`+KindStep+`', '`+KindPlan+`')
			join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
			where n.kind = '`+KindPlan+`' or `+positionalVisible+`
			union all
			select l.key, '`+projectPlansAttempt+`', a.id::text, null, null, a.started_at, null,
				a.task_key, case when r.id is null then latest.ended_at else coalesce(accepted.at, reported.ended_at) end,
				(p.attributes->>'`+AttributeGeneration+`')::bigint, r.task_decision, r.rating, r.rating_reason, a.fix_check
			from listed l
			join workflow_task_attempts a on a.issue_key = l.key and `+nativeVisible+`
			left join workflow_run_reports r on `+standing+`
			left join workflow_run_launches reported
				on reported.issue_key = r.issue_key and reported.run_id = r.run_id and reported.launch = r.launch
			left join lateral (
				select launch.ended_at
				from workflow_run_launches launch
				where launch.issue_key = a.issue_key and launch.run_id = a.id
				order by launch.launch desc
				limit 1
			) latest on true
			left join lateral (
				select min(e.created_at) as at
				from events e
				where r.id is not null and e.issue_key = a.issue_key and e.type = '`+report.Event+`'
					and e.payload->>'receipt' = r.id::text and e.payload->>'run' = a.id::text
			) accepted on true
			left join workflow_nodes p on p.kind = '`+KindPlan+`' and p.id = a.plan_id
		)
		select (select count(*) from kept), (select count(*) from finished),
			l.key, l.title, l.closed_at, n.kind, n.id, n.attributes, n.made_by, n.made_at, n.history,
			n.task_key, n.ended_at, n.generation, n.decision, n.rating, n.rating_reason, n.fix_check
		from (values (1)) as answer (one)
		left join (listed l left join records n on n.issue = l.key) on true
		order by l.closed_at desc, l.key
	`, project, store.MicrosecondCeiling(window.Since), store.MicrosecondCeiling(window.Until), filter.PlannedOrRated, limit, filter.Offset,
		filter.VisibleProjects)
	if err != nil {
		return PlansRead{}, fmt.Errorf("read the plans of %s: %w", project, err)
	}
	defer rows.Close()

	type planHistory struct {
		node       MadePlan
		selections []Plan
	}
	type gathering struct {
		issue    IssuePlan
		runs     []Step
		attempts []projectAttempt
		plans    []planHistory
	}
	var issues []gathering
	var read PlansRead
	for rows.Next() {
		var key, title, kind, id, taskKey, decision, ratingReason, fixCheck *string
		var closed, made, ended *time.Time
		var attributes, madeBy, selectionTuples []byte
		var generation, rating *int64
		if err := rows.Scan(&read.Total, &read.FinishedTotal, &key, &title, &closed, &kind, &id, &attributes, &madeBy, &made,
			&selectionTuples, &taskKey, &ended, &generation, &decision, &rating, &ratingReason, &fixCheck); err != nil {
			return PlansRead{}, fmt.Errorf("read the plans of %s: %w", project, err)
		}
		if key == nil {
			continue
		}
		if len(issues) == 0 || issues[len(issues)-1].issue.Issue != *key {
			issues = append(issues, gathering{issue: IssuePlan{Issue: *key, Title: *title, ClosedAt: closed.UTC()}})
		}
		last := &issues[len(issues)-1]
		switch {
		case kind == nil:
		case *kind == KindStep:
			step, err := stepFrom(*id, attributes, madeBy, *made)
			if err != nil {
				return PlansRead{}, err
			}
			last.runs = append(last.runs, step)
		case *kind == KindPlan:
			plan, err := planFrom(*id, attributes)
			if err != nil {
				return PlansRead{}, err
			}
			current := MadePlan{Plan: plan, Made: *made}
			selections, err := recordedPlanSelections(plan, selectionTuples)
			if err != nil {
				return PlansRead{}, err
			}
			last.plans = append(last.plans, planHistory{node: current, selections: selections})
		case *kind == projectPlansAttempt:
			last.attempts = append(last.attempts, attemptFrom(*id, *taskKey, made, ended, generation, decision, rating, ratingReason, fixCheck))
		}
	}
	if err := rows.Err(); err != nil {
		return PlansRead{}, fmt.Errorf("read the plans of %s: %w", project, err)
	}

	read.Issues = make([]IssuePlan, 0, len(issues))
	for _, gathered := range issues {
		issue := gathered.issue
		slices.SortFunc(gathered.plans, func(a, b planHistory) int { return b.node.compare(a.node) })
		if len(gathered.plans) != 0 {
			issue.Plan = &gathered.plans[0].node.Plan
		}
		for _, history := range gathered.plans {
			issue.Plans = append(issue.Plans, history.selections...)
		}
		attempts := make(map[string]projectRun, len(gathered.attempts))
		for _, attempt := range gathered.attempts {
			attempts[attempt.run.id] = attempt.run
		}
		type ratedRun struct {
			run    Step
			rating Rating
		}
		var ratings []ratedRun
		slices.SortFunc(gathered.runs, compareRuns)
		// The runs come in the order of their generation, so a run of a newer generation than the
		// one read so far drops the variant an older generation named.
		var newest int64
		for _, step := range gathered.runs {
			if step.Generation > newest {
				newest, issue.Experiment = step.Generation, nil
			}
			if issue.Experiment == nil {
				issue.Experiment = step.Experiment
			}
			failed := step.Kind == StepKindStep && step.Result == ResultFailed
			if failed {
				issue.FailedSteps++
			}
			run := projectRun{id: step.ID, start: step.StartedAt, end: step.EndedAt, failed: failed, fix: step.FixCheck != ""}
			if attempt, both := attempts[step.ID]; both {
				attempts[step.ID] = run.over(attempt)
			} else {
				issue.addRun(run)
			}
			// A run that names an agent falls in one count (SetModelSteps). A node that holds no
			// answers does not know them, so its run is unknown, never on.
			switch {
			case step.Agent == "":
			case step.SetModel == "" || step.Answers == nil:
				issue.SetModelSteps.Unknown++
			case slices.ContainsFunc(*step.Answers, func(answer StepAnswer) bool { return answer.Model != step.SetModel }):
				issue.SetModelSteps.Off++
			default:
				issue.SetModelSteps.On++
			}
			if step.Kind == StepKindRetro && step.Rating != nil {
				ratings = append(ratings, ratedRun{run: step,
					rating: Rating{Rating: step.Rating.Rating, Reason: step.Rating.Reason, StepID: step.ID, EndedAt: step.EndedAt}})
			}
		}
		for _, attempt := range gathered.attempts {
			run := attempts[attempt.run.id]
			issue.addRun(run)
			if attempt.rating != nil && !slices.ContainsFunc(ratings, func(rated ratedRun) bool { return rated.run.ID == run.id }) {
				rating := *attempt.rating
				rating.EndedAt = run.end
				ratings = append(ratings, ratedRun{run: Step{ID: run.id, Generation: attempt.generation, StartedAt: run.start}, rating: rating})
			}
		}
		slices.SortFunc(ratings, func(a, b ratedRun) int { return compareRuns(a.run, b.run) })
		for _, rated := range ratings {
			issue.Ratings = append(issue.Ratings, rated.rating)
		}
		read.Issues = append(read.Issues, issue)
	}
	return read, nil
}

// projectPlansAttempt is the kind ProjectPlans' statement gives the row of an attempt, beside the
// node kinds of its other rows.
const projectPlansAttempt = "task_attempt"

// projectRun is one run of a finished issue as ProjectPlans counts it: its id, its start and end
// (nil where it holds none), whether it is of kind step and failed, and whether it names a
// fix_check.
type projectRun struct {
	id          string
	start, end  *time.Time
	failed, fix bool
}

// over is the one run that run, a step node, and attempt, the attempt of the same id, make: the
// Steps read shows such an attempt by its step node, so the run starts and ends where the node
// does, and where the node holds no start or no end where the attempt does. It failed where either
// failed, and is a fix where either names a fix_check.
func (run projectRun) over(attempt projectRun) projectRun {
	run.start, run.end = cmp.Or(run.start, attempt.start), cmp.Or(run.end, attempt.end)
	run.failed, run.fix = run.failed || attempt.failed, run.fix || attempt.fix
	return run
}

// addRun counts run among issue's runs, its failure and its fix, and widens issue's start and end
// to hold it.
func (issue *IssuePlan) addRun(run projectRun) {
	issue.Attempts++
	if run.failed {
		issue.Failures++
	}
	if run.fix {
		issue.Fixes++
	}
	if run.start != nil && (issue.StartedAt == nil || run.start.Before(*issue.StartedAt)) {
		issue.StartedAt = run.start
	}
	if run.end != nil && (issue.EndedAt == nil || run.end.After(*issue.EndedAt)) {
		issue.EndedAt = run.end
	}
}

// projectAttempt is one attempt of the task path as ProjectPlans reads it: its run, its generation
// (its plan node's, else the one its generated task names, else 0), and the rating of its standing
// report where it is a retro (nil otherwise), without its end, which comes from the run.
type projectAttempt struct {
	run        projectRun
	generation int64
	rating     *Rating
}

// attemptFrom reads one attempt row of ProjectPlans' statement, as the Steps read reads the attempt
// (projectNativeSteps): a generated merger or retro task is no step, so its failure is no failure.
func attemptFrom(id, taskKey string, started, ended *time.Time, generation *int64, decision *string, rating *int64,
	reason *string, fixCheck *string) projectAttempt {
	duty, generated := generatedTaskOf(taskKey)
	step := !generated || (duty.role != generatedMerger && duty.role != generatedRetro)
	attempt := projectAttempt{run: projectRun{
		id: id, start: started, end: ended,
		failed: step && decision != nil && report.TaskDecision(*decision) == report.TaskFail,
		fix:    fixCheck != nil && *fixCheck != "",
	}}
	switch {
	case generation != nil:
		attempt.generation = *generation
	case generated:
		attempt.generation = duty.generation
	}
	if generated && duty.role == generatedRetro && rating != nil && reason != nil {
		attempt.rating = &Rating{Rating: int(*rating), Reason: *reason, StepID: id}
	}
	return attempt
}

// MadePlan is a plan with a moment: when its node was made in ProjectPlans, and when its version
// was written in IssuesPlans. The moment picks between two plans of one generation (compare).
type MadePlan struct {
	Plan Plan
	Made time.Time
}

// newerThan answers whether candidate is newer than held (nil for none), in compare's order.
func (candidate MadePlan) newerThan(held *MadePlan) bool {
	return held == nil || candidate.compare(*held) > 0
}

// compare orders candidate before other when it is older: of a lower generation, or of the same
// generation and made earlier, or made at the same moment with the smaller id, so a read picks
// one plan whatever order the rows came in.
func (candidate MadePlan) compare(other MadePlan) int {
	return cmp.Or(cmp.Compare(candidate.Plan.Generation, other.Plan.Generation), candidate.Made.Compare(other.Made),
		cmp.Compare(candidate.Plan.ID, other.Plan.ID))
}

// PutPlan appends version and metadata tuples before tasks. Replaying that order gives each
// selection its own fields. A same-version metadata write can add fields without appending tasks.
// The edit receipt applies only to the version it names.
func recordedPlanSelections(current Plan, history []byte) ([]Plan, error) {
	var tuples []struct {
		Kind  string `json:"kind"`
		Value string `json:"value"`
	}
	if history != nil {
		if err := json.Unmarshal(history, &tuples); err != nil {
			return nil, fmt.Errorf("decode the selection history of plan %s: %w", current.ID, err)
		}
	}
	plan := Plan{ID: current.ID, Issue: current.Issue, Project: current.Project, Generation: current.Generation}
	var selections []Plan
	var artifact string
	var version int
	var receipt *planTextEditReceipt
	for _, tuple := range tuples {
		switch tuple.Kind {
		case AttributeSource:
			plan.Source = tuple.Value
		case AttributePlanGroup:
			plan.Group = tuple.Value
		case AttributeProductionCheckRole:
			plan.ProductionCheckRole = tuple.Value
		case attributePlanTextEditReceipt:
			receipt = &planTextEditReceipt{}
			if err := json.Unmarshal([]byte(tuple.Value), receipt); err != nil {
				return nil, fmt.Errorf("decode the text edit receipt of plan %s: %w", plan.ID, err)
			}
		case AttributeArtifactID:
			artifact = tuple.Value
		case AttributeVersion:
			// A version opens a write that names its tasks, so the fields appended since the last
			// selection's tasks were set by writes that held that selection.
			if last := len(selections) - 1; last >= 0 {
				selections[last].Group, selections[last].ProductionCheckRole = plan.Group, plan.ProductionCheckRole
			}
			number, err := strconv.Atoi(tuple.Value)
			if err != nil {
				return nil, fmt.Errorf("decode the version of plan %s: %w", plan.ID, err)
			}
			version = number
		case AttributeTasks:
			var stored []storedPlanTask
			if err := json.Unmarshal([]byte(tuple.Value), &stored); err != nil {
				return nil, fmt.Errorf("decode the tasks of plan %s: %w", plan.ID, err)
			}
			plan.Tasks, plan.Document, plan.TextEditBaseVersion = restorePlanTasks(stored), nil, nil
			if version > 0 && artifact != "" {
				plan.Document = &PlanDocument{ArtifactID: artifact, Version: version}
			}
			if receipt != nil && receipt.Version == version {
				plan.TextEditBaseVersion = new(receipt.BaseVersion)
			}
			if last := len(selections) - 1; last >= 0 && samePlanSelection(selections[last], plan) {
				selections[last] = plan
			} else {
				selections = append(selections, plan)
			}
		}
	}
	if len(selections) == 0 {
		return []Plan{current}, nil
	}
	selections[len(selections)-1] = current
	slices.Reverse(selections)
	return selections, nil
}

func samePlanSelection(a, b Plan) bool {
	if a.Source != b.Source {
		return false
	}
	if a.Document == nil || b.Document == nil {
		return a.Document == b.Document
	}
	return *a.Document == *b.Document
}

// IssuePlans is what IssuesPlans answers of one issue: each version of the plan of each of its
// runs, oldest first, and Tuples, how many tuples its plan nodes hold (PlanTuplesOf), counted in
// the statement that read the versions, so the count is of exactly the plans read.
// The newest plan node can differ from the newest version because they use different write times.
type IssuePlans struct {
	Versions   []MadePlan
	Tuples     int64
	newest     *MadePlan
	selectedAt time.Time
}

// SelectedPlan returns the same plan node NewestPlan would read for the issue. Made dates
// that node's creation, or the later selection of a default plan that passed over an owner's plan.
func (plans IssuePlans) SelectedPlan() *MadePlan {
	if plans.newest == nil {
		return nil
	}
	selected := *plans.newest
	selected.Made = plans.selectedAt
	return &selected
}

// IssuesPlans answers, by issue, each version of the plan of each run of each issue of keys, with
// the moment that version's write made it, oldest first in compare's order, and the count of the
// tuples of the issue's plan nodes. One run keeps one plan node, whose made_at is its first
// write's, and a later version replaces the node's tasks whole (planFact); every write of the
// tasks appends a value tuple of them, stamped with the write's moment (putNode). So each version
// is read from its tuple, with its document version from the tuple the same write appended, and
// the metrics' fallback timeline reads each mark by the version in force at that mark, not the
// whole run by the newest. An issue Legion never ran answers none.
//
// It is one statement of two arms, so the count sees the snapshot the versions are read in: a
// plan write that commits while the statement runs is in both or in neither. The first answers
// each `part_of` tuple of a plan node into an issue of keys (workflow_tuples_inbound, whose
// predicate the literal to_kind implies) with its node's row and each of the node's `tasks` and
// `version` value tuples (workflow_tuples_values, keyed by the node and the two literal kinds), or
// one row with no tuple for a node that holds neither, each tuple's value cast to what it holds;
// the second answers PlanTuplesOf of each key once. Go pairs a `tasks` tuple with the `version`
// tuples of its moment (pairedVersions): a join of the two in the statement read a node's
// `version` tuples once for each of its `tasks` tuples, and a join of them through common table
// expressions made the planner scan an expression again for each row.
//
// Its bound, in rows read: of workflow_tuples, the `part_of` tuples of the issues' plan nodes
// (one for each node answered), each answered node's `tasks` and `version` tuples once, and for
// each key one probe of workflow_tuples_inbound with that issue's `part_of` tuples and every tuple
// of its plan nodes once; of workflow_nodes, one row for each node answered, by its key.
func IssuesPlans(ctx context.Context, q store.Queryer, keys []string) (map[string]IssuePlans, error) {
	rows, err := q.Query(ctx, `
		select t.seq, t.to_id, n.id, n.attributes, n.made_at,
			case when v.kind = '`+AttributeTasks+`' then v.to_id::jsonb end,
			case when v.kind = '`+AttributeVersion+`' then v.to_id::bigint end,
			v.at, null::bigint
		from workflow_tuples t join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
		left join workflow_tuples v on v.from_kind = n.kind and v.from_id = n.id
			and v.kind in ('`+AttributeTasks+`', '`+AttributeVersion+`') and v.to_kind = '`+KindValue+`' and v.asserted
		where t.to_kind = '`+KindIssue+`' and t.to_id = any($1) and t.kind = '`+RelationPartOf+`'
			and t.from_kind = '`+KindPlan+`' and t.asserted
		union all
		select null, k.key, null, null, null, null, null, null, `+PlanTuplesOf("k.key")+`
		from unnest($1::text[]) k (key)
	`, keys)
	if err != nil {
		return nil, fmt.Errorf("read the plans of %d issues: %w", len(keys), err)
	}
	defer rows.Close()
	nodes := map[int64]*planNode{}
	counts := map[string]int64{}
	for rows.Next() {
		var part, version, tuples pgtype.Int8
		var issue string
		var id pgtype.Text
		var attributes, tasks []byte
		var made, at pgtype.Timestamptz
		if err := rows.Scan(&part, &issue, &id, &attributes, &made, &tasks, &version, &at, &tuples); err != nil {
			return nil, fmt.Errorf("read the plans of %d issues: %w", len(keys), err)
		}
		if !part.Valid {
			counts[issue] = tuples.Int64
			continue
		}
		node := nodes[part.Int64]
		if node == nil {
			plan, err := planFrom(id.String, attributes)
			if err != nil {
				return nil, err
			}
			node = &planNode{issue: issue, plan: plan, made: made.Time}
			nodes[part.Int64] = node
		}
		switch {
		case tasks != nil:
			var steps []PlanTask
			if err := json.Unmarshal(tasks, &steps); err != nil {
				return nil, fmt.Errorf("decode the tasks of plan %s: %w", id.String, err)
			}
			node.tasks = append(node.tasks, tasksTuple{tasks: steps, at: at.Time})
		case version.Valid:
			node.versions = append(node.versions, versionTuple{version: int(version.Int64), at: at.Time})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the plans of %d issues: %w", len(keys), err)
	}
	plans := map[string]IssuePlans{}
	for _, node := range nodes {
		held := plans[node.issue]
		held.Versions = node.pairedVersions(held.Versions)
		if candidate := (MadePlan{Plan: node.plan, Made: node.made}); candidate.newerThan(held.newest) {
			held.newest = &candidate
			held.selectedAt = node.selectionAt()
		}
		plans[node.issue] = held
	}
	for issue, held := range plans {
		held.Tuples = counts[issue]
		slices.SortFunc(held.Versions, MadePlan.compare)
		plans[issue] = held
	}
	return plans, nil
}

type planNode struct {
	issue    string
	plan     Plan
	made     time.Time
	tasks    []tasksTuple
	versions []versionTuple
}

func (node *planNode) selectionAt() time.Time {
	selected := node.made
	if node.plan.Document == nil {
		var heldOwner bool
		for _, version := range node.versions {
			if version.version != 0 {
				heldOwner = true
			} else if heldOwner {
				selected, heldOwner = version.at, false
			}
		}
	}
	return selected.UTC()
}

// tasksTuple is one `tasks` value tuple of a plan node: the tasks one write gave it, and the
// moment of that write.
type tasksTuple struct {
	tasks []PlanTask
	at    time.Time
}

// versionTuple is one `version` value tuple of a plan node: the document version one write gave
// it, and the moment of that write.
type versionTuple struct {
	version int
	at      time.Time
}

// pairedVersions appends to versions each version of node's plan: one for each `tasks` tuple and
// `version` tuple of one moment, one for a `tasks` tuple with no `version` tuple at its moment,
// none for a `version` tuple with no `tasks` tuple at its moment, and, for a node with no `tasks`
// tuple, one from the node's row at its made_at. A version holds the node's row with the tasks of
// its `tasks` tuple and the document version of its `version` tuple, and none of either where it
// has no such tuple: the row's own are its newest write's, and would give an older version the
// newest's. A plan with no document holds no document version (planFrom).
func (node *planNode) pairedVersions(versions []MadePlan) []MadePlan {
	base := node.plan
	base.Tasks = nil
	if base.Document != nil {
		base.Document = &PlanDocument{ArtifactID: base.Document.ArtifactID}
	}
	if len(node.tasks) == 0 {
		return append(versions, MadePlan{Plan: base, Made: node.made.UTC()})
	}
	byMoment := func(tuple versionTuple, at time.Time) int { return tuple.at.Compare(at) }
	slices.SortFunc(node.versions, func(left, right versionTuple) int { return left.at.Compare(right.at) })
	for _, tasks := range node.tasks {
		plan := base
		plan.Tasks = tasks.tasks
		first, paired := slices.BinarySearchFunc(node.versions, tasks.at, byMoment)
		if !paired {
			versions = append(versions, MadePlan{Plan: plan, Made: tasks.at.UTC()})
			continue
		}
		for _, tuple := range node.versions[first:] {
			if !tuple.at.Equal(tasks.at) {
				break
			}
			versioned := plan
			if plan.Document != nil {
				versioned.Document = &PlanDocument{ArtifactID: plan.Document.ArtifactID, Version: tuple.version}
			}
			versions = append(versions, MadePlan{Plan: versioned, Made: tasks.at.UTC()})
		}
	}
	return versions
}

// IssuesOfSignals answers the keys of the issues that payloads of RunsChannel and PlansChannel
// stand for. A number is the seq of a tuple and stands for the issue that the tuple's node is part
// of, or for none where no such tuple is. A server of an older build sends the issue's key, which
// stands for itself.
func IssuesOfSignals(ctx context.Context, q store.Queryer, payloads []string) ([]string, error) {
	// kept for one release: keyed-notifications
	tuples, issues := pglisten.Numbers(payloads)
	if len(tuples) == 0 {
		return issues, nil
	}
	rows, err := q.Query(ctx, `
		select distinct part.to_id
		from workflow_tuples signalled
		join workflow_tuples part on part.from_kind = signalled.from_kind and part.from_id = signalled.from_id
		where signalled.seq = any($1) and part.kind = '`+RelationPartOf+`' and part.to_kind = '`+KindIssue+`' and part.asserted`, tuples)
	if err != nil {
		return nil, fmt.Errorf("read the issues of the signalled runs and plans: %w", err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the issues of the signalled runs and plans: %w", err)
	}
	return append(issues, read...), nil
}

// PlanTuplesOf is the SQL term that counts the tuples of the plan nodes of one issue, the issue
// whose key the SQL expression issue gives (issueTuplesOf). Nothing updates or deletes a tuple,
// and every write that moves a plan appends one (putNode), so the count rises with each commit of
// such a write and with nothing else, whichever order two writes commit in, as IssueRunsRevision
// says of a run's. IssuesPlans reads it beside the plans, and the Legion facts consumer compares a
// stored row's count with it (legionfacts' workflowMoved), so the two count by this one term.
func PlanTuplesOf(issue string) string {
	return issueTuplesOf(KindPlan, issue)
}

// RunTuplesOf is the SQL term that counts the tuples of the runs of one issue, the issue whose key
// the SQL expression issue gives (issueTuplesOf): the revision of its runs (IssueRunsRevision).
// IssuesSteps counts the same tuples beside the runs, run by run, and the Legion facts consumer
// compares a stored row's count with it (legionfacts' workflowMoved).
func RunTuplesOf(issue string) string {
	return issueTuplesOf(KindStep, issue)
}

// issueTuplesOf is the SQL term that counts the tuples of the nodes of kind nodeKind of one issue,
// the issue whose key the SQL expression issue gives: every value tuple and every relation of each
// node of that kind that an asserted `part_of` tuple ties to that issue (nodeTuples). It reads the
// `part_of` tuples into the issue through workflow_tuples_inbound, whose predicate the literal
// to_kind implies, so it costs the issue's own nodes' tuples and nothing else.
func issueTuplesOf(nodeKind, issue string) string {
	return `(select count(*)
		from workflow_tuples part, lateral (` + nodeTuples("part.from_kind", "part.from_id") + `) tuples
		where part.to_kind = '` + KindIssue + `' and part.to_id = ` + issue + ` and part.kind = '` + RelationPartOf + `'
			and part.from_kind = '` + nodeKind + `' and part.asserted)`
}

// nodeTuples is the SQL query of one row for each tuple of one node, the node whose kind and id
// the SQL expressions kind and id give: its value tuples through workflow_tuples_values and its
// relations through workflow_tuples_current, the two partial indexes that key a node's tuples by
// the node, the literal to_kind of each half implying its index's predicate. A query that named no
// to_kind would imply neither predicate and read the whole table.
func nodeTuples(kind, id string) string {
	return `select 1 from workflow_tuples v
			where v.from_kind = ` + kind + ` and v.from_id = ` + id + ` and v.to_kind = '` + KindValue + `'
			union all
			select 1 from workflow_tuples r
			where r.from_kind = ` + kind + ` and r.from_id = ` + id + ` and r.to_kind <> '` + KindValue + `'`
}
