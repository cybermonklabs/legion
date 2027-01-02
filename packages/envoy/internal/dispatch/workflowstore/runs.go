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

// RunStart is a start of a run that a session took up, with the type that its role had then, the pull
// request that it worked on, and its end where one is recorded. Two starts of one run can differ in
// each.
type RunStart struct {
	Session, Type string
	PullRequest   *StepPullRequest
	EndedAt       *time.Time
}

// StartsAt answers the starts of the run under which session can have recorded something at the time
// at, in their order. Not every start has a record of the time at which it began, two writes retire a
// start without an end, and a session can still record after its start ended. So a start is ruled out
// only where a later one of the session had ended by then, or an earlier one ended after. Ends that
// contradict the order of the starts rule out none.
func (run StepRead) StartsAt(session string, at time.Time) []RunStart {
	if session == "" {
		return nil
	}
	var starts []RunStart
	for _, start := range run.Starts {
		if start.Session == session {
			starts = append(starts, start)
		}
	}
	if len(starts) == 0 && run.Session == session {
		return []RunStart{{Session: session, Type: run.Type, PullRequest: run.PullRequest, EndedAt: run.EndedAt}}
	}
	first, last := 0, len(starts)-1
	for i, start := range starts {
		switch {
		case start.EndedAt == nil:
		case start.EndedAt.After(at):
			last = min(last, i)
		default:
			first = i
		}
	}
	if first > last {
		return starts
	}
	return starts[first : last+1]
}

// HiddenFrom answers whether the agents of a project that the reader does not see made the run.
func (run StepRead) HiddenFrom(sees func(project string) bool) bool {
	return run.attemptHiddenFrom(sees) || run.recordHiddenFrom(sees)
}

// NamedPullRequest is a pull request that a run names. Hidden is whether the reader does not learn
// of it from the run.
type NamedPullRequest struct {
	StepPullRequest
	Hidden bool
}

// NamedPullRequests answers each pull request that the run names, once: the one that the run shows,
// then those of its starts, the newest start first, then one that a start was placed on and its report
// does not name, and then the one of its step record. A reader learns of those that a form of the run
// names which the reader sees: the step record or the attempt.
func (run StepRead) NamedPullRequests(sees func(project string) bool) []NamedPullRequest {
	pulls := []*StepPullRequest{run.PullRequest}
	for _, start := range slices.Backward(run.Starts) {
		pulls = append(pulls, start.PullRequest)
	}
	for i := range run.PullRequests {
		pulls = append(pulls, &run.PullRequests[i])
	}
	recordHidden, attemptHidden := run.recordHiddenFrom(sees), run.attemptHiddenFrom(sees)
	var named []NamedPullRequest
	for _, pull := range append(pulls, run.recorded) {
		if pull != nil && !slices.ContainsFunc(named, func(held NamedPullRequest) bool { return held.StepPullRequest == *pull }) {
			ofRecord := run.recorded != nil && *run.recorded == *pull
			ofAttempt := !ofRecord || slices.Contains(run.PullRequests, *pull)
			named = append(named, NamedPullRequest{StepPullRequest: *pull,
				Hidden: (recordHidden || !ofRecord) && (attemptHidden || !ofAttempt)})
		}
	}
	return named
}

func (run StepRead) attemptHiddenFrom(sees func(project string) bool) bool {
	return run.TeamProject != "" && !sees(run.TeamProject)
}

func (run StepRead) recordHiddenFrom(sees func(project string) bool) bool {
	return run.MadeBy.WorkflowActor().HiddenFrom("", sees)
}

// IssuesRuns answers, for each issue of keys, each run that Dispatch holds of it, once, in the
// order of IssueSteps. Dispatch holds a run as a step node, as an attempt of a task, or as both under
// one id where the run was imported: OverNode makes the one run of the two, with the number of the
// node. An attempt is a run from its first start that has a session. IssueSteps numbers the nodes, and
// IssueNativeRuns the attempts.
//
// sees answers whether the reader sees a project, and a nil sees asks for every run. A node or an attempt
// that the agents of an unseen project made is left out, and no number counts it. So an imported run of
// which the reader sees one form alone is that form, with its facts and its number.
func IssuesRuns(ctx context.Context, q store.Queryer, keys []string, sees func(project string) bool) (map[string][]StepRead, error) {
	nodes, attempts, err := readStoredRuns(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	if err := readRunPlans(ctx, q, attempts); err != nil {
		return nil, err
	}
	stored := make(map[string]StoredRuns, len(keys))
	for issue, steps := range nodes {
		stored[issue] = StoredRuns{nodes: steps}
	}
	for _, attempt := range attempts {
		held := stored[attempt.issue]
		held.attempts = append(held.attempts, attempt)
		stored[attempt.issue] = held
	}
	reads := make(map[string][]StepRead, len(keys))
	for _, issue := range keys {
		reads[issue] = stored[issue].Runs(sees)
	}
	return reads, nil
}

// StoredRuns holds the step nodes and the attempts of one issue, so that one read answers a reader and a
// rule that counts every run.
type StoredRuns struct {
	nodes    []Step
	attempts []storedTaskRun
}

// IssueStoredRuns reads the runs of issue, each attempt with its plan from plans.
func IssueStoredRuns(ctx context.Context, q store.Queryer, issue string, plans []MadePlan) (StoredRuns, error) {
	nodes, attempts, err := readStoredRuns(ctx, q, []string{issue})
	if err != nil {
		return StoredRuns{}, err
	}
	placeInPlans(attempts, plans)
	return StoredRuns{nodes: nodes[issue], attempts: attempts}, nil
}

// Seen answers the step nodes and the attempts that a reader sees, each form with its numbers: OverNodes
// makes the runs of both. sees is that of IssuesRuns.
func (stored StoredRuns) Seen(sees func(project string) bool) (nodes, attempts []StepRead) {
	steps, runs := stored.nodes, stored.attempts
	if sees != nil {
		steps = slices.DeleteFunc(slices.Clone(steps), func(step Step) bool { return step.MadeBy.WorkflowActor().HiddenFrom("", sees) })
		runs = slices.DeleteFunc(slices.Clone(runs), func(run storedTaskRun) bool { return !run.seen(sees) })
	}
	return withAttempts(steps), numberedRuns(runs)
}

// Runs answers each run once, in the order of IssueSteps, as IssuesRuns does.
func (stored StoredRuns) Runs(sees func(project string) bool) []StepRead {
	runs, native := OverNodes(stored.Seen(sees))
	runs = append(runs, native...)
	slices.SortFunc(runs, func(a, b StepRead) int { return compareRuns(a.Step, b.Step) })
	return runs
}

func readStoredRuns(ctx context.Context, q store.Queryer, keys []string) (nodes map[string][]Step, attempts []storedTaskRun, err error) {
	nodes, attempted, err := readStepsBesideAttempts(ctx, q, keys)
	if err != nil || !attempted {
		return nodes, nil, err
	}
	attempts, err = readTaskRuns(ctx, q, `select issue_key as issue, id from workflow_task_attempts where issue_key = any($1)`, keys)
	return nodes, attempts, err
}

func nodeRun(step Step) StepRead {
	return StepRead{Step: step, Returned: step.Result == ResultFailed && step.ReturnedTo != nil, recorded: step.PullRequest}
}

// OverNodes lays each attempt over the node of its id: runs holds the one run of each node, in the
// order of nodes, and native the attempts that no node holds. An attempt that no session took up is
// not one of native, and it changes its node only if it ended.
func OverNodes(nodes, attempts []StepRead) (runs, native []StepRead) {
	runs, native = slices.Clone(nodes), slices.Clone(attempts)
	for i := range runs {
		if at := slices.IndexFunc(native, func(attempt StepRead) bool { return attempt.ID == runs[i].ID }); at >= 0 {
			if native[at].begun() || native[at].Ended() {
				runs[i] = OverNode(runs[i], native[at])
			}
			native = slices.Delete(native, at, at+1)
		}
	}
	return runs, slices.DeleteFunc(native, func(attempt StepRead) bool { return !attempt.begun() })
}

// OverNode gives the one run that a node and the attempt of its id make. The node holds until the
// attempt ends the run, and a node with an end of its own always holds. The end of the attempt then
// takes the place of the node's open end with its result, and each fact that the attempt names takes
// the place of the node's: the commits, the report, the rating, and the agent, the session, the type,
// the model and the pull request of the start that ended the run. The attempt names the starts of the
// run, their pull requests and the document of its plan; a start of the node's session takes a type
// and a pull request that it lacks from the node. A node without a start time stays without one,
// because an import that knows no start time gives the attempt the time of the import.
func OverNode(node, attempt StepRead) StepRead {
	node.Starts = slices.Clone(attempt.Starts)
	for i := range node.Starts {
		if start := &node.Starts[i]; start.Session == node.Session {
			start.Type, start.PullRequest = cmp.Or(start.Type, node.Type), cmp.Or(start.PullRequest, node.PullRequest)
		}
	}
	node.TeamProject, node.PullRequests, node.Document = attempt.TeamProject, attempt.PullRequests, attempt.Document
	if node.Ended() {
		return node
	}
	if !attempt.Ended() {
		return node
	}
	node.EndedAt, node.Result, node.Returned = attempt.EndedAt, attempt.Result, attempt.Returned
	node.Agent, node.Session = cmp.Or(attempt.Agent, node.Agent), cmp.Or(attempt.Session, node.Session)
	node.Type, node.Model = cmp.Or(attempt.Type, node.Type), cmp.Or(attempt.Model, node.Model)
	node.StartCommit, node.EndCommit = cmp.Or(attempt.StartCommit, node.StartCommit), cmp.Or(attempt.EndCommit, node.EndCommit)
	node.PullRequest, node.Report = cmp.Or(attempt.PullRequest, node.PullRequest), cmp.Or(attempt.Report, node.Report)
	node.Rating = cmp.Or(attempt.Rating, node.Rating)
	return node
}

// Ended answers whether the run has an end or a result.
func (run StepRead) Ended() bool { return run.EndedAt != nil || run.Result != "" }

func (run StepRead) begun() bool { return len(run.Starts) > 0 }

func taskResult(decision report.TaskDecision) string {
	switch decision {
	case report.TaskPass:
		return ResultPassed
	case report.TaskFail:
		return ResultFailed
	}
	return ""
}

type storedTaskRun struct {
	issue, project string
	attempt        TaskAttempt
	decision       report.TaskDecision
	received       *time.Time
	accepted       *time.Time
	generation     int64
	document       *report.StepPlanDocument
	letGo          bool
}

func (stored *storedTaskRun) seen(sees func(project string) bool) bool {
	team := stored.attempt.TeamProject
	return team == "" || team == stored.project || sees(team)
}

func (stored *storedTaskRun) run() StepRead {
	a := &stored.attempt
	var run StepRead
	shown := cmp.Or(a.LatestLaunch(), &AttemptLaunch{Retired: stored.letGo})
	names := func(pull StepPullRequest) {
		if !slices.Contains(run.PullRequests, pull) {
			run.PullRequests = append(run.PullRequests, pull)
		}
	}
	for i := range a.Launches {
		launch := &a.Launches[i]
		if launch.Session == "" {
			continue
		}
		shown = launch
		pull := placedPull(launch)
		if pull != nil {
			names(*pull)
		}
		if a.Report != nil && a.Report.Launch == uint64(launch.Number) {
			pull = cmp.Or(reportedPull(a.Report), pull)
		}
		run.Starts = append(run.Starts, RunStart{Session: launch.Session, Type: stored.startType(launch), PullRequest: pull, EndedAt: launch.EndedAt})
	}
	if a.Report != nil {
		if at := slices.IndexFunc(a.Launches, func(launch AttemptLaunch) bool { return uint64(launch.Number) == a.Report.Launch }); at >= 0 {
			shown = &a.Launches[at]
		}
	}
	kind, place := nativeStepPlacement(a.TaskKey)
	run.Step = Step{
		ID: a.ID, Issue: stored.issue, Project: stored.project, Task: a.Task, Place: place, Kind: kind,
		Role: a.Definition.Role, Type: stored.startType(shown), SetModel: a.Definition.Model,
		Agent: shown.Agent, Session: shown.Session, PullRequest: placedPull(shown),
		StartedAt: a.StartedAt, EndedAt: shown.EndedAt, Generation: runGeneration(stored.generation, a.TaskKey), FixCheck: a.FixCheck,
	}
	run.TeamProject, run.Document = a.TeamProject, stored.document
	if shown.ExecutionModel != nil {
		run.Model = *shown.ExecutionModel
	}
	if shown.Placement != nil {
		run.StartCommit = shown.Placement.Revision
	}
	receipt := a.Report
	if receipt == nil {
		if shown.Retired {
			run.Result = ResultStopped
		}
		return run
	}
	run.EndedAt = cmp.Or(stored.accepted, shown.EndedAt)
	run.Report, run.EndCommit = receipt.HandoffID, receipt.Commit
	if receipt.Rating != nil && receipt.RatingReason != nil {
		run.Rating = &StepRating{Rating: *receipt.Rating, Reason: *receipt.RatingReason}
	}
	if pull := reportedPull(receipt); pull != nil {
		run.PullRequest = pull
		names(*pull)
	}
	run.Result, run.Returned = taskResult(stored.decision), stored.decision == report.TaskFail
	return run
}

func (stored *storedTaskRun) startType(launch *AttemptLaunch) string {
	return cmp.Or(launch.RoleType, stored.attempt.Definition.Type)
}

func placedPull(launch *AttemptLaunch) *StepPullRequest {
	if launch.Placement == nil || launch.Placement.PullRequest <= 0 {
		return nil
	}
	return &StepPullRequest{Repo: launch.Placement.Repository, Number: launch.Placement.PullRequest}
}

func reportedPull(receipt *report.Receipt) *StepPullRequest {
	if receipt.PullRequest == nil {
		return nil
	}
	return &StepPullRequest{Repo: receipt.PullRequest.Repository, Number: receipt.PullRequest.Number}
}

func runGeneration(plan int64, taskKey string) int64 {
	if plan > 0 {
		return plan
	}
	duty, generated := generatedTaskOf(taskKey)
	if !generated {
		return 0
	}
	return duty.generation
}

const taskLetGo = `not exists (
			select from public.workflow_task_slots s
			where s.issue_key = a.issue_key and s.task_key = a.task_key and s.attempt = a.id and not s.cancelled
		)`

const taskRunDefinition = `jsonb_build_object('role', a.task->'role', 'type', a.task->'type', 'model', a.task->'model', 'launch_role_types', a.task->'launch_role_types')`

func readTaskRuns(ctx context.Context, q store.Queryer, picked string, args ...any) ([]storedTaskRun, error) {
	rows, err := q.Query(ctx, `
		with picked as materialized (`+picked+`)
		select p.issue, i.project_key, p.id::text, a.task_id, a.task_key, a.team_project, a.plan_id, a.plan_version,
		       `+taskRunDefinition+`, a.started_at, coalesce(a.fix_check, ''),
		       coalesce(l.launch, 0), coalesce(l.session, ''), coalesce(l.retired, false), coalesce(l.agent_key, ''), l.placement, l.execution_model, `+LaunchEndedAt("l")+`,
		       coalesce(r.id::text, ''), coalesce(r.launch, 0), coalesce(r.summary, ''), coalesce(r.handoff_id::text, ''), coalesce(r.commit_id, ''),
		       r.result_pull_request, r.rating, r.rating_reason, coalesce(r.task_decision, ''),
		       l.launch is null and `+taskLetGo+`
		from picked p
		join public.issues i on i.key = p.issue
		cross join lateral (
			select * from public.workflow_task_attempts a where a.issue_key = p.issue and a.id = p.id limit 1
		) a
		left join public.workflow_run_launches l on l.issue_key = p.issue and l.run_id = p.id
		left join lateral (
			select * from public.workflow_run_reports r
			where r.issue_key = p.issue and r.run_id = p.id and r.state in ('accepted', 'applied') limit 1
		) r on true
		order by p.issue, a.started_at, p.id, l.launch
	`, args...)
	if err != nil {
		return nil, fmt.Errorf("read the attempts of tasks: %w", err)
	}
	defer rows.Close()
	var runs []storedTaskRun
	for rows.Next() {
		var stored storedTaskRun
		var definition storedTaskDefinition
		var launch AttemptLaunch
		var receipt report.Receipt
		var receiptLaunch int64
		attempt := &stored.attempt
		if err := rows.Scan(&stored.issue, &stored.project, &attempt.ID, &attempt.Task, &attempt.TaskKey, &attempt.TeamProject, &attempt.PlanID, &attempt.PlanVersion,
			&definition, &attempt.StartedAt, &attempt.FixCheck,
			&launch.Number, &launch.Session, &launch.Retired, &launch.Agent, &launch.Placement, &launch.ExecutionModel, &launch.EndedAt,
			&receipt.ID, &receiptLaunch, &receipt.Summary, &receipt.HandoffID, &receipt.Commit,
			&receipt.PullRequest, &receipt.Rating, &receipt.RatingReason, &stored.decision, &stored.letGo); err != nil {
			return nil, fmt.Errorf("read the attempts of tasks: %w", err)
		}
		launch.RoleType = definition.LaunchRoleTypes[launch.Number]
		if held := len(runs) - 1; held >= 0 && runs[held].issue == stored.issue && runs[held].attempt.ID == attempt.ID {
			runs[held].attempt.Launches = append(runs[held].attempt.Launches, launch)
			continue
		}
		attempt.Definition = report.AttemptPlanTask(definition.PlanTask)
		if launch.Number != 0 {
			attempt.Launches = []AttemptLaunch{launch}
		}
		if receipt.ID != "" {
			receipt.Launch = uint64(receiptLaunch)
			attempt.Report = &receipt
		}
		runs = append(runs, stored)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the attempts of tasks: %w", err)
	}
	return runs, acceptRunReports(ctx, q, runs)
}

func readIssueTaskRuns(ctx context.Context, q store.Queryer, issue string) ([]storedTaskRun, error) {
	var runs []storedTaskRun
	places, roleTypes := map[string]int{}, map[string]map[int64]string{}
	if err := readTaskRows(ctx, q, issue, `
		select i.project_key, a.id::text, a.task_id, a.task_key, a.team_project, a.plan_id, a.plan_version,
		       `+taskRunDefinition+`, a.started_at, coalesce(a.fix_check, ''), `+taskLetGo+`
		from public.workflow_task_attempts a join public.issues i on i.key = a.issue_key
		where a.issue_key = $1 order by a.started_at, a.id`, func(row pgx.Rows) error {
		stored := storedTaskRun{issue: issue}
		var definition storedTaskDefinition
		attempt := &stored.attempt
		if err := row.Scan(&stored.project, &attempt.ID, &attempt.Task, &attempt.TaskKey, &attempt.TeamProject, &attempt.PlanID, &attempt.PlanVersion,
			&definition, &attempt.StartedAt, &attempt.FixCheck, &stored.letGo); err != nil {
			return err
		}
		attempt.Definition, roleTypes[attempt.ID] = report.AttemptPlanTask(definition.PlanTask), definition.LaunchRoleTypes
		places[attempt.ID] = len(runs)
		runs = append(runs, stored)
		return nil
	}); err != nil || len(runs) == 0 {
		return nil, err
	}
	if err := readTaskRows(ctx, q, issue, `
		select l.run_id::text, l.launch, l.session, l.retired, l.agent_key, l.placement, l.execution_model, `+LaunchEndedAt("l")+`
		from public.workflow_run_launches l where l.issue_key = $1 order by l.run_id, l.launch`, func(row pgx.Rows) error {
		var run string
		var launch AttemptLaunch
		if err := row.Scan(&run, &launch.Number, &launch.Session, &launch.Retired, &launch.Agent, &launch.Placement, &launch.ExecutionModel, &launch.EndedAt); err != nil {
			return err
		}
		if at, held := places[run]; held {
			launch.RoleType = roleTypes[run][launch.Number]
			runs[at].attempt.Launches = append(runs[at].attempt.Launches, launch)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if err := readTaskRows(ctx, q, issue, `
		select run_id::text, id::text, launch, summary, coalesce(handoff_id::text, ''), commit_id, result_pull_request, rating, rating_reason,
		       coalesce(task_decision, ''), received_at
		from public.workflow_run_reports where issue_key = $1 and state in ('accepted', 'applied')`, func(row pgx.Rows) error {
		var run string
		var launch int64
		var receipt report.Receipt
		var decision report.TaskDecision
		var received *time.Time
		if err := row.Scan(&run, &receipt.ID, &launch, &receipt.Summary, &receipt.HandoffID, &receipt.Commit, &receipt.PullRequest, &receipt.Rating, &receipt.RatingReason,
			&decision, &received); err != nil {
			return err
		}
		if at, held := places[run]; held {
			receipt.Launch = uint64(launch)
			runs[at].attempt.Report, runs[at].decision, runs[at].received = &receipt, decision, received
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return runs, acceptRunReports(ctx, q, runs)
}

func readRunPlans(ctx context.Context, q store.Queryer, runs []storedTaskRun) error {
	type runPlan struct {
		generation int64
		history    planHistory
	}
	plans := map[string]*runPlan{}
	for i := range runs {
		if id := runs[i].attempt.PlanID; id != "" {
			plans[id] = &runPlan{}
		}
	}
	if len(plans) == 0 {
		return nil
	}
	rows, err := q.Query(ctx, `
		select n.id, coalesce((n.attributes->>'`+AttributeGeneration+`')::bigint, 0), v.seq, v.kind, v.to_id, v.at
		from workflow_nodes n left join workflow_tuples v on v.from_kind = n.kind and v.from_id = n.id
			and v.kind in `+planDocumentKinds+` and v.to_kind = '`+KindValue+`' and v.asserted
		where n.kind = '`+KindPlan+`' and n.id = any($1)
	`, slices.Collect(maps.Keys(plans)))
	if err != nil {
		return fmt.Errorf("read the plans of runs: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var generation int64
		var tuple scannedPlanTuple
		if err := rows.Scan(&id, &generation, &tuple.seq, &tuple.kind, &tuple.value, &tuple.at); err != nil {
			return fmt.Errorf("read the plans of runs: %w", err)
		}
		plans[id].generation = generation
		plans[id].history.add(tuple)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the plans of runs: %w", err)
	}
	documents := map[planVersion]*report.StepPlanDocument{}
	for id, plan := range plans {
		plan.history.sort()
		for _, version := range plan.history[AttributeVersion] {
			document, err := plan.history.documentOf(version)
			if err != nil {
				return fmt.Errorf("read the versions of plan %s: %w", id, err)
			}
			if document != nil {
				documents[planVersion{id, document.Version}] = &report.StepPlanDocument{ArtifactID: document.ArtifactID, Version: document.Version}
			}
		}
	}
	for i := range runs {
		attempt := &runs[i].attempt
		if plan := plans[attempt.PlanID]; plan != nil {
			runs[i].generation = plan.generation
		}
		runs[i].document = documents[planVersion{attempt.PlanID, attempt.PlanVersion}]
	}
	return nil
}

type planVersion struct {
	id      string
	version int
}

func acceptRunReports(ctx context.Context, q store.Queryer, runs []storedTaskRun) error {
	receipts := map[string]runReceipt{}
	for _, run := range runs {
		if receipt := run.attempt.Report; receipt != nil {
			receipts[receipt.ID] = runReceipt{run.issue, run.attempt.ID}
		}
	}
	accepted, err := readRunReportTimes(ctx, q, receipts)
	if err != nil {
		return err
	}
	for i := range runs {
		if receipt := runs[i].attempt.Report; receipt != nil {
			if at, known := accepted[receipt.ID]; known {
				runs[i].accepted = &at
			}
		}
	}
	return nil
}

type runReceipt struct {
	issue, run string
}

func readRunReportTimes(ctx context.Context, q store.Queryer, receipts map[string]runReceipt) (map[string]time.Time, error) {
	if len(receipts) == 0 {
		return nil, nil
	}
	ids := make([]string, 0, len(receipts))
	issues := map[string]bool{}
	for id, run := range receipts {
		ids = append(ids, id)
		issues[run.issue] = true
	}
	keys := make([]string, 0, len(issues))
	for issue := range issues {
		keys = append(keys, issue)
	}
	rows, err := q.Query(ctx, `
		select issue_key, payload->>'run', payload->>'receipt', min(created_at)
		from public.events
		where issue_key = any($1) and type = '`+report.Event+`' and payload->>'receipt' = any($2::text[])
		group by issue_key, payload->>'run', payload->>'receipt'
	`, keys, ids)
	if err != nil {
		return nil, fmt.Errorf("read the times of run reports: %w", err)
	}
	defer rows.Close()
	accepted := make(map[string]time.Time, len(receipts))
	for rows.Next() {
		var issue, receipt string
		var run *string
		var at time.Time
		if err := rows.Scan(&issue, &run, &receipt, &at); err != nil {
			return nil, fmt.Errorf("read the times of run reports: %w", err)
		}
		if run != nil && receipts[receipt] == (runReceipt{issue, *run}) {
			accepted[receipt] = at
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the times of run reports: %w", err)
	}
	return accepted, nil
}

func planGenerations(plans []MadePlan) map[string]int64 {
	generations := make(map[string]int64, len(plans))
	for _, made := range plans {
		generations[made.Plan.ID] = made.Plan.Generation
	}
	return generations
}

func nativeRuns(attempts []storedTaskRun, plans []MadePlan) []StepRead {
	placeInPlans(attempts, plans)
	return numberedRuns(attempts)
}

func placeInPlans(attempts []storedTaskRun, plans []MadePlan) {
	generations := planGenerations(plans)
	documents := make(map[planVersion]*report.StepPlanDocument)
	for _, made := range plans {
		if d := made.Plan.Document; d != nil {
			documents[planVersion{made.Plan.ID, d.Version}] = &report.StepPlanDocument{ArtifactID: d.ArtifactID, Version: d.Version}
		}
	}
	for i := range attempts {
		attempt := &attempts[i]
		attempt.generation = generations[attempt.attempt.PlanID]
		attempt.document = documents[planVersion{attempt.attempt.PlanID, attempt.attempt.PlanVersion}]
	}
}

func numberedRuns(attempts []storedTaskRun) []StepRead {
	ordinals := make(map[nativeStepOrdinal]int)
	runs := make([]StepRead, 0, len(attempts))
	for i := range attempts {
		run := attempts[i].run()
		key := nativeStepOrdinal{run.Generation, run.Task, run.Kind}
		ordinals[key]++
		run.Attempt = ordinals[key]
		runs = append(runs, run)
	}
	return runs
}

var runEventTypes = []string{report.TaskChangedEvent, report.Event, model.CheckStateChangedEventType}

// TellsOfRun answers whether an event of eventType can tell that a run of its issue began, changed
// or ended, where an attempt of a task holds the run. A check that changes its state decides a
// report that waits for it, and no other event then tells of the run.
func TellsOfRun(eventType string) bool { return slices.Contains(runEventTypes, eventType) }
