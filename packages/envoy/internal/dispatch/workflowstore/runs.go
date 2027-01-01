package workflowstore

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// StartedBy answers whether session started the run, by the start that the run shows or by another.
func (run StepRead) StartedBy(session string) bool {
	return session != "" && (run.Session == session || slices.Contains(run.Sessions, session))
}

// IssuesRuns answers, for each issue of keys, each run that Dispatch holds of it, once, in the
// order of IssueSteps and numbered as IssueSteps numbers them. Dispatch holds a run as a step node,
// as an attempt of a task, or as both under one id where the run was imported: OverNode makes the
// one run of the two. An attempt is a run from its first start that has a session.
//
// sees answers whether the reader sees a project, and a nil sees asks for every run. A run that the
// agents of an unseen project made is left out. So is an imported run whose node is hidden, though
// its attempt is not, and an imported run whose attempt alone is hidden is its node.
func IssuesRuns(ctx context.Context, q store.Queryer, keys []string, sees func(project string) bool) (map[string][]StepRead, error) {
	nodes, err := readSteps(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	stored, err := readTaskRuns(ctx, q, `select issue_key as issue, id from workflow_task_attempts where issue_key = any($1)`, keys)
	if err != nil {
		return nil, err
	}
	attempts := make(map[string][]StepRead, len(stored))
	for _, attempt := range stored {
		if sees != nil && !attempt.seen(sees) {
			continue
		}
		if run, ran := attempt.run(); ran {
			attempts[attempt.issue] = append(attempts[attempt.issue], run)
		}
	}
	reads := make(map[string][]StepRead, len(keys))
	for _, issue := range keys {
		native := attempts[issue]
		runs := make([]StepRead, 0, len(nodes[issue])+len(native))
		for _, node := range nodes[issue] {
			hidden := sees != nil && stepMaker(node).HiddenFrom("", sees)
			at := slices.IndexFunc(native, func(run StepRead) bool { return run.ID == node.ID })
			run := nodeRun(node)
			if at >= 0 {
				run = OverNode(run, native[at])
				native = slices.Delete(native, at, at+1)
			}
			if !hidden {
				runs = append(runs, run)
			}
		}
		runs = append(runs, native...)
		slices.SortFunc(runs, func(a, b StepRead) int { return compareRuns(a.Step, b.Step) })
		reads[issue] = numberRuns(runs)
	}
	return reads, nil
}

func stepMaker(step Step) contracts.DispatchWorkflowActor {
	maker := contracts.DispatchWorkflowActor{Kind: step.MadeBy.Kind, ID: step.MadeBy.ID}
	if step.MadeBy.Project != nil {
		maker.Project = *step.MadeBy.Project
	}
	if step.MadeBy.Act != nil {
		maker.ActingSession = step.MadeBy.Act.Session
	}
	return maker
}

func nodeRun(step Step) StepRead {
	return StepRead{Step: step, Returned: step.Result == ResultFailed && step.ReturnedTo != nil, recorded: step.PullRequest}
}

// OverNode gives the one run that a node and the attempt of its id make. The node holds, and the
// attempt fills what the import left open: the end with its result, and the pull request. Where the
// attempt gives the end, it also gives the commit, the report and the rating that the node lacks.
func OverNode(node, attempt StepRead) StepRead {
	node.Sessions, node.TeamProject, node.PullRequests = attempt.Sessions, attempt.TeamProject, attempt.PullRequests
	node.PullRequest = cmp.Or(node.PullRequest, attempt.PullRequest)
	if node.EndedAt != nil {
		return node
	}
	node.EndedAt, node.Returned = attempt.EndedAt, attempt.Returned
	node.Result = cmp.Or(attempt.Result, node.Result)
	node.EndCommit, node.Report = cmp.Or(node.EndCommit, attempt.EndCommit), cmp.Or(node.Report, attempt.Report)
	node.Rating = cmp.Or(node.Rating, attempt.Rating)
	return node
}

// storedTaskRun is what the run of one attempt is made from: the attempt with its starts and its
// standing report, Dispatch's decision on that report and when Dispatch accepted it, and the
// generation and the document of its plan, each zero where Dispatch holds no such plan.
type storedTaskRun struct {
	issue, project string
	attempt        TaskAttempt
	decision       report.TaskDecision
	accepted       *time.Time
	generation     int64
	document       *report.StepPlanDocument
}

func (stored *storedTaskRun) seen(sees func(project string) bool) bool {
	team := stored.attempt.TeamProject
	return team == "" || team == stored.project || sees(team)
}

// run answers the run, and false for an attempt that no session started. It shows the start that
// the standing report names, where that start has a session, and the newest start with a session
// otherwise. The run ended by its report, and without one by its newest start of any kind, so a run
// whose next start has no session yet still runs.
func (stored *storedTaskRun) run() (StepRead, bool) {
	a := &stored.attempt
	var run StepRead
	var shown *AttemptLaunch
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
		if !slices.Contains(run.Sessions, launch.Session) {
			run.Sessions = append(run.Sessions, launch.Session)
		}
		if pull := placedPull(launch); pull != nil {
			names(*pull)
		}
	}
	if shown == nil {
		return StepRead{}, false
	}
	last := a.LatestLaunch()
	if a.Report != nil {
		if at := slices.IndexFunc(a.Launches, func(launch AttemptLaunch) bool { return uint64(launch.Number) == a.Report.Launch }); at >= 0 {
			last = &a.Launches[at]
			if last.Session != "" {
				shown = last
			}
		}
	}
	kind, place := nativeStepPlacement(a.TaskKey)
	run.Step = Step{
		ID: a.ID, Issue: stored.issue, Project: stored.project, Task: a.Task, Place: place, Kind: kind,
		Role: a.Definition.Role, Type: cmp.Or(shown.RoleType, a.Definition.Type), SetModel: a.Definition.Model,
		Agent: shown.Agent, Session: shown.Session, PullRequest: placedPull(shown),
		StartedAt: a.StartedAt, EndedAt: last.EndedAt, Generation: runGeneration(stored.generation, a.TaskKey), FixCheck: a.FixCheck,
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
		if last.Retired {
			run.Result = ResultStopped
		}
		return run, true
	}
	run.EndedAt = cmp.Or(stored.accepted, last.EndedAt)
	run.Report, run.EndCommit = receipt.Summary, receipt.Commit
	if receipt.Rating != nil && receipt.RatingReason != nil {
		run.Rating = &StepRating{Rating: *receipt.Rating, Reason: *receipt.RatingReason}
	}
	if receipt.PullRequest != nil {
		run.PullRequest = &StepPullRequest{Repo: receipt.PullRequest.Repository, Number: receipt.PullRequest.Number}
		names(*run.PullRequest)
	}
	switch stored.decision {
	case report.TaskPass:
		run.Result = ResultPassed
	case report.TaskFail:
		run.Result, run.Returned = ResultFailed, true
	}
	return run, true
}

func placedPull(launch *AttemptLaunch) *StepPullRequest {
	if launch.Placement == nil || launch.Placement.PullRequest <= 0 {
		return nil
	}
	return &StepPullRequest{Repo: launch.Placement.Repository, Number: launch.Placement.PullRequest}
}

// runGeneration is the generation of a run: its plan's, else the one that its generated task names,
// else 0 for a run that has none, such as the planning of an issue without a plan.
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

// readTaskRuns reads the attempts that picked names, a query of the columns issue and id, with each
// start and the standing report of each, in two statements. They come by issue, start and id.
func readTaskRuns(ctx context.Context, q store.Queryer, picked string, args ...any) ([]storedTaskRun, error) {
	rows, err := q.Query(ctx, `
		with picked as materialized (`+picked+`)
		select p.issue, i.project_key, p.id::text, a.task_id, a.task_key, a.team_project, a.plan_id, a.plan_version,
		       a.task, a.started_at, coalesce(a.fix_check, ''),
		       coalesce((plan.attributes->>'`+AttributeGeneration+`')::bigint, 0), coalesce(plan.attributes->>'`+AttributeArtifactID+`', ''),
		       l.launch, l.session, l.retired, l.agent_key, l.placement, l.execution_model, l.ended_at,
		       coalesce(r.id::text, ''), coalesce(r.launch, 0), coalesce(r.summary, ''), coalesce(r.commit_id, ''),
		       r.result_pull_request, r.rating, r.rating_reason, coalesce(r.task_decision, '')
		from picked p
		join issues i on i.key = p.issue
		cross join lateral (
			select * from workflow_task_attempts a where a.issue_key = p.issue and a.id = p.id limit 1
		) a
		join workflow_run_launches l on l.issue_key = p.issue and l.run_id = p.id
		left join lateral (
			select * from workflow_run_reports r
			where r.issue_key = p.issue and r.run_id = p.id and r.state in ('accepted', 'applied') limit 1
		) r on true
		left join workflow_nodes plan on plan.kind = '`+KindPlan+`' and plan.id = a.plan_id
		order by p.issue, a.started_at, p.id, l.launch
	`, args...)
	if err != nil {
		return nil, fmt.Errorf("read the attempts of tasks: %w", err)
	}
	defer rows.Close()
	var runs []storedTaskRun
	receipts := map[string]runReceipt{}
	for rows.Next() {
		var stored storedTaskRun
		var definition storedTaskDefinition
		var launch AttemptLaunch
		var receipt report.Receipt
		var artifact string
		var receiptLaunch int64
		attempt := &stored.attempt
		if err := rows.Scan(&stored.issue, &stored.project, &attempt.ID, &attempt.Task, &attempt.TaskKey, &attempt.TeamProject, &attempt.PlanID, &attempt.PlanVersion,
			&definition, &attempt.StartedAt, &attempt.FixCheck, &stored.generation, &artifact,
			&launch.Number, &launch.Session, &launch.Retired, &launch.Agent, &launch.Placement, &launch.ExecutionModel, &launch.EndedAt,
			&receipt.ID, &receiptLaunch, &receipt.Summary, &receipt.Commit,
			&receipt.PullRequest, &receipt.Rating, &receipt.RatingReason, &stored.decision); err != nil {
			return nil, fmt.Errorf("read the attempts of tasks: %w", err)
		}
		launch.RoleType = definition.LaunchRoleTypes[launch.Number]
		if held := len(runs) - 1; held >= 0 && runs[held].issue == stored.issue && runs[held].attempt.ID == attempt.ID {
			runs[held].attempt.Launches = append(runs[held].attempt.Launches, launch)
			continue
		}
		attempt.Definition, attempt.Launches = report.AttemptPlanTask(definition.PlanTask), []AttemptLaunch{launch}
		if receipt.ID != "" {
			receipt.Launch = uint64(receiptLaunch)
			attempt.Report = &receipt
			receipts[receipt.ID] = runReceipt{stored.issue, attempt.ID}
		}
		if artifact != "" && attempt.PlanVersion > 0 {
			stored.document = &report.StepPlanDocument{ArtifactID: artifact, Version: attempt.PlanVersion}
		}
		runs = append(runs, stored)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the attempts of tasks: %w", err)
	}
	return runs, acceptRunReports(ctx, q, runs, receipts)
}

func acceptRunReports(ctx context.Context, q store.Queryer, runs []storedTaskRun, receipts map[string]runReceipt) error {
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

// readRunReportTimes answers by receipt when Dispatch accepted it: the time of the first event that
// names it with its issue and its run.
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
		from events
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
