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

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// IssueSteps answers every run of every step of one issue, each with its attempt, in the order
// the runs happened: by generation, then by start, a run whose start never arrived first, then by
// id. The attempt is the place of a run among the issue's runs of the same task, step and kind in
// that order, from 1, so the retro and the merge, both at step 0, each count from 1. An issue
// Legion never ran answers none. It reads the issue's runs as IssuesSteps reads them, and counts
// none of their tuples, which its readers do not read.
func IssueSteps(ctx context.Context, q Queryer, issue string) ([]StepRead, error) {
	runs, err := readSteps(ctx, q, []string{issue}, false)
	if err != nil {
		return nil, err
	}
	steps := make([]StepRead, 0, len(runs[issue].Steps))
	for _, step := range runs[issue].Steps {
		steps = append(steps, StepRead{Step: step})
	}
	type place struct {
		task, kind string
		step       int
	}
	attempts := map[place]int{}
	for index := range steps {
		key := place{steps[index].Task, steps[index].Kind, steps[index].Place}
		attempts[key]++
		steps[index].Attempt = attempts[key]
	}
	return steps, nil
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
// the runs of the steps of the roles a deployment defines, and the Legion facts consumer keeps the
// count (legionfacts' run_tuples).
func IssuesSteps(ctx context.Context, q Queryer, keys []string) (map[string]IssueRuns, error) {
	return readSteps(ctx, q, keys, true)
}

// readSteps reads the runs of each issue of keys as IssuesSteps answers them and, where counted,
// the count of the tuples of each run in the same statement, so the count sees the snapshot the
// runs are read in: a run write that commits while the statement runs is in both or in neither.
// Each row counts its own run's tuples (nodeTuples) and the read adds them up by issue, which is
// RunTuplesOf's count: a term that counted the issue's every run on each row would read the
// issue's run tuples once for each of its runs.
func readSteps(ctx context.Context, q Queryer, keys []string, counted bool) (map[string]IssueRuns, error) {
	count := `0::bigint`
	if counted {
		count = `(select count(*) from (` + nodeTuples("r.kind", "r.id") + `) own)`
	}
	rows, err := q.Query(ctx, `
		select r.issue, r.id, r.attributes, `+count+`
		from (`+StepRunRows("$1")+`) r
	`, keys)
	if err != nil {
		return nil, fmt.Errorf("read the steps of %d issues: %w", len(keys), err)
	}
	defer rows.Close()
	runs := map[string]IssueRuns{}
	for rows.Next() {
		var issue, id string
		var attributes []byte
		var tuples int64
		if err := rows.Scan(&issue, &id, &attributes, &tuples); err != nil {
			return nil, fmt.Errorf("read the steps of %d issues: %w", len(keys), err)
		}
		step, err := stepFrom(id, attributes)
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

// StepRunsFragmentMarker is the SQL comment that StepRunRows carries, so a test's tracer can
// count the statements of a request that read step runs through the fragment.
const StepRunsFragmentMarker = "/* workflowstore:step_runs */"

// StepRunRows is the SQL query that selects the runs of every issue of the SQL expression keys (a
// text array): one row for each run, naming its issue, its node's kind and id, and its
// attributes. It is the one spelling of that read: readSteps reads its rows, and StepRunsJSON
// aggregates them for a statement that carries an issue's runs as one column. It reads the
// `part_of` tuples into those issues through workflow_tuples_inbound, whose predicate the literal
// to_kind implies, and joins each to its node row, so it costs the issues' own runs and nothing
// else.
func StepRunRows(keys string) string {
	return StepRunsFragmentMarker + `
		select t.to_id as issue, n.kind, n.id, n.attributes
		from workflow_tuples t
		join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
		where t.to_kind = '` + KindIssue + `' and t.to_id = any(` + keys + `) and t.kind = '` + RelationPartOf + `'
			and t.from_kind = '` + KindStep + `' and t.asserted`
}

// StepRunsJSON is the SQL expression, a scalar subquery, whose value is the runs of every issue
// of the SQL expression keys (a text array) as one JSON array, `[]` for none: an object
// {issue, id, attributes} for each row of StepRunRows. A statement that already reads an issue
// selects it as one more column, and RunsFromJSON decodes it, so the answer reads the step records
// inside a statement it sends anyway.
func StepRunsJSON(keys string) string {
	return `(select coalesce(json_agg(json_build_object('issue', r.issue, 'id', r.id, 'attributes', r.attributes)), '[]'::json)
		from (` + StepRunRows(keys) + `) r)`
}

// RunsFromJSON decodes the column StepRunsJSON selects into the runs of each issue, in the order
// the runs happened (compareRuns), as IssuesStepRuns answers them. Tuples is left 0: the column
// counts none.
func RunsFromJSON(raw []byte) (map[string]IssueRuns, error) {
	var rows []struct {
		Issue      string          `json:"issue"`
		ID         string          `json:"id"`
		Attributes json.RawMessage `json:"attributes"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, fmt.Errorf("decode the step runs of an issue: %w", err)
	}
	runs := map[string]IssueRuns{}
	for _, row := range rows {
		step, err := stepFrom(row.ID, row.Attributes)
		if err != nil {
			return nil, err
		}
		held := runs[row.Issue]
		held.Steps = append(held.Steps, step)
		runs[row.Issue] = held
	}
	for _, held := range runs {
		slices.SortFunc(held.Steps, compareRuns)
	}
	return runs, nil
}

// IssuesStepRuns is IssuesSteps without the count of the tuples of each issue's runs, for a reader
// that binds an agent session's write to the run it was made in and needs none of them. It reads
// through the same fragment (StepRunRows).
func IssuesStepRuns(ctx context.Context, q Queryer, keys []string) (map[string]IssueRuns, error) {
	return readSteps(ctx, q, keys, false)
}

// NewestPlan answers the plan of one issue's newest run: the plan node of the issue of the highest
// generation, as ProjectPlans picks it (MadePlan.newerThan), nil where the issue has none. It reads
// the `part_of` tuples into the issue as IssuesSteps does, so it costs the issue's own plans alone.
func NewestPlan(ctx context.Context, q Queryer, issue string) (*Plan, error) {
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
func PlanOfIssue(ctx context.Context, q Queryer, issue, id string) (Plan, bool, error) {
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
func IssueRunsRevision(ctx context.Context, q Queryer, issue string) (int64, error) {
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
// of its newest generation, nil where it has none), the rating of each retro in the order the
// retros ran, the earliest start and the latest end its runs hold (nil where none holds one), its
// count of runs of kind step that failed, its count of fixes, the runs that name a fix_check, which
// only a run of kind step does, and the experiment and the variant the runs of its newest
// generation name (nil where none of them names one). It also carries the counts of its runs that
// name an agent against their set model (SetModelSteps). A finished issue Legion never ran is
// listed with none of these. Beside the issues it counts every one the window and PlannedOrRated
// keep, and every finished issue of the window.
//
// It is one statement for the whole project, whatever the number of issues, and the statement
// keeps and bounds the issues itself, so it answers the rows of the issues it lists and no others:
// the project's finished issues, those of them with a plan node or a run whose rating is not 0 when
// PlannedOrRated asks (stepFrom's reading of a rating), the newest Limit of those, each left-joined
// through the `part_of` tuples into it (workflow_tuples_inbound, whose predicate the literal
// to_kind implies) to the node rows of its runs and plans. Its one row of counts stands alone when
// it lists no issue.
func ProjectPlans(ctx context.Context, q Queryer, project string, window Window, filter PlansFilter) (PlansRead, error) {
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
						or (t.from_kind = '`+KindStep+`' and (n.attributes->>'`+AttributeRating+`')::int <> 0))
			)
		), listed as (
			select k.key, k.title, k.closed_at
			from kept k
			order by k.closed_at desc, k.key
			limit $5::int
		)
		select (select count(*) from kept), (select count(*) from finished),
			l.key, l.title, l.closed_at, n.kind, n.id, n.attributes, n.made_at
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

	// gathering is one finished issue as its rows build it: its answer, its runs and its newest
	// plan with the moment that plan's node was made, the two folded into the answer once every row
	// is read.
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
		var attributes []byte
		if err := rows.Scan(&read.Total, &read.FinishedTotal, &key, &title, &closed, &kind, &id, &attributes, &made); err != nil {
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
			step, err := stepFrom(*id, attributes)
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
			if step.StartedAt != nil && (issue.StartedAt == nil || step.StartedAt.Before(*issue.StartedAt)) {
				issue.StartedAt = step.StartedAt
			}
			if step.EndedAt != nil && (issue.EndedAt == nil || step.EndedAt.After(*issue.EndedAt)) {
				issue.EndedAt = step.EndedAt
			}
			if step.Kind == StepKindStep && step.Result == ResultFailed {
				issue.FailedSteps++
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
// whole run by the newest. An issue Legion never ran answers none. It reads the `part_of` tuples
// into those issues (workflow_tuples_inbound, whose predicate the literal to_kind implies), joins
// each to its node row and the node's own tasks tuples, so it costs their plans alone. The count
// is a term of the same statement, so it sees the snapshot the versions are read in: a plan write
// that commits while the statement runs is in both or in neither.
func IssuesPlans(ctx context.Context, q Queryer, keys []string) (map[string]IssuePlans, error) {
	rows, err := q.Query(ctx, `
		select t.to_id, n.id,
			n.attributes || coalesce(jsonb_build_object('`+AttributeTasks+`', v.to_id::jsonb), '{}'::jsonb)
				|| coalesce(jsonb_build_object('`+AttributeVersion+`', w.to_id::bigint), '{}'::jsonb),
			coalesce(v.at, n.made_at), `+PlanTuplesOf("t.to_id")+`
		from workflow_tuples t join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
		left join workflow_tuples v on v.from_kind = n.kind and v.from_id = n.id and v.kind = '`+AttributeTasks+`'
			and v.to_kind = '`+KindValue+`' and v.asserted
		left join workflow_tuples w on w.from_kind = n.kind and w.from_id = n.id and w.kind = '`+AttributeVersion+`'
			and w.to_kind = '`+KindValue+`' and w.asserted and w.at = v.at
		where t.to_kind = '`+KindIssue+`' and t.to_id = any($1) and t.kind = '`+RelationPartOf+`'
			and t.from_kind = '`+KindPlan+`' and t.asserted
	`, keys)
	if err != nil {
		return nil, fmt.Errorf("read the plans of %d issues: %w", len(keys), err)
	}
	defer rows.Close()
	plans := map[string]IssuePlans{}
	for rows.Next() {
		var issue, id string
		var attributes []byte
		var made time.Time
		var tuples int64
		if err := rows.Scan(&issue, &id, &attributes, &made, &tuples); err != nil {
			return nil, fmt.Errorf("read the plans of %d issues: %w", len(keys), err)
		}
		plan, err := planFrom(id, attributes)
		if err != nil {
			return nil, err
		}
		held := plans[issue]
		held.Versions = append(held.Versions, MadePlan{Plan: plan, Made: made.UTC()})
		held.Tuples = tuples
		plans[issue] = held
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the plans of %d issues: %w", len(keys), err)
	}
	for _, held := range plans {
		slices.SortFunc(held.Versions, MadePlan.compare)
	}
	return plans, nil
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
