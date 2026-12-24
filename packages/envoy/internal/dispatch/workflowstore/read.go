package workflowstore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func IssueSteps(ctx context.Context, q store.Queryer, issue string) ([]StepRead, error) {
	reads, err := IssuesStepReads(ctx, q, []string{issue})
	if err != nil {
		return nil, err
	}
	return reads[issue], nil
}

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

type IssueRuns struct {
	Steps  []Step
	Tuples int64
}

func IssuesSteps(ctx context.Context, q store.Queryer, keys []string) (map[string]IssueRuns, error) {
	return readSteps(ctx, q, keys, true)
}

func StepWrittenSince(issueKey, since string) string {
	return `exists (select 1 from workflow_tuples t
			join workflow_tuples v on v.from_kind = t.from_kind and v.from_id = t.from_id
				and v.to_kind = '` + KindValue + `' and v.asserted and v.at >= ` + since + `
			where t.to_kind = '` + KindIssue + `' and t.to_id = ` + issueKey + ` and t.kind = '` + RelationPartOf + `'
				and t.from_kind = '` + KindStep + `' and t.asserted)`
}

func readSteps(ctx context.Context, q store.Queryer, keys []string, counted bool) (map[string]IssueRuns, error) {
	lastColumn := `n.made_at`
	if counted {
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

func ProjectPlans(ctx context.Context, q store.Queryer, project string, window Window, filter PlansFilter) (PlansRead, error) {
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
						or (t.from_kind = '`+KindStep+`' and (n.attributes->>'`+AttributeRating+`')::int <> 0))
			)
		), listed as (
			select k.key, k.title, k.closed_at
			from kept k
			order by k.closed_at desc, k.key
			limit $5::int
		)
		select (select count(*) from kept), (select count(*) from finished),
			l.key, l.title, l.closed_at, n.kind, n.id, n.attributes, n.made_by, n.made_at
		from (values (1)) as answer (one)
		left join (listed l
			left join (workflow_tuples t join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id)
				on `+partOf+` and t.to_id = l.key and t.from_kind in ('`+KindStep+`', '`+KindPlan+`'))
			on true
		order by l.closed_at desc, l.key
	`, project, store.MicrosecondCeiling(window.Since), store.MicrosecondCeiling(window.Until), filter.PlannedOrRated, limit)
	if err != nil {
		return PlansRead{}, fmt.Errorf("read the plans of %s: %w", project, err)
	}
	defer rows.Close()

	type gathering struct {
		issue IssuePlan
		runs  []Step
		plan  *MadePlan
	}
	var issues []gathering
	var read PlansRead
	for rows.Next() {
		var key, title, kind, id *string
		var closed, made *time.Time
		var attributes, madeBy []byte
		if err := rows.Scan(&read.Total, &read.FinishedTotal, &key, &title, &closed, &kind, &id, &attributes, &madeBy, &made); err != nil {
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
			if candidate := (MadePlan{Plan: plan, Made: *made}); candidate.newerThan(last.plan) {
				last.plan = &candidate
			}
		}
	}
	if err := rows.Err(); err != nil {
		return PlansRead{}, fmt.Errorf("read the plans of %s: %w", project, err)
	}

	read.Issues = make([]IssuePlan, 0, len(issues))
	for _, gathered := range issues {
		issue := gathered.issue
		if gathered.plan != nil {
			issue.Plan = &gathered.plan.Plan
		}
		slices.SortFunc(gathered.runs, compareRuns)
		var newest int64
		for _, step := range gathered.runs {
			if step.Generation > newest {
				newest, issue.Experiment = step.Generation, nil
			}
			if issue.Experiment == nil {
				issue.Experiment = step.Experiment
			}
			if step.StartedAt != nil && (issue.StartedAt == nil || step.StartedAt.Before(*issue.StartedAt)) {
				issue.StartedAt = step.StartedAt
			}
			if step.EndedAt != nil && (issue.EndedAt == nil || step.EndedAt.After(*issue.EndedAt)) {
				issue.EndedAt = step.EndedAt
			}
			if step.Kind == StepKindStep && step.Result == ResultFailed {
				issue.FailedSteps++
			}
			switch {
			case step.Agent == "":
			case step.SetModel == "" || step.Answers == nil:
				issue.SetModelSteps.Unknown++
			case slices.ContainsFunc(*step.Answers, func(answer StepAnswer) bool { return answer.Model != step.SetModel }):
				issue.SetModelSteps.Off++
			default:
				issue.SetModelSteps.On++
			}
			if step.FixCheck != "" {
				issue.Fixes++
			}
			if step.Rating != nil {
				issue.Ratings = append(issue.Ratings, Rating{Rating: step.Rating.Rating, Reason: step.Rating.Reason, StepID: step.ID, EndedAt: step.EndedAt})
			}
		}
		read.Issues = append(read.Issues, issue)
	}
	return read, nil
}

type MadePlan struct {
	Plan Plan
	Made time.Time
}

func (candidate MadePlan) newerThan(held *MadePlan) bool {
	return held == nil || candidate.compare(*held) > 0
}

func (candidate MadePlan) compare(other MadePlan) int {
	return cmp.Or(cmp.Compare(candidate.Plan.Generation, other.Plan.Generation), candidate.Made.Compare(other.Made),
		cmp.Compare(candidate.Plan.ID, other.Plan.ID))
}

type IssuePlans struct {
	Versions []MadePlan
	Tuples   int64
}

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

type planNode struct {
	issue    string
	plan     Plan
	made     time.Time
	tasks    []tasksTuple
	versions []versionTuple
}

type tasksTuple struct {
	tasks []PlanTask
	at    time.Time
}

type versionTuple struct {
	version int
	at      time.Time
}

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

func PlanTuplesOf(issue string) string {
	return issueTuplesOf(KindPlan, issue)
}

func RunTuplesOf(issue string) string {
	return issueTuplesOf(KindStep, issue)
}

func issueTuplesOf(nodeKind, issue string) string {
	return `(select count(*)
		from workflow_tuples part, lateral (` + nodeTuples("part.from_kind", "part.from_id") + `) tuples
		where part.to_kind = '` + KindIssue + `' and part.to_id = ` + issue + ` and part.kind = '` + RelationPartOf + `'
			and part.from_kind = '` + nodeKind + `' and part.asserted)`
}

func nodeTuples(kind, id string) string {
	return `select 1 from workflow_tuples v
			where v.from_kind = ` + kind + ` and v.from_id = ` + id + ` and v.to_kind = '` + KindValue + `'
			union all
			select 1 from workflow_tuples r
			where r.from_kind = ` + kind + ` and r.from_id = ` + id + ` and r.to_kind <> '` + KindValue + `'`
}
