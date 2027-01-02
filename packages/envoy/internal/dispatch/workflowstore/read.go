package workflowstore

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pglisten"
)

// IssueSteps answers every run that a step node of the issue holds, each with its attempt, in the
// order the runs happened: by generation, then by start, a run whose start never arrived first, then
// by id. The attempt is the place of a run among the issue's runs of the same task, step and kind in
// that order, from 1, so the retro and the merge, both at step 0, each count from 1. A run that only
// an attempt of a task holds is not among them: IssuesRuns answers the runs of both forms.
func IssueSteps(ctx context.Context, q store.Queryer, issue string) ([]StepRead, error) {
	read, err := readSteps(ctx, q, []string{issue})
	if err != nil {
		return nil, err
	}
	return withAttempts(read[issue]), nil
}

// IssueStepsByWriter answers and numbers the positional records whose writer is visible.
func IssueStepsByWriter(ctx context.Context, q store.Queryer, issue string, visible func(model.Actor) bool) ([]StepRead, error) {
	read, err := readSteps(ctx, q, []string{issue})
	if err != nil {
		return nil, err
	}
	return withAttempts(slices.DeleteFunc(read[issue], func(step Step) bool {
		return !visible(step.MadeBy)
	})), nil
}

// IssuesStepReads answers, by issue, each issue of keys as IssueSteps answers one, an issue Legion
// never ran with an empty list. It reads every issue's runs in one statement: the `part_of` tuples
// into those issues through workflow_tuples_inbound, whose predicate the literal to_kind implies,
// each joined to its node row, so it costs their own runs and nothing else.
func IssuesStepReads(ctx context.Context, q store.Queryer, keys []string) (map[string][]StepRead, error) {
	runs, err := readSteps(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	reads := make(map[string][]StepRead, len(keys))
	for _, issue := range keys {
		reads[issue] = withAttempts(runs[issue])
	}
	return reads, nil
}

type runPlace struct {
	task, kind string
	step       int
}

func (step Step) runPlace() runPlace { return runPlace{step.Task, step.Kind, step.Place} }

func withAttempts(steps []Step) []StepRead {
	reads := make([]StepRead, 0, len(steps))
	for _, step := range steps {
		reads = append(reads, nodeRun(step))
	}
	return numberRuns(reads)
}

func numberRuns(runs []StepRead) []StepRead {
	attempts := map[runPlace]int{}
	for i := range runs {
		run := &runs[i]
		key := run.runPlace()
		attempts[key]++
		run.Attempt = attempts[key]
	}
	return runs
}

// AttemptSeen answers the attempt of the run id for a reader who sees the runs whose maker visible admits: its place among those of
// steps, the runs of one issue in the order they happened. It counts the run itself whoever made it, and answers 1 for a run that
// steps does not hold.
func AttemptSeen(steps []StepRead, id string, visible func(model.Actor) bool) int {
	attempt := 1
	index := slices.IndexFunc(steps, func(step StepRead) bool { return step.ID == id })
	for _, step := range steps[:max(index, 0)] {
		if step.runPlace() == steps[index].runPlace() && visible(step.MadeBy) {
			attempt++
		}
	}
	return attempt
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
// historical prefix preserves the attempt numbers of IssueSteps.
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

// IssueNewestStepReads answers the limit visible historical runs of issue that started last, in the
// order they happened, each with the attempt that every visible run of the issue gives it. A run
// whose record has no start started when its visible attempt did, and began gives that time by the id
// of the run. The statement numbers the attempts over every run, so that no more than limit runs leave
// the database. A nil visibleProjects sees every writer.
func IssueNewestStepReads(ctx context.Context, q store.Queryer, issue string, limit int, visibleProjects []string) (reads []StepRead, began map[string]time.Time, err error) {
	rows, err := q.Query(ctx, `
		with visible as (
			select o.task, o.generation, o.started, o.id
			from workflow_step_order o join issues i on i.key = o.issue
			where o.issue = $1 and ($2::text[] is null or `+listedStepWriterVisible("$2")+`)
		), numbered as materialized (
			select v.id, v.started,
				row_number() over (partition by v.task, n.attributes->>'kind', n.attributes->>'step'
					order by v.generation, v.started, v.id) as attempt
			from visible v
			cross join lateral (
				select attributes from workflow_nodes where kind = '`+KindStep+`' and id = v.id collate "default" limit 1
			) n
		)
		select r.id, n.attributes, n.made_by, n.made_at, r.attempt, r.began
		from (
			select v.id, v.attempt, k.began from numbered v left join lateral (
				select k.started_at as began, to_char(k.started_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SSUS000') as started
				from workflow_task_attempts k join issues i on i.key = k.issue_key
				where v.started = '' and k.issue_key = $1 and k.id = `+store.CastableUUID("v.id")+`
					and `+listedNativeStepVisible+` and `+listedNativeStepRan+`
				limit 1
			) k on true
			order by coalesce(k.started, v.started) desc, v.id desc limit $3
		) r
		cross join lateral (
			select attributes, made_by, made_at from workflow_nodes where kind = '`+KindStep+`' and id = r.id collate "default" limit 1
		) n`, issue, visibleProjects, limit)
	if err != nil {
		return nil, nil, fmt.Errorf("read the newest steps of %s: %w", issue, err)
	}
	defer rows.Close()
	began = map[string]time.Time{}
	for rows.Next() {
		var id string
		var attributes, madeBy pgtype.DriverBytes
		var madeAt pgtype.Timestamptz
		var attempt int
		var start *time.Time
		if err := rows.Scan(&id, &attributes, &madeBy, &madeAt, &attempt, &start); err != nil {
			return nil, nil, fmt.Errorf("read the newest steps of %s: %w", issue, err)
		}
		step, err := stepFrom(id, attributes, madeBy, madeAt.Time)
		if err != nil {
			return nil, nil, err
		}
		reads = append(reads, StepRead{Step: step, Attempt: attempt})
		if start != nil {
			began[id] = *start
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the newest steps of %s: %w", issue, err)
	}
	slices.SortFunc(reads, func(a, b StepRead) int { return compareRuns(a.Step, b.Step) })
	return reads, began, nil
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
		SetModel: step.SetModel, Profile: textOrNull(step.Profile), Attempt: step.Attempt, PlanDocument: step.Document,
		StartedAt: step.StartedAt, EndedAt: step.EndedAt, Result: step.Result, ReturnedTo: step.ReturnedTo,
		Report: textOrNull(step.Report), StartCommit: textOrNull(step.StartCommit),
		EndCommit: textOrNull(step.EndCommit), FixCheck: textOrNull(step.FixCheck),
	}
	if step.Generation != 0 {
		generation := step.Generation
		record.Generation = &generation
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

// StepWrittenSince is a predicate of a statement over issueKey, the SQL of an issue's key: that a
// step node of the issue was written at or after since, the SQL of a timestamptz. Each write of a
// run appends its facts as `value` tuples of the run's node stamped with the write's moment
// (appendTuples), so a start, an end, a rating, an experiment or a commit counts from when it was
// written, whatever time it states. It reads the `part_of` tuples into the issue as
// IssuesStepReads does. A node's write appends no event of the issue (the step.recorded its route appends is a row
// no issue owns), so it moves no issues.updated_at, and a read of the issues changed since a time
// asks this beside that column. A run that an attempt of a task holds needs no such question: each
// write of it appends an event of the issue, which moves that column. Its `offset 0` keeps Postgres
// from reading the steps of every issue first, as in ProjectPlans.
func StepWrittenSince(issueKey, since string) string {
	return `exists (select 1 from workflow_tuples t
			join workflow_tuples v on v.from_kind = t.from_kind and v.from_id = t.from_id
				and v.to_kind = '` + KindValue + `' and v.asserted and v.at >= ` + since + `
			where t.to_kind = '` + KindIssue + `' and t.to_id = ` + issueKey + ` and t.kind = '` + RelationPartOf + `'
				and t.from_kind = '` + KindStep + `' and t.asserted
			offset 0)`
}

const (
	stepColumns = `t.to_id, n.id, n.attributes, n.made_by, n.made_at`
	stepNodes   = `(workflow_tuples t join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id)`
	stepsOfKeys = `t.to_kind = '` + KindIssue + `' and t.to_id = any($1) and t.kind = '` + RelationPartOf + `'
			and t.from_kind = '` + KindStep + `' and t.asserted`
)

func readSteps(ctx context.Context, q store.Queryer, keys []string) (map[string][]Step, error) {
	steps, _, err := scanSteps(ctx, q, `select `+stepColumns+`, false from `+stepNodes+` where `+stepsOfKeys, keys)
	return steps, err
}

func readStepsBesideAttempts(ctx context.Context, q store.Queryer, keys []string) (steps map[string][]Step, attempted bool, err error) {
	return scanSteps(ctx, q, `
		select `+stepColumns+`, held.attempts
		from (select exists (select from workflow_task_attempts where issue_key = any($1)) as attempts) held
		left join `+stepNodes+` on `+stepsOfKeys, keys)
}

func scanSteps(ctx context.Context, q store.Queryer, statement string, keys []string) (steps map[string][]Step, attempted bool, err error) {
	rows, err := q.Query(ctx, statement, keys)
	if err != nil {
		return nil, false, fmt.Errorf("read the steps of %d issues: %w", len(keys), err)
	}
	defer rows.Close()
	steps = map[string][]Step{}
	for rows.Next() {
		var issue, id *string
		var attributes, madeBy []byte
		var madeAt *time.Time
		if err := rows.Scan(&issue, &id, &attributes, &madeBy, &madeAt, &attempted); err != nil {
			return nil, false, fmt.Errorf("read the steps of %d issues: %w", len(keys), err)
		}
		if id == nil {
			continue
		}
		step, err := stepFrom(*id, attributes, madeBy, *madeAt)
		if err != nil {
			return nil, false, err
		}
		steps[*issue] = append(steps[*issue], step)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("read the steps of %d issues: %w", len(keys), err)
	}
	for _, runs := range steps {
		slices.SortFunc(runs, compareRuns)
	}
	return steps, attempted, nil
}

//carry:part issue_plans.go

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

//carry:part issue_plans.go

// IssueRunsRevision answers the revision of one issue's runs: the count of the workflow_tuples rows
// of every run a `part_of` tuple ties to the issue, 0 for an issue Legion never ran. Nothing updates
// a tuple and nothing deletes one, and every write that moves a run appends one or more (putNode),
// so the count rises with each commit of such a write and never falls. The live view of the issue's
// Legion state carries it, and moves on RunsChannel, which the same writes signal.
//
// A run that an attempt of a task holds has no such tuple. Each write that begins, changes or ends
// one appends an event of the issue, so for an issue that has an attempt the revision also counts
// the seq of the newest event of runEventTypes, on which the live view moves too.
//
// It is a count and not the newest seq of those tuples, which would miss a run: two writes of one
// issue's runs hold the issue's owner lock shared (api/issues/steps.go's lockRecordedIssue), so neither
// waits for the other, and seq is a bigserial drawn before the commit, so the write that drew the
// earlier seq can commit after the one that drew the later. A read between the two commits sees
// the later seq, and the newest seq then stays where it was when the other write lands. An event's
// seq has no such gap: its append counts up the issue's own row, and so waits for the one before it.
//
// It reads the `part_of` tuples into the issue through workflow_tuples_inbound, each run's value
// tuples through workflow_tuples_values and its relations through workflow_tuples_current. Each is
// a partial index whose predicate a literal to_kind implies, so the count costs the issue's own
// runs' tuples and, for an issue that has an attempt, the events after the newest one that it
// counts; a read that named no to_kind would read the whole table.
func IssueRunsRevision(ctx context.Context, q store.Queryer, issue string) (int64, error) {
	rows, err := q.Query(ctx, `
		select count(*) + case when exists (
			select from workflow_task_attempts where issue_key = $1
		) then coalesce((
			select seq from events where issue_key = $1 and type = any($2) order by seq desc limit 1
		), 0) else 0 end
		from workflow_tuples part, lateral (
			select 1 from workflow_tuples v
			where v.from_kind = part.from_kind and v.from_id = part.from_id and v.to_kind = '`+KindValue+`'
			union all
			select 1 from workflow_tuples r
			where r.from_kind = part.from_kind and r.from_id = part.from_id and r.to_kind <> '`+KindValue+`') tuples
		where part.to_kind = '`+KindIssue+`' and part.to_id = $1 and part.kind = '`+RelationPartOf+`'
			and part.from_kind = '`+KindStep+`' and part.asserted
	`, issue, runEventTypes)
	if err != nil {
		return 0, fmt.Errorf("read the runs' revision of %s: %w", issue, err)
	}
	revision, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[int64])
	if err != nil {
		return 0, fmt.Errorf("read the runs' revision of %s: %w", issue, err)
	}
	return revision, nil
}

//carry:part project_plans.go

//carry:part issue_plans.go

//carry:part project_plans.go

//carry:part issue_plans.go

// IssuesOfSignals answers the keys of the issues that payloads of RunsChannel stand for. A number is
// the seq of a tuple and stands for the issue that the tuple's node is part of, or for none where no
// such tuple is. A server of an older build sends the issue's key, which stands for itself.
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
		return nil, fmt.Errorf("read the issues of the signalled runs: %w", err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the issues of the signalled runs: %w", err)
	}
	return append(issues, read...), nil
}
