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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// IssuesStepReads answers, by issue, each issue of keys as IssueSteps answers one, an issue Legion
// never ran with an empty list. It reads every issue's runs in one statement, as IssuesSteps reads
// them, and counts none of their tuples, which its readers do not read.
func IssuesStepReads(ctx context.Context, q store.Queryer, keys []string) (map[string][]StepRead, error) {
	runs, err := readSteps(ctx, q, keys, false)
	if err != nil {
		return nil, err
	}
	type place struct {
		task, kind string
		step       int
	}
	reads := make(map[string][]StepRead, len(keys))
	for _, issue := range keys {
		steps := make([]StepRead, 0, len(runs[issue].Steps))
		attempts := map[place]int{}
		for _, step := range runs[issue].Steps {
			key := place{step.Task, step.Kind, step.Place}
			attempts[key]++
			steps = append(steps, StepRead{Step: step, Attempt: attempts[key]})
		}
		reads[issue] = steps
	}
	return reads, nil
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

// NewestPlan answers the plan of one issue's newest run: the plan node of the issue of the highest
// generation, as ProjectPlans picks it (MadePlan.newerThan), nil where the issue has none. It reads
// the `part_of` tuples into the issue as IssuesSteps does, so it costs the issue's own plans alone.
func NewestPlan(ctx context.Context, q store.Queryer, issue string) (*Plan, error) {
	rows, err := q.Query(ctx, `
		select n.id, n.attributes, n.made_at
		from workflow_tuples t
		join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
		where t.to_kind = '`+KindIssue+`' and t.to_id = $1 and t.kind = '`+RelationPartOf+`'
			and t.from_kind = '`+KindPlan+`' and t.asserted
	`, issue)
	if err != nil {
		return nil, fmt.Errorf("read the plan of %s: %w", issue, err)
	}
	defer rows.Close()
	var newest *MadePlan
	for rows.Next() {
		var id string
		var attributes []byte
		var made time.Time
		if err := rows.Scan(&id, &attributes, &made); err != nil {
			return nil, fmt.Errorf("read the plan of %s: %w", issue, err)
		}
		plan, err := planFrom(id, attributes)
		if err != nil {
			return nil, err
		}
		if candidate := (MadePlan{Plan: plan, Made: made}); candidate.newerThan(newest) {
			newest = &candidate
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the plan of %s: %w", issue, err)
	}
	if newest == nil {
		return nil, nil
	}
	return &newest.Plan, nil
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
// of its newest generation, nil where it has none), every recorded selection, the rating of each
// retro in the order the retros ran, the earliest start and the latest end its runs hold (nil where
// none holds one), its counts of distinct attempts, authored failures (falling back to a legacy
// failed step when no report gives a verdict), failed legacy steps, and runs that name a fix_check.
// It also carries the experiment, variant and set-model counts from the legacy step records.
// Beside the issues it counts every one the window and PlannedOrRated keep and every finished
// issue of the window.
//
// The statement chooses the page before it reads its plans, runs, launches and standing reports.
// Only the eligibility probes for PlannedOrRated also visit finished issues outside the page.
// Its one row of counts stands alone when it lists no issue.
func ProjectPlans(ctx context.Context, q store.Queryer, project string, window Window, filter PlansFilter) (PlansRead, error) {
	// A null limit, which a Limit of 0 sends, keeps every issue.
	var limit *int
	if filter.Limit > 0 {
		limit = &filter.Limit
	}
	partOf := `t.to_kind = '` + KindIssue + `' and t.kind = '` + RelationPartOf + `' and t.asserted`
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
						or (t.from_kind = '`+KindStep+`' and n.attributes->>'`+AttributeKind+`' = '`+StepKindRetro+`'
							and (n.attributes->>'`+AttributeRating+`')::int <> 0))
			) or exists (
				select 1 from workflow_task_attempts a
				join workflow_run_reports r on r.issue_key = a.issue_key and r.run_id = a.id
				where a.issue_key = f.key and a.task->>'role' = 'retro'
					and r.state in ('accepted', 'applied') and r.rating is not null
			)
		), listed as (
			select k.key, k.title, k.closed_at
			from kept k
			order by k.closed_at desc, k.key
			limit $5::int offset $6::bigint
		), standing as (
			select r.issue_key, r.run_id, r.id::text as receipt, r.launch, r.rating, r.rating_reason,
				nullif(r.verdict, '') = 'fail' as failed, h.created_at as handoff_at
			from listed l join workflow_run_reports r on r.issue_key = l.key
			left join handoffs h on h.id = r.handoff_id
			where r.state in ('accepted', 'applied')
		), report_times as (
			select s.issue_key, s.receipt, min(e.created_at) as ended_at
			from standing s join events e on e.issue_key = s.issue_key and e.type = $7
				and e.payload->>'receipt' = s.receipt and e.payload->>'run' = s.run_id::text
			where s.handoff_at is null
			group by s.issue_key, s.receipt
		), receipts as (
			select s.issue_key, s.run_id, s.failed, s.launch, s.rating, s.rating_reason,
				coalesce(s.handoff_at, t.ended_at) as ended_at
			from standing s left join report_times t using (issue_key, receipt)
		), records as (
			select l.key, n.kind, n.id, n.attributes, n.made_by, n.made_at,
				r.ended_at, r.failed, false as fix, null::int as rating, null::text as rating_reason,
				null::timestamptz as rating_ended_at, 0::bigint as rating_generation,
				case when n.kind = '`+KindPlan+`' then (
					select json_agg(json_build_object('kind', v.kind, 'value', v.to_id) order by v.seq)
					from workflow_tuples v
					where v.from_kind = n.kind and v.from_id = n.id and v.to_kind = '`+KindValue+`' and v.asserted
						and v.kind in ('`+AttributeSource+`', '`+AttributeArtifactID+`', '`+AttributeVersion+`',
							'`+AttributePlanGroup+`', '`+AttributeProductionCheckRole+`', '`+attributePlanTextEditReceipt+`', '`+AttributeTasks+`')
				) end as plan_history
			from listed l
			join workflow_tuples t on `+partOf+` and t.to_id = l.key
				and t.from_kind in ('`+KindStep+`', '`+KindPlan+`')
			join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
			left join receipts r on r.issue_key = l.key and r.run_id::text = n.id and n.kind = '`+KindStep+`'
			union all
			select a.issue_key, 'task_attempt', a.id::text, null, null, a.started_at,
				greatest(ends.latest, coalesce(ends.report_launch, r.ended_at)),
				r.failed, coalesce(a.fix_check <> '', false),
				case when a.task->>'role' = 'retro' then r.rating end, r.rating_reason,
				coalesce(ends.report_launch, r.ended_at), coalesce((p.attributes->>'`+AttributeGeneration+`')::bigint, 0), null
			from listed l join workflow_task_attempts a on a.issue_key = l.key
			left join receipts r on r.issue_key = a.issue_key and r.run_id = a.id
			left join workflow_nodes p on p.kind = '`+KindPlan+`' and p.id = a.plan_id
				and a.task->>'role' = 'retro' and r.rating is not null
			cross join lateral (
				select max(launch.ended_at) as latest,
					max(launch.ended_at) filter (where launch.launch = r.launch) as report_launch
				from workflow_run_launches launch
				where launch.issue_key = a.issue_key and launch.run_id = a.id
			) ends
		)
		select (select count(*) from kept), (select count(*) from finished),
			l.key, l.title, l.closed_at, n.kind, n.id, n.attributes, n.made_by, n.made_at,
			n.ended_at, n.failed, n.fix, n.rating, n.rating_reason, n.rating_ended_at,
			coalesce(n.rating_generation, 0), n.plan_history
		from (values (1)) as answer (one)
		left join (listed l left join records n on n.key = l.key) on true
		order by l.closed_at desc, l.key
	`, project, store.MicrosecondCeiling(window.Since), store.MicrosecondCeiling(window.Until), filter.PlannedOrRated, limit, filter.Offset, report.Event)
	if err != nil {
		return PlansRead{}, fmt.Errorf("read the plans of %s: %w", project, err)
	}
	defer rows.Close()

	type planHistory struct {
		node       MadePlan
		selections []Plan
	}
	type reportedStep struct {
		Step
		reportedAt   *time.Time
		reportFailed *bool
	}
	type ratedRun struct {
		run    Step
		rating Rating
	}
	type gathering struct {
		issue    IssuePlan
		steps    []reportedStep
		plans    []planHistory
		attempts map[string]projectPlanRun
		ratings  map[string]ratedRun
	}
	var issues []gathering
	var read PlansRead
	for rows.Next() {
		var key, title, kind, id *string
		var closed, made, ended, ratingEnded *time.Time
		var attributes, madeBy, selectionTuples []byte
		var failed, fix *bool
		var rating *int
		var reason *string
		var ratingGeneration int64
		if err := rows.Scan(&read.Total, &read.FinishedTotal, &key, &title, &closed, &kind, &id,
			&attributes, &madeBy, &made, &ended, &failed, &fix, &rating, &reason, &ratingEnded,
			&ratingGeneration, &selectionTuples); err != nil {
			return PlansRead{}, fmt.Errorf("read the plans of %s: %w", project, err)
		}
		if key == nil {
			continue
		}
		if len(issues) == 0 || issues[len(issues)-1].issue.Issue != *key {
			issues = append(issues, gathering{
				issue:    IssuePlan{Issue: *key, Title: *title, ClosedAt: closed.UTC()},
				attempts: make(map[string]projectPlanRun),
				ratings:  make(map[string]ratedRun),
			})
		}
		last := &issues[len(issues)-1]
		switch {
		case kind == nil:
		case *kind == KindStep:
			step, err := stepFrom(*id, attributes, madeBy, *made)
			if err != nil {
				return PlansRead{}, err
			}
			last.steps = append(last.steps, reportedStep{Step: step, reportedAt: ended, reportFailed: failed})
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
		case *kind == "task_attempt":
			last.attempts[*id] = projectPlanRun{start: made, end: ended, failed: failed != nil && *failed, fix: *fix}
			if rating != nil && reason != nil {
				last.ratings[*id] = ratedRun{
					run:    Step{ID: *id, Generation: ratingGeneration, StartedAt: made},
					rating: Rating{Rating: *rating, Reason: *reason, StepID: *id, EndedAt: ratingEnded},
				}
			}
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
		slices.SortFunc(gathered.steps, func(a, b reportedStep) int { return compareRuns(a.Step, b.Step) })
		// The runs come in the order of their generation, so a run of a newer generation than the
		// one read so far drops the variant an older generation named.
		var newest int64
		for _, step := range gathered.steps {
			if step.Generation > newest {
				newest, issue.Experiment = step.Generation, nil
			}
			if issue.Experiment == nil {
				issue.Experiment = step.Experiment
			}
			run := projectPlanRun{start: step.StartedAt, end: step.EndedAt, fix: step.FixCheck != ""}
			if step.Kind == StepKindStep && step.Result == ResultFailed {
				issue.FailedSteps++
				run.failed = true
			}
			if step.reportFailed != nil {
				run.failed = step.Kind == StepKindStep && *step.reportFailed
			}
			if attempt, overlaps := gathered.attempts[step.ID]; overlaps {
				gathered.attempts[step.ID] = attempt.also(run)
			} else {
				run.end = cmp.Or(run.end, step.reportedAt)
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
			if _, authored := gathered.ratings[step.ID]; !authored && step.Kind == StepKindRetro && step.Rating != nil {
				gathered.ratings[step.ID] = ratedRun{
					run:    step.Step,
					rating: Rating{Rating: step.Rating.Rating, Reason: step.Rating.Reason, StepID: step.ID, EndedAt: step.EndedAt},
				}
			}
		}
		ratings := make([]ratedRun, 0, len(gathered.ratings))
		for _, rating := range gathered.ratings {
			ratings = append(ratings, rating)
		}
		slices.SortFunc(ratings, func(a, b ratedRun) int { return compareRuns(a.run, b.run) })
		for _, rating := range ratings {
			issue.Ratings = append(issue.Ratings, rating.rating)
		}
		for _, attempt := range gathered.attempts {
			issue.addRun(attempt)
		}
		read.Issues = append(read.Issues, issue)
	}
	return read, nil
}

type projectPlanRun struct {
	start, end  *time.Time
	failed, fix bool
}

func (run projectPlanRun) also(other projectPlanRun) projectPlanRun {
	if other.start != nil && (run.start == nil || other.start.Before(*run.start)) {
		run.start = other.start
	}
	if other.end != nil && (run.end == nil || other.end.After(*run.end)) {
		run.end = other.end
	}
	run.failed = run.failed || other.failed
	run.fix = run.fix || other.fix
	return run
}

func (issue *IssuePlan) addRun(run projectPlanRun) {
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
	var textEdit planTextEditReceipt
	for _, tuple := range tuples {
		switch tuple.Kind {
		case AttributeSource:
			plan.Source = tuple.Value
		case AttributePlanGroup:
			plan.Group = tuple.Value
		case AttributeProductionCheckRole:
			plan.ProductionCheckRole = tuple.Value
		case attributePlanTextEditReceipt:
			if err := json.Unmarshal([]byte(tuple.Value), &textEdit); err != nil {
				return nil, fmt.Errorf("decode the text edit receipt of plan %s: %w", plan.ID, err)
			}
		case AttributeArtifactID:
			artifact = tuple.Value
		case AttributeVersion:
			if len(selections) > 0 {
				last := &selections[len(selections)-1]
				last.Group, last.ProductionCheckRole = plan.Group, plan.ProductionCheckRole
			}
			number, err := strconv.Atoi(tuple.Value)
			if err != nil {
				return nil, fmt.Errorf("decode the version of plan %s: %w", plan.ID, err)
			}
			version = number
		case AttributeTasks:
			var tasks []storedPlanTask
			if err := json.Unmarshal([]byte(tuple.Value), &tasks); err != nil {
				return nil, fmt.Errorf("decode the tasks of plan %s: %w", plan.ID, err)
			}
			plan.Tasks = restorePlanTasks(tasks)
			plan.Document, plan.TextEditBaseVersion = nil, nil
			if version > 0 && artifact != "" {
				plan.Document = &PlanDocument{ArtifactID: artifact, Version: version}
			}
			if textEdit.Version == version && textEdit.BaseVersion > 0 {
				plan.TextEditBaseVersion = new(textEdit.BaseVersion)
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
type IssuePlans struct {
	Versions []MadePlan
	Tuples   int64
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
			// The row's own tasks and document version are its newest write's; a version takes
			// them from its tuples alone (pairedVersions).
			plan.Tasks = nil
			if plan.Document != nil {
				plan.Document.Version = 0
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
		plans[node.issue] = held
	}
	for issue, held := range plans {
		held.Tuples = counts[issue]
		slices.SortFunc(held.Versions, MadePlan.compare)
		plans[issue] = held
	}
	return plans, nil
}

// planNode is one plan node of an issue as IssuesPlans' rows build it, under one `part_of` tuple
// into the issue: its plan as its row holds it, less its tasks and its document version, the
// moment its row was made, and its asserted `tasks` and `version` tuples.
type planNode struct {
	issue    string
	plan     Plan
	made     time.Time
	tasks    []tasksTuple
	versions []versionTuple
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
	if len(node.tasks) == 0 {
		return append(versions, MadePlan{Plan: node.plan, Made: node.made.UTC()})
	}
	byMoment := func(tuple versionTuple, at time.Time) int { return tuple.at.Compare(at) }
	slices.SortFunc(node.versions, func(left, right versionTuple) int { return left.at.Compare(right.at) })
	for _, tasks := range node.tasks {
		plan := node.plan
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
