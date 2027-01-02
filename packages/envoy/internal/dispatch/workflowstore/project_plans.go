package workflowstore

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ProjectPlans answers the finished issues of project that filter keeps, an issue whose status is
// done and whose closed_at is set, newest close first, its close within window ([Since, Until),
// each nil for no bound, each rounded up to the microsecond). Each issue carries its plan (the node
// of its newest generation, nil where it has none), every selection each of its plan nodes recorded
// (recordedPlanSelections), the rating of each retro in the order the retros ran, and what its runs
// hold. A run is a step node or an attempt of the task path (workflow_task_attempts), and the two
// records of an imported run are one run (OverNodes). Attempts counts the runs, Failures the runs of
// kind step that failed, and Fixes the runs that name a fix_check. StartedAt and EndedAt hold the
// earliest start and latest end. FailedSteps counts failed step nodes of kind step, and the
// experiment and variant are those the step nodes of its newest generation name (nil where none of
// them names one); SetModelSteps counts its runs that name an agent against their set model. A
// finished issue Legion never ran is listed with none of these. Beside the issues it counts every
// one the window and PlannedOrRated keep, and every finished issue of the window.
//
// An attempt ends at the first event that accepted its standing report, else at the end of that
// report's launch. With no standing report the latest launch with a session supplies the end.
//
// It is one statement for the whole project, whatever the number of issues, and the statement
// keeps and bounds the issues itself, so it answers the rows of the issues it lists and no others:
// the project's finished issues, those of them with a plan node, a run whose rating is not 0 or a
// retro attempt whose standing report holds a rating when PlannedOrRated asks (stepFrom's reading
// of a rating), the requested page by close, each left-joined through the `part_of` tuples into it
// (workflow_tuples_inbound, whose predicate the literal to_kind implies) to the node rows of its
// runs and plans, and by its key to its attempts, each with its standing report, its launches
// and its plan node. Its one row of counts stands alone when it lists no issue.
//
// Its searches of the plans and steps of one issue end in `offset 0`, which keeps Postgres from
// joining them another way: where the links of every kind share one table, it counts those from
// all steps and plans into their issues far too low, and then reads all of them first.
func ProjectPlans(ctx context.Context, q store.Queryer, project string, window Window, filter PlansFilter) (PlansRead, error) {
	// A null limit, which a Limit of 0 sends, keeps every issue.
	var limit *int
	if filter.Limit > 0 {
		limit = &filter.Limit
	}
	native, positional := plansRunsVisible("f.project_key", "$7")
	read, err := readPlans(ctx, q, plansStatement(`finished as (
			select i.key, i.project_key, i.title, i.closed_at
			from issues i
			where i.project_key = $1 and i.status = 'done' and i.closed_at is not null
				and ($2::timestamptz is null or i.closed_at >= $2)
				and ($3::timestamptz is null or i.closed_at < $3)
		), kept as (
			select f.key, f.project_key, f.title, f.closed_at
			from finished f
			where not $4::boolean or exists (
				select 1
				from workflow_tuples t join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
				where `+plansPartOf+` and t.to_id = f.key and t.from_kind = '`+KindPlan+`'
				offset 0
			) or exists (
				select 1
				from workflow_tuples t join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
				where `+plansPartOf+` and t.to_id = f.key and t.from_kind = '`+KindStep+`'
					and `+positional+` and (n.attributes->>'`+AttributeRating+`')::int <> 0
				offset 0
			) or exists (
				select 1
				from workflow_task_attempts a join workflow_run_reports r on `+plansStandingReport+`
				where a.issue_key = f.key and `+GeneratedRetroSQL("a.task_key")+` and r.rating is not null
					and `+native+` and `+AttemptStarted("a.issue_key", "a.id")+`
			)
		), listed as (
			select k.key, k.project_key, k.title, k.closed_at
			from kept k
			order by k.closed_at desc, k.key
			limit $5::int offset $6::bigint
		)`, `(select count(*) from kept), (select count(*) from finished)`, "$7"),
		project, store.MicrosecondCeiling(window.Since), store.MicrosecondCeiling(window.Until), filter.PlannedOrRated, limit, filter.Offset,
		filter.VisibleProjects)
	if err != nil {
		return PlansRead{}, fmt.Errorf("read the plans of %s: %w", project, err)
	}
	return read, nil
}

// PlansOfIssues answers of each issue keys names what ProjectPlans answers of a finished one, in no
// order. An issue that is not done is answered with what its records hold so far, and with a zero
// ClosedAt while it is open. A key that names no issue is not answered. It is one statement,
// whatever the number of keys. A run that an agent of another project recorded is left out where
// visibleProjects, as PlansFilter.VisibleProjects, does not list that project. A generic plan of the
// statement expects ten keys and joins the records of more by a nested loop, so a transaction that
// reads a page sets plan_cache_mode to force_custom_plan first.
func PlansOfIssues(ctx context.Context, q store.Queryer, keys, visibleProjects []string) ([]IssuePlan, error) {
	read, err := readPlans(ctx, q, plansStatement(`listed as (
			select i.key, i.project_key, i.title, i.closed_at
			from issues i
			where i.key = any($1::text[])
		)`, `0, 0`, "$2"), keys, visibleProjects)
	if err != nil {
		return nil, fmt.Errorf("read the plans of %d issues: %w", len(keys), err)
	}
	return read.Issues, nil
}

const (
	plansPartOf         = `t.to_kind = '` + KindIssue + `' and t.kind = '` + RelationPartOf + `' and t.asserted`
	plansStandingReport = `r.issue_key = a.issue_key and r.run_id = a.id and r.state in ('accepted', 'applied')`
)

func plansRunsVisible(project, visible string) (native, positional string) {
	daemonProject := func(session string) string {
		return `substring(` + session + ` from '^` + contracts.LegionDaemonSessionPrefix + `(.*)$')`
	}
	positional = `(` + visible + `::text[] is null or n.made_by->>'kind' <> 'session' or not exists (
		select from unnest(array[n.made_by->>'project', ` + daemonProject("n.made_by->>'id'") + `,
			` + daemonProject("n.made_by#>>'{act,session}'") + `]) as named(project)
		where named.project not in ('', ` + project + `) and named.project <> all(` + visible + `)
	))`
	native = `(` + visible + `::text[] is null or a.team_project in ('', ` + project + `) or a.team_project = any(` + visible + `))`
	return native, positional
}

func plansStatement(listed, counts, visible string) string {
	native, positional := plansRunsVisible("l.project_key", visible)
	return `
		with ` + listed + `, records as (
			select l.key as issue, n.kind, n.id, n.attributes, n.made_by, n.made_at,
				case when n.kind = '` + KindPlan + `' then (
					select json_agg(json_build_object('kind', v.kind, 'value', v.to_id) order by v.seq)
					from workflow_tuples v
					where v.from_kind = n.kind and v.from_id = n.id and v.to_kind = '` + KindValue + `' and v.asserted
						and v.kind in ('` + AttributeSource + `', '` + AttributeArtifactID + `', '` + AttributeVersion + `', '` + AttributePlanGroup + `',
							'` + attributePlanTextEditReceipt + `', '` + AttributeTasks + `')
				) end as history,
				null::text as task_key, null::timestamptz as accepted_at, null::bigint as generation,
				null::text as decision, null::json as report, null::text as fix_check,
				null::json as starts, null::boolean as let_go
			from listed l
			cross join lateral (
				select t.from_kind, t.from_id
				from workflow_tuples t
				where ` + plansPartOf + ` and t.to_id = l.key and t.from_kind in ('` + KindStep + `', '` + KindPlan + `')
				offset 0
			) part
			cross join lateral (
				select n.kind, n.id, n.attributes, n.made_by, n.made_at
				from workflow_nodes n
				where n.kind = part.from_kind and n.id = part.from_id
				offset 0
			) n
			where n.kind = '` + KindPlan + `' or ` + positional + `
			union all
			select l.key, '` + projectPlansAttempt + `', a.id::text, null, null, a.started_at, null,
				a.task_key, accepted.at, (p.attributes->>'` + AttributeGeneration + `')::bigint, r.task_decision,
				case when r.id is not null then json_build_object('launch', r.launch, 'rating', r.rating, 'rating_reason', r.rating_reason) end,
				a.fix_check, held.starts, held.starts is null and ` + taskLetGo + `
			from listed l
			join workflow_task_attempts a on a.issue_key = l.key and ` + native + `
			left join workflow_run_reports r on ` + plansStandingReport + `
			left join lateral (
				select json_agg(json_build_object('number', s.launch, 'session', s.session, 'agent', s.agent_key,
					'retired', s.retired, 'ended_at', ` + LaunchEndedAt("s") + `) order by s.launch) as starts
				from workflow_run_launches s where s.issue_key = a.issue_key and s.run_id = a.id
			) held on true
			left join lateral (
				select min(e.created_at) as at
				from events e
				where r.id is not null and e.issue_key = a.issue_key and e.type = '` + report.Event + `'
					and e.payload->>'receipt' = r.id::text and e.payload->>'run' = a.id::text
			) accepted on true
			left join workflow_nodes p on p.kind = '` + KindPlan + `' and p.id = a.plan_id
		)
		select ` + counts + `,
			l.key, l.title, l.closed_at, n.kind, n.id, n.attributes, n.made_by, n.made_at, n.history,
			coalesce(n.task_key, ''), n.accepted_at, coalesce(n.generation, 0), coalesce(n.decision, ''), n.report,
			coalesce(n.fix_check, ''), n.starts, coalesce(n.let_go, false)
		from (values (1)) as answer (one)
		left join (listed l left join records n on n.issue = l.key) on true
		order by l.closed_at desc, l.key
	`
}

func readPlans(ctx context.Context, q store.Queryer, statement string, arguments ...any) (PlansRead, error) {
	rows, err := q.Query(ctx, statement, arguments...)
	if err != nil {
		return PlansRead{}, err
	}
	defer rows.Close()

	type planHistory struct {
		node       MadePlan
		selections []Plan
	}
	type gathering struct {
		issue           IssuePlan
		nodes, attempts []StepRead
		plans           []planHistory
	}
	var issues []gathering
	var read PlansRead
	for rows.Next() {
		var key, title, kind, id *string
		var closed, made *time.Time
		var attributes, madeBy, selectionTuples []byte
		var attempt planAttempt
		if err := rows.Scan(&read.Total, &read.FinishedTotal, &key, &title, &closed, &kind, &id, &attributes, &madeBy, &made,
			&selectionTuples, &attempt.taskKey, &attempt.accepted, &attempt.generation, &attempt.decision, &attempt.report, &attempt.fixCheck,
			&attempt.starts, &attempt.letGo); err != nil {
			return PlansRead{}, err
		}
		if key == nil {
			continue
		}
		if len(issues) == 0 || issues[len(issues)-1].issue.Issue != *key {
			issue := IssuePlan{Issue: *key, Title: *title}
			if closed != nil {
				issue.ClosedAt = closed.UTC()
			}
			issues = append(issues, gathering{issue: issue})
		}
		last := &issues[len(issues)-1]
		switch {
		case kind == nil:
		case *kind == KindStep:
			step, err := stepFrom(*id, attributes, madeBy, *made)
			if err != nil {
				return PlansRead{}, err
			}
			last.nodes = append(last.nodes, nodeRun(step))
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
			last.attempts = append(last.attempts, attempt.run(*id, *made))
		}
	}
	if err := rows.Err(); err != nil {
		return PlansRead{}, err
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
		slices.SortFunc(gathered.nodes, func(a, b StepRead) int { return compareRuns(a.Step, b.Step) })
		var newest int64
		for _, node := range gathered.nodes {
			if node.Generation > newest {
				newest, issue.Experiment = node.Generation, nil
			}
			if issue.Experiment == nil {
				issue.Experiment = node.Experiment
			}
			if node.failedStep() {
				issue.FailedSteps++
			}
		}
		runs, native := OverNodes(gathered.nodes, gathered.attempts)
		runs = append(runs, native...)
		slices.SortFunc(runs, func(a, b StepRead) int { return compareRuns(a.Step, b.Step) })
		for _, run := range runs {
			issue.addRun(run)
		}
		read.Issues = append(read.Issues, issue)
	}
	return read, nil
}

const projectPlansAttempt = "task_attempt"

func (run StepRead) failedStep() bool { return run.Kind == StepKindStep && run.Result == ResultFailed }

func (issue *IssuePlan) addRun(run StepRead) {
	issue.Attempts++
	if run.failedStep() {
		issue.Failures++
	}
	if run.FixCheck != "" {
		issue.Fixes++
	}
	if run.StartedAt != nil && (issue.StartedAt == nil || run.StartedAt.Before(*issue.StartedAt)) {
		issue.StartedAt = run.StartedAt
	}
	if run.EndedAt != nil && (issue.EndedAt == nil || run.EndedAt.After(*issue.EndedAt)) {
		issue.EndedAt = run.EndedAt
	}
	switch {
	case run.Agent == "":
	case run.SetModel == "" || run.Answers == nil:
		issue.SetModelSteps.Unknown++
	case slices.ContainsFunc(*run.Answers, func(answer StepAnswer) bool { return answer.Model != run.SetModel }):
		issue.SetModelSteps.Off++
	default:
		issue.SetModelSteps.On++
	}
	if run.Kind == StepKindRetro && run.Rating != nil {
		issue.Ratings = append(issue.Ratings, Rating{Rating: run.Rating.Rating, Reason: run.Rating.Reason, StepID: run.ID, EndedAt: run.EndedAt})
	}
}

type planAttempt struct {
	taskKey, fixCheck string
	decision          report.TaskDecision
	accepted          *time.Time
	generation        int64
	letGo             bool
	report            *struct {
		Launch       uint64  `json:"launch"`
		Rating       *int    `json:"rating"`
		RatingReason *string `json:"rating_reason"`
	}
	starts []struct {
		Number  int64      `json:"number"`
		Session string     `json:"session"`
		Agent   string     `json:"agent"`
		Retired bool       `json:"retired"`
		EndedAt *time.Time `json:"ended_at"`
	}
}

func (held planAttempt) run(id string, started time.Time) StepRead {
	attempt := TaskAttempt{ID: id, TaskKey: held.taskKey, StartedAt: &started, FixCheck: held.fixCheck}
	for _, start := range held.starts {
		attempt.Launches = append(attempt.Launches, AttemptLaunch{Number: start.Number, Session: start.Session, Agent: start.Agent,
			Retired: start.Retired, EndedAt: start.EndedAt})
	}
	if held.report != nil {
		attempt.Report = &report.Receipt{Launch: held.report.Launch, Rating: held.report.Rating, RatingReason: held.report.RatingReason}
	}
	stored := storedTaskRun{attempt: attempt, decision: held.decision, accepted: held.accepted, generation: held.generation, letGo: held.letGo}
	return stored.run()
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
				selections[last].Group = plan.Group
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
