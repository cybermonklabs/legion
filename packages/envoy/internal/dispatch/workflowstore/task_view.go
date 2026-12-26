package workflowstore

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type TaskView struct {
	Issue         string             `json:"issue"`
	Project       string             `json:"project"`
	Revision      int64              `json:"revision"`
	Open          bool               `json:"open"`
	Tasks         []TaskViewSlot     `json:"tasks" nullable:"false"`
	Attempts      []TaskViewAttempt  `json:"attempts" nullable:"false"`
	Grants        []TaskViewGrant    `json:"grants" nullable:"false"`
	Checks        []TaskCheckSet     `json:"checks" nullable:"false"`
	PullRequests  []TaskPull         `json:"pull_requests" nullable:"false"`
	FailureRounds []TaskFailureRound `json:"failure_rounds" nullable:"false"`
	Defects       []TaskDefect       `json:"defects" nullable:"false"`
	CIFailures    []TaskCIFailure    `json:"ci_failures" nullable:"false"`
	Plan          *Plan              `json:"-"`
	PlanCustody   *TaskViewSlot      `json:"-"`
}

type TaskViewSlot struct {
	TaskSlot
	TeamProject      string              `json:"team_project,omitempty"`
	LaunchReady      bool                `json:"launch_ready"`
	RequiresDelivery bool                `json:"requires_delivery"`
	ProducesWork     bool                `json:"produces_work"`
	WorkReady        *bool               `json:"work_ready,omitempty"`
	AwaitingDelivery *bool               `json:"awaiting_delivery,omitempty"`
	Child            *TaskViewIssueState `json:"child"`
}

type TaskViewAttempt struct {
	ID          string            `json:"id"`
	Task        string            `json:"task"`
	TaskKey     string            `json:"task_key"`
	TeamRun     string            `json:"team_run,omitempty"`
	TeamProject string            `json:"team_project,omitempty"`
	TeamIssue   string            `json:"team_issue,omitempty"`
	PlanID      string            `json:"plan_id,omitempty"`
	PlanVersion int               `json:"plan_version,omitempty"`
	Definition  PlanTask          `json:"definition"`
	Previous    string            `json:"previous_attempt,omitempty"`
	StartedAt   *time.Time        `json:"started_at,omitempty"`
	FixCheck    string            `json:"fix_check,omitempty"`
	Inputs      []AttemptInput    `json:"inputs" nullable:"false"`
	Launches    []AttemptLaunch   `json:"launches" nullable:"false"`
	Report      *TaskViewReport   `json:"report,omitempty"`
	Decision    string            `json:"decision,omitempty"`
	CheckSerial int64             `json:"check_serial,omitempty"`
	Current     bool              `json:"current"`
	PassStands  bool              `json:"pass_stands"`
	Delivered   bool              `json:"delivered"`
	Independent []string          `json:"independent_for" nullable:"false"`
	Findings    []string          `json:"findings" nullable:"false"`
	Step        *model.StepRecord `json:"step,omitempty"`
	Issue       string            `json:"issue"`
	PlanSource  string            `json:"plan_source,omitempty"`
	Reports     []TaskViewReport  `json:"reports" nullable:"false"`
}

type TaskViewReport struct {
	report.Receipt
	RecordedAt *time.Time `json:"recorded_at,omitempty"`
}

type TaskViewGrant struct {
	TaskGrant
	RequestID         string `json:"request_id"`
	TeamProject       string `json:"team_project"`
	ReadinessRevision int64  `json:"readiness_revision"`
}

// ReadTaskView reads the receipts and grants for a workflow whose task state is already resolved.
func ReadTaskView(ctx context.Context, q store.Queryer, workflow *TaskWorkflow, plans []MadePlan) (*TaskView, error) {
	issue := workflow.Issue
	view := &TaskView{
		Issue: workflow.Issue, Project: workflow.Project, Revision: workflow.Revision, Open: workflow.Open,
		Tasks: make([]TaskViewSlot, 0, len(workflow.Tasks)), Attempts: make([]TaskViewAttempt, 0, len(workflow.Attempts)),
		Grants: []TaskViewGrant{}, Checks: workflow.Checks, PullRequests: workflow.PullRequests,
		FailureRounds: workflow.FailureRounds, Defects: workflow.Defects, CIFailures: workflow.CIFailures,
		Plan: workflow.Plan,
	}
	if slot := workflow.PlanCustody; slot != nil {
		shown := TaskViewSlot{TaskSlot: *slot, LaunchReady: slot.LaunchReady}
		if owner := workflow.Attempt(slot.Attempt); owner != nil {
			shown.TeamProject = owner.TeamProject
		}
		view.PlanCustody = &shown
	}
	for _, slot := range workflow.VisibleTaskSlots() {
		shown := TaskViewSlot{TaskSlot: slot, LaunchReady: slot.LaunchReady}
		if slot.Child != nil {
			child := TaskViewIssueState(*slot.Child)
			shown.Child = &child
		}
		if slot.DelegatedResult != nil && (slot.Child == nil || slot.DelegatedResult.Issue != slot.Child.Issue) {
			shown.DelegatedResult = nil
		}
		if task := workflow.PlanTask(slot.ID); task != nil && task.TaskKey() == slot.Key {
			shown.RequiresDelivery = workflow.SeparatelyMerges(*task)
			shown.ProducesWork = task.ProducesWork()
		}
		owner := workflow.Attempt(slot.Attempt)
		if owner != nil {
			shown.TeamProject = owner.TeamProject
		}
		result := workflow.TaskResultAttempt(&slot)
		workReady := shown.DelegatedResult != nil || shown.ProducesWork && result != nil && (result.PassStands || result.Delivered)
		awaitingDelivery := workReady && shown.RequiresDelivery && result != nil && !result.Delivered
		shown.WorkReady, shown.AwaitingDelivery = &workReady, &awaitingDelivery
		view.Tasks = append(view.Tasks, shown)
	}
	planOrder := make(map[string]int)
	if workflow.Plan != nil {
		for index, task := range workflow.Plan.Tasks {
			planOrder[task.TaskKey()] = index + 1
		}
	}
	slices.SortStableFunc(view.Tasks, func(a, b TaskViewSlot) int {
		left, right := planOrder[a.Key], planOrder[b.Key]
		if left == 0 {
			left = len(planOrder) + 1
		}
		if right == 0 {
			right = len(planOrder) + 1
		}
		return left - right
	})

	type planVersion struct {
		id      string
		version int
	}
	sources := make(map[planVersion]string, len(plans))
	for _, made := range plans {
		plan := made.Plan
		version := 0
		if plan.Document != nil {
			version = plan.Document.Version
		}
		sources[planVersion{plan.ID, version}] = plan.Source
	}
	for _, attempt := range workflow.Attempts {
		projected := TaskViewAttempt{
			ID:          attempt.ID,
			Task:        attempt.Task,
			TaskKey:     attempt.TaskKey,
			TeamRun:     attempt.TeamRun,
			TeamProject: attempt.TeamProject,
			TeamIssue:   attempt.TeamIssue,
			PlanID:      attempt.PlanID,
			PlanVersion: attempt.PlanVersion,
			Definition:  attempt.Definition,
			Previous:    attempt.Previous,
			StartedAt:   attempt.StartedAt,
			FixCheck:    attempt.FixCheck,
			Inputs:      attempt.Inputs,
			Launches:    attempt.Launches,
			Decision:    attempt.Decision,
			CheckSerial: attempt.CheckSerial,
			Current:     attempt.Current,
			PassStands:  attempt.PassStands,
			Delivered:   attempt.Delivered,
			Independent: attempt.Independent,
			Findings:    attempt.Findings,
			Step:        attempt.Step,
			Issue:       issue,
			PlanSource:  sources[planVersion{attempt.PlanID, attempt.PlanVersion}],
			Reports:     []TaskViewReport{},
		}
		if attempt.Report != nil {
			projected.Report = &TaskViewReport{Receipt: *attempt.Report}
		}
		view.Attempts = append(view.Attempts, projected)
	}
	if err := view.readReports(ctx, q, workflow.byAttempt); err != nil {
		return nil, err
	}
	if err := view.readGrants(ctx, q); err != nil {
		return nil, err
	}
	return view, nil
}

func (view *TaskView) readReports(ctx context.Context, q store.Queryer, byAttempt map[string]int) error {
	// The authorized receipt reader serves raw historical report bodies.
	return readTaskRows(ctx, q, view.Issue, `
		with receipts as (
			select r.*
			from workflow_run_reports r
			join workflow_task_attempts a on a.issue_key = r.issue_key and a.id = r.run_id
			where r.issue_key = $1
		), event_times as (
			select r.id, min(e.created_at) as recorded_at
			from receipts r
			join events e on e.issue_key = $1 and e.payload->>'receipt' = r.id::text
			where r.recorded_at is null and r.handoff_id is null and e.type = '`+report.Event+`'
			group by r.id
		)
		select r.id::text, r.run_id::text, r.launch, l.session, r.summary, r.verdict, r.commit_id,
		       case when r.state = '`+report.Historical+`' then '' else coalesce(h.body, '') end,
		       r.return_to, r.failed_tasks, r.result_pull_request,
		       coalesce(h.id::text, ''), coalesce(h.version, 0), r.state, r.reason,
		       coalesce(r.recorded_at, h.created_at, t.recorded_at), r.rating, r.rating_reason
		from receipts r
		join workflow_run_launches l on l.issue_key = r.issue_key and l.run_id = r.run_id and l.launch = r.launch
		left join handoffs h on h.id = r.handoff_id
		left join event_times t on t.id = r.id
		order by r.seq`, func(row pgx.Rows) error {
		result := TaskViewReport{Receipt: report.Receipt{Issue: view.Issue}}
		var launch int64
		if err := row.Scan(&result.ID, &result.Run, &launch, &result.Session, &result.Summary, &result.Verdict,
			&result.Commit, &result.Body, &result.ReturnTo, &result.FailedTasks, &result.PullRequest, &result.HandoffID,
			&result.HandoffVersion, &result.Status, &result.Reason, &result.RecordedAt, &result.Rating, &result.RatingReason); err != nil {
			return err
		}
		result.Launch = uint64(launch)
		if index, found := byAttempt[result.Run]; found {
			a := &view.Attempts[index]
			a.Reports = append(a.Reports, result)
		}
		return nil
	})
}

func (view *TaskView) readGrants(ctx context.Context, q store.Queryer) error {
	return readTaskRows(ctx, q, view.Issue, `
		select g.request_id::text, g.task_key, g.attempt::text, g.team_run::text, g.team_project, g.readiness_revision
		from workflow_task_take_requests g
		where g.issue_key = $1 order by g.task_key, g.readiness_revision, g.request_id`, func(row pgx.Rows) error {
		var grant TaskViewGrant
		if err := row.Scan(&grant.RequestID, &grant.Task, &grant.Attempt, &grant.TeamRun, &grant.TeamProject, &grant.ReadinessRevision); err != nil {
			return err
		}
		view.Grants = append(view.Grants, grant)
		return nil
	})
}

type TaskViewIssueState struct {
	Issue  string `json:"issue"`
	Status string `json:"status"`
	Open   bool   `json:"open"`
}
