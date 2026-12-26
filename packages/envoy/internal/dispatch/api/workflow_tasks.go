package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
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
	*workflowstore.TaskWorkflow
	workflowIssueFacts
	Plan *model.PlanRecord `json:"plan"`
}

func (s *server) getIssueWorkflow(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.requireAuthenticated(w, r) || !s.requireIssueV2(w, r, key) {
		return
	}
	answer, err := s.readIssueWorkflow(r.Context(), key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) readIssueWorkflow(ctx context.Context, key string) (answer issueWorkflowSnapshot, err error) {
	pool, err := s.readyPool()
	if err != nil {
		return answer, err
	}
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, key)
		if err != nil {
			return err
		}
		answer.TaskWorkflow = workflow
		if workflow.Plan != nil {
			plan := planRecord(*workflow.Plan)
			answer.Plan = &plan
		}
		answer.workflowIssueFacts, err = readWorkflowIssueFacts(ctx, tx, workflow)
		return err
	})
	return answer, err
}

type taskCloseInput struct {
	TeamRun string `json:"team_run" required:"true"`
	Attempt string `json:"attempt" required:"true"`
}

type taskOpenInput struct {
	TeamRun   string                    `json:"team_run" required:"true"`
	ReleaseID string                    `json:"release_id" required:"true"`
	Ended     []workflowstore.LaunchEnd `json:"ended" required:"true"`
}

type taskLaunchQuery struct {
	Task string `query:"task" required:"true"`
}

type taskLaunchEligibility struct {
	Eligible bool `json:"eligible"`
}

func taskWriteError(err error) error {
	switch {
	case errors.Is(err, workflowstore.ErrTaskMissing):
		return errorf(apicode.RunReportMissing, "%s", err)
	case errors.Is(err, workflowstore.ErrTaskStale):
		return errorf(apicode.RunReportConflict, "%s", err)
	default:
		return err
	}
}

func (s *server) mutateTask(w http.ResponseWriter, r *http.Request, personAllowed bool, run func(context.Context, pgx.Tx, issueWriter, *workflowstore.TaskWorkflow, string) (any, bool, error)) {
	var writer issueWriter
	var err error
	if personAllowed {
		writer, err = s.requestWriter(r, nil)
	} else {
		writer, err = s.runReportWriter(r)
	}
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
		event, err := s.deps.Events.Append(ctx, tx, issueOwner(key).event(report.TaskChangedEvent, writer.actor, report.TaskChanged{Task: taskKey}))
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
		input := v2Body[workflowstore.TaskTake](r)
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

func heldTaskRelease(writer issueWriter, workflow *workflowstore.TaskWorkflow, task, team string) (*workflowstore.TaskSlot, error) {
	slot, plan := workflow.MatchTask(task)
	if slot == nil || plan == nil || slot.Key != plan.TaskKey() {
		return nil, workflowstore.ErrTaskMissing
	}
	owner := workflow.ReleaseOwner(slot)
	if owner == nil || owner.TeamRun != team || writer.actor.Kind != "user" && owner.TeamProject != writer.callerProject {
		return nil, workflowstore.ErrTaskStale
	}
	return slot, nil
}

func (s *server) closeTask(w http.ResponseWriter, r *http.Request) {
	s.mutateTask(w, r, true, func(ctx context.Context, tx pgx.Tx, writer issueWriter, workflow *workflowstore.TaskWorkflow, task string) (any, bool, error) {
		input := v2Body[taskCloseInput](r)
		team, err := runReportUUID("team_run", input.TeamRun)
		if err != nil {
			return nil, false, err
		}
		slot, err := heldTaskRelease(writer, workflow, task, team)
		if err != nil {
			return nil, false, err
		}
		attempt, err := runReportUUID("attempt", input.Attempt)
		if err != nil {
			return nil, false, err
		}
		if slot.Attempt != attempt {
			return nil, false, workflowstore.ErrTaskStale
		}
		return workflow.CloseTask(ctx, tx, slot)
	})
}

func (s *server) openTask(w http.ResponseWriter, r *http.Request) {
	s.mutateTask(w, r, true, func(ctx context.Context, tx pgx.Tx, writer issueWriter, workflow *workflowstore.TaskWorkflow, task string) (any, bool, error) {
		input := v2Body[taskOpenInput](r)
		team, err := runReportUUID("team_run", input.TeamRun)
		if err != nil {
			return nil, false, err
		}
		release, err := runReportUUID("release_id", input.ReleaseID)
		if err != nil {
			return nil, false, err
		}
		slot, err := heldTaskRelease(writer, workflow, task, team)
		if err != nil {
			return nil, false, err
		}
		return workflow.OpenTask(ctx, tx, slot, release, input.Ended)
	})
}

func (s *server) getTaskLaunch(w http.ResponseWriter, r *http.Request) {
	writer, err := s.runReportWriter(r)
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
	answer, err := s.readIssueWorkflow(r.Context(), target.issue)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	workflow := answer.TaskWorkflow
	a := workflow.Attempt(target.run)
	slot, _ := workflow.MatchTask(v2Query[taskLaunchQuery](r).Task)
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
	WriteJSON(w, http.StatusOK, taskLaunchEligibility{Eligible: true})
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
	if a.TeamRun != team || a.TeamProject != write.writer.callerProject {
		return nil, errReportStale
	}
	slot := workflow.Slot(a.TaskKey)
	if slot == nil || input.ReadinessRevision != slot.ReadinessRevision {
		return nil, errReportStale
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
		if err := requireTaskArchitect(ctx, write.tx, write.issue, input.Session, a.Definition); err != nil {
			return nil, err
		}
	}
	if a.LatestLaunch() == nil && placement.Repository != "" && a.Definition.ProducesWork() {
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

func taskReportDecision(workflow *workflowstore.TaskWorkflow, a *workflowstore.TaskAttempt, placement *report.Placement, facts report.Facts, historical bool) (string, int64, []string, error) {
	if facts.ReturnTo != nil || facts.Verdict != "" && facts.Verdict != "pass" && facts.Verdict != "fail" {
		return "", 0, nil, errorf(apicode.RunReportInput, "a task report has a pass or fail verdict and no positional return")
	}
	if facts.Commit != "" && !commitid.Valid(facts.Commit) || a.Definition.ProducesWork() && facts.Commit == "" {
		return "", 0, nil, errorf(apicode.RunReportInput, "the task requires an exact commit")
	}
	if a.Definition.Checking() && !a.Definition.ProducesWork() && placement.Revision != "" && facts.Commit != "" && facts.Commit != placement.Revision {
		if !historical && a.Definition.Role == "reviewer" && !a.Definition.Testing() &&
			a.Report == nil && workflow.InputsCurrent(a) {
			return "", 0, nil, errorf(apicode.RunReportInput, "the reviewer report must name the commit bound to this launch")
		}
		return "", 0, nil, errReportStale
	}
	if a.Definition.Checking() && !a.Definition.Testing() && facts.Verdict == "" {
		return "", 0, nil, errorf(apicode.RunReportInput, "a review or acceptance task requires its verdict")
	}
	decision, serial := facts.Verdict, int64(0)
	if decision == "" {
		decision = "pass"
	}
	if a.Definition.Testing() {
		decision, serial = workflow.TestingDecision(placement.Repository, workflow.TestedHead(placement.Repository, placement.PullRequest, facts.Commit))
	}
	if !workflow.InputsCurrent(a) && decision == "pass" && !slices.ContainsFunc(workflow.FailureRounds, func(r workflowstore.TaskFailureRound) bool {
		return slices.Contains(r.Members, a.ID)
	}) {
		decision = "stale"
	}
	if decision != "fail" {
		return decision, serial, nil, nil
	}
	failed, valid := workflowstore.TaskFailureTargets(workflow, a, facts.FailedTasks)
	if !valid {
		return "", 0, nil, errorf(apicode.RunReportInput, "the failing task must name the attested tasks it failed")
	}
	return decision, serial, failed, nil
}

type taskReportWrite struct {
	workflow   *workflowstore.TaskWorkflow
	attempt    *workflowstore.TaskAttempt
	decision   string
	serial     int64
	failed     []string
	historical bool
}

func taskReportFor(write *runReportWrite, launch workflowstore.RunLaunch, facts report.Facts) (*taskReportWrite, error) {
	ctx := write.request.Context()
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, write.tx, write.issue)
	if err != nil {
		return nil, err
	}
	a := workflow.Attempt(write.run)
	if a == nil || launch.Session == "" {
		return nil, errReportStale
	}
	slot := workflow.Slot(a.TaskKey)
	historical := launch.Retired || !workflow.Open || slot != nil && (slot.ClosedAt != nil || slot.Cancelled)
	if !historical && (!a.Current || a.LatestLaunch() == nil || a.LatestLaunch().Number != launch.Number) {
		return nil, errReportStale
	}
	if !historical {
		if err := requireTaskArchitect(ctx, write.tx, write.issue, launch.Session, a.Definition); err != nil {
			return nil, err
		}
	}
	if refused := report.ValidateRating(a.Definition.Role == "retro", facts); refused != nil {
		return nil, errorf(apicode.RunReportInput, "%s", refused.Message)
	}
	if strings.TrimSpace(facts.Summary) == "" {
		return nil, errorf(apicode.RunReportInput, "summary is required")
	}
	if phase := report.HandoffPhase(a.Definition.Role); facts.Body == "" && phase != "" || facts.Body != "" && phase == "" {
		return nil, errorf(apicode.RunReportInput, "the task report's handoff body does not match its role")
	}
	if facts.Body != "" {
		if refusal := report.ValidateBody(facts.Body); refusal != nil {
			return nil, errorf(apicode.RunReportInput, "%s", refusal.Message)
		}
	}
	decision, serial, failed, err := taskReportDecision(workflow, a, launch.Placement, facts, historical)
	if err != nil {
		return nil, err
	}
	return &taskReportWrite{workflow: workflow, attempt: a, decision: decision, serial: serial, failed: failed, historical: historical}, nil
}

func (s *server) historicalTaskReport(write *runReportWrite, launch workflowstore.RunLaunch, input report.Submission, task *taskReportWrite, afterReceipt string, author model.Actor) (report.Receipt, error) {
	ctx := write.request.Context()
	if existing := task.attempt.Report; existing != nil && existing.Launch == input.Launch {
		return report.Receipt{}, errReportHeld
	}
	receipt := report.Receipt{Issue: write.issue, Run: write.run, Launch: input.Launch, Session: launch.Session, Status: report.Historical, Facts: input.Facts}
	id, err := workflowstore.InsertHistoricalRunReport(ctx, write.tx, receipt, afterReceipt)
	if err != nil {
		return report.Receipt{}, err
	}
	receipt.ID = id
	if task.decision == "fail" {
		for _, id := range task.failed {
			if a := task.workflow.Attempt(id); a != nil && a.Delivered {
				if _, err := write.tx.Exec(ctx, `insert into workflow_task_defects (issue_key, attempt, receipt)
					values ($1, $2, $3) on conflict do nothing`, write.issue, id, receipt.ID); err != nil {
					return report.Receipt{}, err
				}
			}
		}
	}
	event, err := s.appendEvent(ctx, write.tx, issueOwner(write.issue).event(
		report.TaskChangedEvent, author, report.TaskChanged{Task: task.attempt.Task}))
	if err != nil {
		return report.Receipt{}, err
	}
	write.events = append(write.events, event)
	return receipt, bindRequestKeyRecovery(ctx, write.tx, runReportRecovery{Receipt: receipt.ID})
}

func requireTaskArchitect(ctx context.Context, q store.Queryer, issue, session string, task workflowstore.PlanTask) error {
	if task.Role != "acceptance" && task.Agent != "owner" {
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
