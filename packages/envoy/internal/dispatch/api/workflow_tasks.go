package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type issueWorkflowSnapshot struct {
	report.IssueWorkflowSnapshot
	People   workflowstore.WorkflowPeople `json:"people"`
	Asks     []workflowIssueAsk           `json:"asks" nullable:"false"`
	Approval workflowApprovalBasis        `json:"approval" required:"true"`
}

func (s *server) getIssueWorkflow(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.requireIssueV2(w, r, key) {
		return
	}
	caller, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	answer, err := s.readIssueWorkflow(r.Context(), key, caller)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) readIssueWorkflow(ctx context.Context, key string, caller model.Actor) (answer issueWorkflowSnapshot, err error) {
	pool, err := s.readyPool()
	if err != nil {
		return answer, err
	}
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, key)
		if err != nil {
			return err
		}
		if workflow.Plan != nil {
			plan := planRecord(*workflow.Plan)
			answer.Plan = &plan
		}
		answer.TaskWorkflow = &workflow.TaskWorkflow
		answer.WorkflowIssueFacts, err = readWorkflowIssueFacts(ctx, tx, workflow)
		if err != nil {
			return err
		}
		answer.Approval, err = readWorkflowApproval(ctx, tx, key)
		if err != nil {
			return err
		}
		answer.People, err = readWorkflowPeopleFor(ctx, tx, key, caller)
		if err != nil {
			return err
		}
		answer.Asks = workflowIssueAsks(answer.People)
		return nil
	})
	return answer, err
}

func (s *server) readTaskWorkflow(ctx context.Context, key string) (workflow *workflowstore.TaskWorkflow, err error) {
	pool, err := s.readyPool()
	if err != nil {
		return nil, err
	}
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		workflow, err = workflowstore.ReadTaskWorkflow(ctx, tx, key)
		return err
	})
	return workflow, err
}

func taskWriteError(err error) error {
	switch {
	case errors.Is(err, workflowstore.ErrTaskMissing):
		return errorf(apicode.RunReportMissing, "%s", err)
	case errors.Is(err, workflowstore.ErrTaskStale):
		return errorf(apicode.RunReportConflict, "%s", err)
	case errors.Is(err, workflowstore.ErrTaskReportInput):
		return errorf(apicode.RunReportInput, "%s", err)
	case errors.Is(err, workflowstore.ErrTaskReportHeld):
		return errReportHeld
	default:
		return err
	}
}

func (s *server) mutateTask(w http.ResponseWriter, r *http.Request, personAllowed bool, run func(context.Context, pgx.Tx, issueWriter, *workflowstore.TaskWorkflow, string) (any, bool, error)) {
	writer, err := s.requestWriter(r, nil)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	ctx, key := r.Context(), r.PathValue("key")
	if hidesIssue(ctx, key) {
		writeError(w, r, apicode.IssueNotFound, "issue not found")
		return
	}
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	var project string
	err = store.LockOwnerAndRead(ctx, tx, store.IssueOwner(key), `select project_key from issues where key = $1`, []any{key}, &project)
	if errors.Is(err, pgx.ErrNoRows) {
		err = errorf(apicode.IssueNotFound, "issue not found")
	}
	if err == nil && !writer.provesProjectDaemon(project) && !(personAllowed && writer.actor.Kind == "user") {
		err = errReportDaemon
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	taskKey := r.PathValue("task")
	answer, changed, err := run(ctx, tx, writer, workflow, taskKey)
	if err != nil {
		s.writeHandlerError(w, r, taskWriteError(err))
		return
	}
	var appending []model.Event
	if changed {
		slot, _ := workflow.MatchTask(taskKey)
		event, err := s.deps.Events.Append(ctx, tx, issueOwner(key).event(report.TaskChangedEvent, writer.actor, report.TaskChanged{Task: slot.ID}))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		appending = append(appending, event)
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(ctx, appending...)
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) takeTask(w http.ResponseWriter, r *http.Request) {
	s.mutateTask(w, r, false, func(ctx context.Context, tx pgx.Tx, writer issueWriter, workflow *workflowstore.TaskWorkflow, task string) (any, bool, error) {
		input := v2Body[report.TaskTake](r)
		var err error
		if input.TeamRun, err = runReportUUID("team_run", input.TeamRun); err != nil {
			return nil, false, err
		}
		if input.RequestID, err = runReportUUID("request_id", input.RequestID); err != nil {
			return nil, false, err
		}
		if input.ReadinessRevision < 1 {
			return nil, false, errorf(apicode.RunReportInput, "readiness_revision must be positive")
		}
		return workflow.Take(ctx, tx, task, writer.callerProject, input)
	})
}

func (s *server) closeTask(w http.ResponseWriter, r *http.Request) {
	s.mutateTask(w, r, true, func(ctx context.Context, tx pgx.Tx, writer issueWriter, workflow *workflowstore.TaskWorkflow, task string) (any, bool, error) {
		input := v2Body[report.TaskCloseInput](r)
		var err error
		if input.TeamRun, err = runReportUUID("team_run", input.TeamRun); err != nil {
			return nil, false, err
		}
		if input.Attempt, err = runReportUUID("attempt", input.Attempt); err != nil {
			return nil, false, err
		}
		return workflow.CloseTask(ctx, tx, task, writer.callerProject, writer.actor.Kind == "user", input)
	})
}

func (s *server) openTask(w http.ResponseWriter, r *http.Request) {
	s.mutateTask(w, r, true, func(ctx context.Context, tx pgx.Tx, writer issueWriter, workflow *workflowstore.TaskWorkflow, task string) (any, bool, error) {
		input := v2Body[report.TaskOpenInput](r)
		var err error
		if input.TeamRun, err = runReportUUID("team_run", input.TeamRun); err != nil {
			return nil, false, err
		}
		if input.ReleaseID, err = runReportUUID("release_id", input.ReleaseID); err != nil {
			return nil, false, err
		}
		return workflow.OpenTask(ctx, tx, task, writer.callerProject, writer.actor.Kind == "user", input)
	})
}

func (s *server) getTaskLaunch(w http.ResponseWriter, r *http.Request) {
	writer, err := s.requestWriter(r, nil)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	target, err := runReportTargetOf(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if hidesIssue(r.Context(), target.issue) {
		writeError(w, r, apicode.IssueNotFound, "issue not found")
		return
	}
	number, err := runReportLaunchNumber(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	workflow, err := s.readTaskWorkflow(r.Context(), target.issue)
	if errors.Is(err, pgx.ErrNoRows) {
		err = errorf(apicode.IssueNotFound, "issue not found")
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	a := workflow.Attempt(target.run)
	slot, _ := workflow.MatchTask(v2Query[report.TaskLaunchQuery](r).Task)
	if a == nil || slot == nil || a.TaskKey != slot.Key {
		s.writeHandlerError(w, r, errReportMissing)
		return
	}
	latest := a.LatestLaunch()
	if !workflow.Open || !a.Current || latest == nil || latest.Number != number || latest.Retired {
		s.writeHandlerError(w, r, errReportStale)
		return
	}
	if latest.Session == "" || latest.Session != writer.caller.ID {
		s.writeHandlerError(w, r, errReportSession)
		return
	}
	WriteJSON(w, http.StatusOK, report.TaskLaunchEligibility{Eligible: true})
}

func bindTaskLaunch(write *runReportWrite, input report.Binding, number int64, binding string) (any, error) {
	ctx := write.request.Context()
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, write.tx, write.issue)
	if err != nil {
		return nil, err
	}
	a := workflow.Attempt(write.run)
	if a == nil {
		return nil, errReportMissing
	}
	team, err := runReportUUID("team_run", input.TeamRun)
	if err != nil {
		return nil, err
	}
	a, err = workflow.TaskLaunchOwner(write.run, team, write.writer.callerProject, input.ReadinessRevision)
	if err != nil {
		return nil, taskWriteError(err)
	}
	if input.Start != 0 || input.Session != "" && !text.IsSessionID(input.Session) ||
		input.AgentKey != "" && !contracts.StepAgentTextHolds(input.AgentKey) {
		return nil, errorf(apicode.RunReportInput, "the task launch has an invalid session, agent, or legacy start ordinal")
	}
	placement, err := taskLaunchPlacement(workflow, a, input)
	if err != nil {
		return nil, err
	}
	if !workflow.CheckInputRevisionMatches(a, placement) {
		return nil, errReportStale
	}
	if input.Session != "" {
		if err := requireTaskArchitect(ctx, write.tx, write.issue, input.Session, &a.Definition); err != nil {
			return nil, err
		}
	}
	if a.LatestLaunch() == nil && placement.Repository != "" && workflowstore.PlanTask(a.Definition).ProducesWork() {
		if err := write.anchorTaskPlacement(placement); err != nil {
			return nil, err
		}
	}
	agent := workflowstore.TaskLaunchAgent(input, a.Definition)
	launch := workflowstore.RunLaunch{Run: a.ID, Number: number, BindingID: binding, Session: input.Session, AgentKey: agent, Placement: placement}
	if err := workflow.ConfirmTaskLaunch(ctx, write.tx, a, launch); err != nil {
		return nil, taskWriteError(err)
	}
	return report.Confirmation{Placement: placement}, nil
}

func (write *runReportWrite) anchorTaskPlacement(placement *report.Placement) error {
	pull := report.ResultPullRequest{Repository: placement.Repository, Number: placement.PullRequest}
	if read := write.pullRead; read != nil {
		if read.pull != pull || !read.launch {
			return errReportStale
		}
		placement.RepositoryID, placement.PullID = read.id.RepositoryID, read.id.PullID
		return nil
	}
	return &runReportPullRead{pull: pull, launch: true}
}

func taskLaunchPlacement(workflow *workflowstore.TaskWorkflow, a *workflowstore.TaskAttempt, input report.Binding) (*report.Placement, error) {
	if latest := a.LatestLaunch(); latest != nil {
		p := latest.Placement
		if input.Repository != "" && !strings.EqualFold(input.Repository, p.Repository) ||
			input.Revision != "" && input.Revision != p.Revision || input.PullRequest != 0 && input.PullRequest != p.PullRequest {
			return nil, errReportStale
		}
		return p, nil
	}
	workspace := "issue"
	if a.Definition.Workspace != nil {
		workspace = *a.Definition.Workspace
	}
	place := &report.Placement{Workspace: workspace, PlaceKey: workflow.Issue, Repository: strings.ToLower(input.Repository),
		Revision: input.Revision, PullRequest: input.PullRequest}
	if a.Definition.Repository != "" {
		if place.Repository != "" && !strings.EqualFold(place.Repository, a.Definition.Repository) {
			return nil, errReportStale
		}
		place.Repository = strings.ToLower(a.Definition.Repository)
	}
	if place.Repository == "" && workflow.Repository != nil {
		place.Repository = strings.ToLower(*workflow.Repository)
	}
	if a.Definition.PullRequest > 0 {
		if place.PullRequest != 0 && place.PullRequest != a.Definition.PullRequest {
			return nil, errReportStale
		}
		place.PullRequest = a.Definition.PullRequest
	}
	if pull := workflow.Pull(place.Repository, place.PullRequest); pull != nil {
		if place.Revision != "" && place.Revision != pull.Head {
			return nil, errReportStale
		}
		place.Revision = pull.Head
	}
	if place.Revision != "" && !commitid.Valid(place.Revision) || place.PullRequest < 0 ||
		place.PullRequest > 0 && place.Repository == "" || workspace != "issue" && (place.Revision == "" || place.Repository == "") {
		return nil, errorf(apicode.RunReportInput, "the placement requires a valid repository, revision and pull request where applicable")
	}
	if workspace != "issue" {
		place.PlaceKey += "/" + a.TaskKey
	}
	return place, nil
}

func taskReportFor(write *runReportWrite, launch workflowstore.RunLaunch, facts report.Facts) (workflowstore.TaskReportOutcome, error) {
	ctx := write.request.Context()
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, write.tx, write.issue)
	if err != nil {
		return workflowstore.TaskReportOutcome{}, err
	}
	target, err := workflow.ReportTarget(launch)
	if err != nil {
		return workflowstore.TaskReportOutcome{}, taskWriteError(err)
	}
	if !target.Historical() {
		if err := requireTaskArchitect(ctx, write.tx, write.issue, launch.Session, target.Definition()); err != nil {
			return workflowstore.TaskReportOutcome{}, err
		}
	}
	outcome, err := target.Decide(facts)
	return outcome, taskWriteError(err)
}

func (s *server) historicalTaskReport(write *runReportWrite, task workflowstore.TaskReportOutcome, receipt report.Receipt, afterReceipt string, author model.Actor) (report.Receipt, error) {
	ctx := write.request.Context()
	receipt, err := task.RecordHistory(ctx, write.tx, receipt, afterReceipt)
	if err != nil {
		return report.Receipt{}, taskWriteError(err)
	}
	event, err := s.appendEvent(ctx, write.tx, issueOwner(write.issue).event(
		report.TaskChangedEvent, author, report.TaskChanged{Task: task.Slug()}))
	if err != nil {
		return report.Receipt{}, err
	}
	write.events = append(write.events, event)
	return receipt, bindRequestKeyRecovery(ctx, write.tx, runReportRecovery{Receipt: receipt.ID})
}

func requireTaskArchitect(ctx context.Context, q store.Queryer, issue, session string, task *report.AttemptPlanTask) error {
	if task.Role != workflowstore.RoleAcceptance && task.Agent != "owner" {
		return nil
	}
	var assigned bool
	if err := q.QueryRow(ctx, `select exists (select 1 from issue_role_session_holders
		where issue_key = $1 and session = $2 and role = 'architect' and daemon_proven)`, issue, session).Scan(&assigned); err != nil {
		return err
	}
	if !assigned {
		return errorf(apicode.RunReportForbidden, "this task belongs to the issue's assigned architect")
	}
	return nil
}
