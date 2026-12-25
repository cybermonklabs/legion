package api

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type issueWorkflowSnapshot struct {
	*workflowstore.TaskWorkflow
	workflowIssueFacts
	Plan                   *model.PlanRecord               `json:"plan"`
	People                 workflowstore.WorkflowPeople    `json:"people"`
	Asks                   []workflowIssueAsk              `json:"asks" nullable:"false"`
	Approval               workflowApprovalBasis           `json:"approval" required:"true"`
	OpeningPullRequest     *report.ResultPullRequest       `json:"opening_pull_request" nullable:"true"`
	OpeningGitHubReference *workflowOpeningGitHubReference `json:"opening_github_reference,omitempty"`
}

type workflowOpeningGitHubReference struct {
	report.ResultPullRequest
	Kind string `json:"kind,omitempty"`
}

func (s *server) getIssueWorkflow(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.requireAuthenticated(w, r) || !s.requireIssueV2(w, r, key) {
		return
	}
	caller, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	answer, err := s.readIssueWorkflowFor(r.Context(), key, &caller)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer.TaskWorkflow.Tasks = answer.TaskWorkflow.VisibleTaskSlots()
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) readIssueWorkflow(ctx context.Context, key string) (answer issueWorkflowSnapshot, err error) {
	return s.readIssueWorkflowFor(ctx, key, nil)
}

func (s *server) readIssueWorkflowFor(ctx context.Context, key string, caller *model.Actor) (answer issueWorkflowSnapshot, err error) {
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
		opening, isPull, err := readOpeningGitHubReference(ctx, tx, key)
		if err != nil {
			return err
		}
		if opening != nil {
			answer.OpeningGitHubReference = &workflowOpeningGitHubReference{ResultPullRequest: *opening}
			if isPull {
				answer.OpeningGitHubReference.Kind = "pull_request"
				answer.OpeningPullRequest = opening
			}
		}
		if workflow.Plan != nil {
			plan := planRecord(*workflow.Plan)
			answer.Plan = &plan
		}
		answer.workflowIssueFacts, err = readWorkflowIssueFacts(ctx, tx, workflow)
		if err != nil {
			return err
		}
		if caller != nil {
			answer.Approval, err = readWorkflowApproval(ctx, tx, key)
			if err != nil {
				return err
			}
			answer.People, err = readWorkflowPeopleFor(ctx, tx, key, *caller)
			if err != nil {
				return err
			}
			answer.Asks = workflowIssueAsks(answer.People)
			waits, err := workflow.TaskWaits(ctx, tx)
			if err != nil {
				return err
			}
			for _, wait := range waits {
				answer.People.Waits = append(answer.People.Waits, workflowstore.WorkflowWait{
					ID: wait.ID, TaskKey: &wait.Task, Attempt: &wait.Attempt,
					Current: wait.Current, TaskWait: &wait,
				})
			}
		}
		return nil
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
	err = s.authorizeTaskLaunch(r.Context(), target, number, v2Query[taskLaunchQuery](r).Task, writer, r.Header)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, taskLaunchEligibility{Eligible: true})
}

func (s *server) authorizeTaskLaunch(ctx context.Context, target runReportTarget, number int64, task string, writer issueWriter, headers http.Header) error {
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	return pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, target.issue)
		if err != nil {
			return err
		}
		attempt := workflow.Attempt(target.run)
		slot, _ := workflow.MatchTask(task)
		if attempt == nil || slot == nil || attempt.TaskKey != slot.Key {
			return errReportMissing
		}
		latest := attempt.LatestLaunch()
		if slot.Attempt != attempt.ID || slot.Cancelled || slot.ClosedAt != nil || attempt.Report != nil ||
			latest == nil || latest.Number != number || latest.Retired || (!workflow.Open && !workflow.HeldRetro(attempt)) {
			return errReportStale
		}
		return authorizeTaskLaunchSession(ctx, tx, target, number, writer, attempt, latest, slot.LaunchReady, headers)
	})
}

func authorizeTaskLaunchSession(ctx context.Context, tx pgx.Tx, target runReportTarget, number int64, writer issueWriter, attempt *workflowstore.TaskAttempt, latest *workflowstore.AttemptLaunch, ready bool, headers http.Header) error {
	session := headers.Get("X-Dispatch-Task-Session")
	team := headers.Get("X-Dispatch-Task-Team")
	binding := headers.Get("X-Dispatch-Task-Binding")
	if session == "" && team == "" && binding == "" {
		if latest.Session == "" || latest.Session != writer.caller.ID {
			return errReportSession
		}
		return nil
	}
	if !ready {
		return errReportStale
	}
	if !writer.provesProjectDaemon(attempt.TeamProject) || team == "" || attempt.TeamRun != team ||
		session == "" || latest.Session != session || binding == "" {
		return errReportSession
	}
	launch, err := workflowstore.ReadTaskLaunch(ctx, tx, target.issue, attempt.ID, number)
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare([]byte(launch.BindingID), []byte(binding)) != 1 {
		return errReportSession
	}
	return nil
}

type taskLaunchHead struct {
	repository string
	revision   string
}

func (s *server) prepareTaskLaunchHead(write *runReportWrite) error {
	input := v2Body[report.Binding](write.request)
	if input.TeamRun == "" || input.Revision != "" || input.PullRequest != 0 {
		return nil
	}
	team, err := runReportUUID("team_run", input.TeamRun)
	if err != nil {
		return err
	}
	if _, err := runReportUUID("binding_id", input.BindingID); err != nil {
		return err
	}
	number, err := runReportLaunchNumber(write.request)
	if err != nil {
		return err
	}
	ctx := write.request.Context()
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	repository := ""
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, write.issue)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		attempt := workflow.Attempt(write.run)
		if !write.writer.provesProjectDaemon(workflow.Project) || attempt == nil ||
			attempt.TeamRun != team || attempt.TeamProject != write.writer.callerProject ||
			attempt.Definition.Workspace == nil || *attempt.Definition.Workspace == "issue" ||
			attempt.Definition.PullRequest != 0 || retainedTaskLaunch(attempt, number) != nil ||
			attempt.LatestLaunch() == nil && number != 1 {
			return nil
		}
		slot := workflow.Slot(attempt.TaskKey)
		if slot == nil || slot.ReadinessRevision != input.ReadinessRevision || !workflow.LaunchAllowed(attempt) {
			return nil
		}
		opening, err := taskLaunchOpeningPull(ctx, tx, workflow, attempt)
		if err != nil || opening != nil {
			return err
		}
		repository, err = taskLaunchRepository(workflow, attempt.Definition, input.Repository)
		return err
	})
	if err != nil || repository == "" {
		return err
	}
	owner, name, err := refs.SplitGitHubRepo(repository)
	if err != nil {
		return errorf(apicode.RunReportInput, "the placement repository must name a GitHub repository")
	}
	client := s.deps.GitHub
	token, err := client.RepositoryToken(ctx, owner, name)
	if err != nil {
		return errorf(apicode.RunReportInput, "cannot read the default branch of %s", repository)
	}
	repo, err := client.Repository(ctx, token, owner, name)
	if err != nil {
		return errorf(apicode.RunReportInput, "cannot read the default branch of %s", repository)
	}
	revision, err := client.Branch(ctx, token, owner, name, repo.DefaultBranch)
	if err != nil {
		return errorf(apicode.RunReportInput, "cannot read the head of %s's default branch", repository)
	}
	write.defaultHead = taskLaunchHead{repository: repository, revision: revision}
	return nil
}

func taskLaunchOpeningPull(ctx context.Context, q store.Queryer, workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt) (*report.ResultPullRequest, error) {
	plan, task := workflow.Plan, attempt.Definition
	check := task.Testing() || task.Role == "reviewer" || task.Role == "acceptance" || task.Type == "review" || task.Type == "reviewing"
	if plan == nil || plan.Source != "default" || attempt.PlanID != plan.ID || task.Repository != "" || task.PullRequest != 0 ||
		task.Type == "production" || !check ||
		slices.ContainsFunc(plan.Tasks, workflowstore.PlanTask.ProducesWork) {
		return nil, nil
	}
	reference, isPull, err := readOpeningGitHubReference(ctx, q, workflow.Issue)
	if !isPull {
		return nil, err
	}
	return reference, err
}

func retainedTaskLaunch(a *workflowstore.TaskAttempt, number int64) *workflowstore.AttemptLaunch {
	latest := a.LatestLaunch()
	if latest != nil && latest.Retired && latest.EndResult == report.CheckoutMismatch && number == latest.Number+1 {
		return nil
	}
	return latest
}

func taskLaunchRepository(workflow *workflowstore.TaskWorkflow, task workflowstore.PlanTask, requested string) (string, error) {
	if task.Repository != "" {
		if requested != "" && !strings.EqualFold(requested, task.Repository) {
			return "", errReportStale
		}
		return strings.ToLower(task.Repository), nil
	}
	if requested == "" && workflow.Repository != nil {
		return strings.ToLower(*workflow.Repository), nil
	}
	return strings.ToLower(requested), nil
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
	opening, err := taskLaunchOpeningPull(ctx, write.tx, workflow, a)
	if err != nil {
		return nil, err
	}
	placement, err := taskLaunchPlacement(workflow, a, input, number, opening, write.defaultHead)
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
	agent := workflowstore.TaskLaunchAgent(input, a.Definition)
	launch := workflowstore.RunLaunch{Run: a.ID, Number: number, BindingID: binding, Session: input.Session, AgentKey: agent,
		Placement: placement, ReadinessRevision: slot.ReadinessRevision}
	if err := workflow.ConfirmTaskLaunch(ctx, write.tx, a, launch); err != nil {
		return nil, taskWriteError(err)
	}
	return report.Confirmation{Placement: placement}, nil
}

func taskLaunchPlacement(workflow *workflowstore.TaskWorkflow, a *workflowstore.TaskAttempt, input report.Binding, number int64,
	opening *report.ResultPullRequest, defaultHead taskLaunchHead) (*report.Placement, error) {
	assigned := opening
	if a.Definition.PullRequest > 0 {
		assigned = &report.ResultPullRequest{Repository: a.Definition.Repository, Number: a.Definition.PullRequest}
	}
	delivery, production := workflow.ProductionMerge(a)
	if production {
		if delivery == nil {
			return nil, errReportStale
		}
		assigned = &report.ResultPullRequest{Repository: delivery.Repository, Number: delivery.Number}
	}
	var currentHead string
	if assigned != nil {
		pull := workflow.Pull(assigned.Repository, assigned.Number)
		if pull != nil && (pull.State == "open" || pull.State == "merged") {
			currentHead = pull.Head
		}
		if production {
			currentHead = delivery.Merge
		}
	}
	if latest := retainedTaskLaunch(a, number); latest != nil {
		p := latest.Placement
		if p == nil || input.Repository != "" && !strings.EqualFold(input.Repository, p.Repository) ||
			input.Revision != "" && input.Revision != p.Revision || input.PullRequest != 0 && input.PullRequest != p.PullRequest {
			return nil, errReportStale
		}
		active := !latest.Retired && latest.Number == number && latest.Session != "" && latest.Session == input.Session
		if assigned != nil && (p.PullRequest != assigned.Number || !strings.EqualFold(p.Repository, assigned.Repository) ||
			(production || !active) && (!commitid.Valid(currentHead) || p.Revision != currentHead)) {
			return nil, errReportStale
		}
		return p, nil
	}
	workspace := "issue"
	if a.Definition.Workspace != nil {
		workspace = *a.Definition.Workspace
	}
	repo, err := taskLaunchRepository(workflow, a.Definition, input.Repository)
	if err != nil {
		return nil, err
	}
	place := &report.Placement{Workspace: workspace, PlaceKey: workflow.Issue, Repository: repo,
		Revision: input.Revision, PullRequest: input.PullRequest}
	if assigned != nil {
		if input.Repository != "" && !strings.EqualFold(input.Repository, assigned.Repository) ||
			input.PullRequest != 0 && input.PullRequest != assigned.Number ||
			!commitid.Valid(currentHead) || input.Revision != "" && input.Revision != currentHead {
			return nil, errReportStale
		}
		place.Repository, place.PullRequest, place.Revision = strings.ToLower(assigned.Repository), assigned.Number, currentHead
	} else if pull := workflow.Pull(place.Repository, place.PullRequest); pull != nil {
		if place.Revision != "" && place.Revision != pull.Head {
			return nil, errReportStale
		}
		place.Revision = pull.Head
	}
	if workspace != "issue" {
		if place.Revision == "" && defaultHead.repository == place.Repository {
			place.Revision = defaultHead.revision
		}
		place.PlaceKey += "/" + a.TaskKey
	}
	if place.Revision != "" && !commitid.Valid(place.Revision) || place.PullRequest < 0 ||
		place.PullRequest > 0 && place.Repository == "" || workspace != "issue" && (place.Revision == "" || place.Repository == "") {
		return nil, errorf(apicode.RunReportInput, "the placement requires a valid repository, revision and pull request where applicable")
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
	if source, production := workflow.ProductionSource(a); production {
		if source == nil {
			return "", 0, nil, errReportStale
		}
		delivery := workflow.ReportedPull(source)
		if delivery == nil || placement.Revision != delivery.Merge || facts.Commit != delivery.Merge {
			return "", 0, nil, errReportStale
		}
		if facts.Verdict == "" {
			return "", 0, nil, errorf(apicode.RunReportInput, "the production check requires its verdict")
		}
		if facts.Verdict == "fail" {
			if len(facts.FailedTasks) != 0 && !slices.Equal(facts.FailedTasks, []string{source.Task}) {
				return "", 0, nil, errorf(apicode.RunReportInput, "the production check must name the task it checked")
			}
			return "fail", 0, []string{source.ID}, nil
		}
		return facts.Verdict, 0, nil, nil
	}
	role, roleType := a.Definition.Role, a.Definition.Type
	reviewing := role != "acceptance" && !a.Definition.Testing() &&
		(role == "reviewer" || roleType == "review" || roleType == "reviewing")
	if reviewing && placement.Revision != "" && facts.Commit == "" {
		return "", 0, nil, errorf(apicode.RunReportInput, "a review task requires the commit it reviewed")
	}
	checking := reviewing || a.Definition.Checking()
	if checking && !a.Definition.ProducesWork() && placement.Revision != "" && facts.Commit != "" && facts.Commit != placement.Revision {
		return "", 0, nil, errReportStale
	}
	if checking && !a.Definition.Testing() && facts.Verdict == "" {
		return "", 0, nil, errorf(apicode.RunReportInput, "a review or acceptance task requires its verdict")
	}
	decision, serial := facts.Verdict, int64(0)
	if decision == "" {
		decision = "pass"
	}
	if a.Definition.Testing() {
		decision, serial = workflow.TestingDecision(placement, facts.Commit, historical)
	}
	if !historical && decision == "pass" && !workflow.InputsCurrent(a) && !slices.ContainsFunc(workflow.FailureRounds, func(r workflowstore.TaskFailureRound) bool {
		return slices.Contains(r.Members, a.ID)
	}) {
		decision = "stale"
	}
	if decision != "fail" || workflow.HeldRetro(a) {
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
	latest := a.LatestLaunch()
	current := a.Current && latest != nil && latest.Number == launch.Number
	historical := launch.Retired || !workflow.Open && !(current && workflow.HeldRetro(a)) ||
		slot != nil && (slot.ClosedAt != nil || slot.Cancelled)
	if !historical && !current {
		return nil, errReportStale
	}
	if !historical {
		if err := requireTaskArchitect(ctx, write.tx, write.issue, launch.Session, a.Definition); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(facts.Summary) == "" {
		return nil, errorf(apicode.RunReportInput, "summary is required")
	}
	role := a.Definition.Role
	phase := report.HandoffPhase(role)
	if facts.Body == "" && phase != "" && role != "joiner" || facts.Body != "" && phase == "" {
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
	if task.decision == "waiting" && task.attempt.Definition.Testing() {
		if err := s.noticeUndecidedHistoricalTest(write, task.attempt, receipt, launch.Placement); err != nil {
			return report.Receipt{}, err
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

func (s *server) noticeUndecidedHistoricalTest(write *runReportWrite, attempt *workflowstore.TaskAttempt, receipt report.Receipt, placement *report.Placement) error {
	ctx := write.request.Context()
	var architect string
	err := write.tx.QueryRow(ctx, `select session from issue_role_session_holders
		where issue_key = $1 and role = 'architect' and daemon_proven
		order by works_step desc, recorded_at desc, session collate "C" desc limit 1`, write.issue).Scan(&architect)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	reason := "the report and launch identify no tested revision"
	if head := workflowstore.TestedHead(placement, receipt.Commit); head != "" {
		reason = fmt.Sprintf("the applicable check states at revision `%s` were inconclusive", head)
	}
	body := fmt.Sprintf("Dispatch kept tester report `%s` for task `%s` as history because %s. Dispatch will leave this report undecided.", receipt.ID, attempt.Task, reason)
	events, err := appendTaskNotices(ctx, write.tx, s.deps.Events, write.issue, []taskNoticeMessage{{session: architect, body: body}})
	write.events = append(write.events, events...)
	return err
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
