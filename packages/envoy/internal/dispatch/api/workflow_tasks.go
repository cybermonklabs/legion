package api

import (
	"cmp"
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
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type issueWorkflowSnapshot struct {
	*workflowstore.TaskWorkflow
	report.WorkflowIssueFacts
	Plan               *model.PlanRecord                `json:"plan"`
	People             workflowstore.WorkflowPeople     `json:"people"`
	Asks               []workflowIssueAsk               `json:"asks" nullable:"false"`
	Approval           workflowApprovalBasis            `json:"approval" required:"true"`
	OpeningPullRequest *report.ResultPullRequest        `json:"opening_pull_request" nullable:"true"`
	LegacyMergedPulls  []workflowstore.LegacyMergedPull `json:"legacy_merged_pulls,omitempty"`
}

type issueWorkflowRead struct {
	issueWorkflowSnapshot
	People workflowPeopleRead     `json:"people"`
	Asks   []workflowIssueAskRead `json:"asks" nullable:"false"`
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
	project, _, err := s.callerProject(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer, err := s.readIssueWorkflowFor(taskDependencyContext(r.Context(), project), key, &caller)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := issueWriter{actor: caller, credential: caller.Credential, callerProject: project}
	seen := referenceSeen(r.Context())
	visibleTeam := func(teamProject string) bool {
		return teamProject == answer.TaskWorkflow.Project || teamProject == project || seen(teamProject)
	}
	if err := answer.TaskWorkflow.ProjectNativeSteps(r.Context(), s.deps.Store.Pool, nil, visibleTeam); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !reader.provesProjectDaemon(answer.TaskWorkflow.Project) {
		answer.People.Waits = slices.DeleteFunc(answer.People.Waits, func(wait workflowstore.WorkflowWait) bool {
			if wait.TaskWait == nil {
				return false
			}
			attempt := answer.TaskWorkflow.Attempt(wait.TaskWait.Attempt)
			return attempt == nil || attempt.TeamProject != "" && !visibleTeam(attempt.TeamProject)
		})
		answer.TaskWorkflow.FilterTaskTeamIdentity(visibleTeam)
	}
	answer.TaskWorkflow.ExposeOutsideLaunchBindings(reader.provesProjectDaemon)
	if reader.provesProjectDaemon(answer.TaskWorkflow.Project) {
		for _, slot := range answer.TaskWorkflow.Tasks {
			if slot.Scheduling != nil && slot.Scheduling.Generated != nil && slot.Attempt == "" && !slot.Ready && slot.ClosedAt == nil {
				answer.DormantGenerated = append(answer.DormantGenerated, slot)
			}
		}
	} else if !reader.provesProjectDaemon(project) {
		for i := range answer.TaskWorkflow.Tasks {
			answer.TaskWorkflow.Tasks[i].Scheduling = nil
		}
	}
	answer.TaskWorkflow.Tasks = answer.TaskWorkflow.VisibleTaskSlots()
	if wantsDisplayTrees(r) {
		trees := builtDisplayTrees(true)
		read := issueWorkflowRead{
			issueWorkflowSnapshot: answer,
			People:                newWorkflowPeopleRead(answer.People, trees),
			Asks:                  make([]workflowIssueAskRead, len(answer.Asks)),
		}
		for index, ask := range answer.Asks {
			if wait := ask.Wait; wait != nil {
				read.Asks[index].Wait = &workflowIssueWaitRead{
					workflowIssueWait: *wait,
					Answer:            newAskAnswerWithTree(wait.Answer, trees),
				}
			}
		}
		trees.resolve()
		// workflowIssueAsks keeps the same ask rows in the same order and adds their waits.
		for index := range read.Asks {
			read.Asks[index].workflowAskRead = read.People.Asks[index]
		}
		WriteJSON(w, http.StatusOK, read)
		return
	}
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
		if caller != nil && caller.Kind == "session" && caller.Proven {
			workflow.ProjectTaskScheduling()
		}
		if err := applyTaskApprovalReadiness(ctx, tx, workflow); err != nil {
			return err
		}
		if err := workflow.FilterTaskDependencyEvidence(ctx, tx); err != nil {
			return err
		}
		answer.TaskWorkflow = workflow
		answer.OpeningPullRequest = workflow.OpeningGitHubReference.PullRequest()
		if workflow.Plan != nil {
			plan := planRecord(*workflow.Plan)
			answer.Plan = &plan
		}
		answer.WorkflowIssueFacts, err = readWorkflowIssueFacts(ctx, tx, workflow)
		if err != nil {
			return err
		}
		if caller != nil {
			if caller.Kind == "session" && caller.Proven {
				answer.LegacyMergedPulls, err = workflow.ReadLegacyMergedPulls(ctx, tx, caller.ID)
				if err != nil {
					return err
				}
			}
			if err := workflow.ProjectPriorMergeURLs(ctx, tx); err != nil {
				return err
			}
			if err := workflow.ProjectReviewChecks(ctx, tx, readReviewCIEvidence); err != nil {
				return err
			}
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
			waitsOnChecks, err := workflow.IssueCheckWaits(ctx, tx, nil)
			if err != nil {
				return err
			}
			for _, held := range waitsOnChecks {
				if provesIssueDaemon(caller.Credential, key) || workflowPeopleSession(*caller) != "" && caller.ID == held.CurrentSession {
					answer.People.Waits = append(answer.People.Waits, issueCheckWaitView(held))
				}
			}
		}
		return nil
	})
	return answer, err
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

// A take may acquire the executing issue's native plan in the same transaction.
type taskGrantWithNativePlan struct{ workflowstore.TaskGrant }

func (s *server) mutateTask(w http.ResponseWriter, r *http.Request, teamIssue string, personAllowed bool, run func(context.Context, pgx.Tx, issueWriter, *workflowstore.TaskWorkflow, string) (any, bool, error)) {
	s.mutateTaskGraph(w, r, teamIssue, personAllowed, false, run)
}

func (s *server) mutateTaskGraph(w http.ResponseWriter, r *http.Request, teamIssue string, personAllowed, graphWrite bool, run func(context.Context, pgx.Tx, issueWriter, *workflowstore.TaskWorkflow, string) (any, bool, error)) {
	writer, err := s.requestWriter(r, nil)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if !writer.provesProjectDaemon(writer.callerProject) && !(personAllowed && writer.credential.IsPerson()) {
		s.writeHandlerError(w, r, errReportDaemon)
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
	if teamIssue != "" && teamIssue != key && legionProjectOf(teamIssue) != writer.callerProject {
		s.writeHandlerError(w, r, errorf(apicode.RunReportForbidden, "the executing daemon must name its own team's issue"))
		return
	}
	lock := store.LockDeliveryEvidence
	if graphWrite {
		lock = lockDeploymentIssueDependencies
	}
	if err := lock(ctx, tx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	retry, _ := ctx.Value(taskRetryKey{}).(bool)
	workflow, err := readTaskGraphForWrite(ctx, tx, writer, key, teamIssue, retry)
	if errors.Is(err, pgx.ErrNoRows) {
		err = errorf(apicode.IssueNotFound, "issue not found")
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	taskKey := r.PathValue("task")
	effect := tx
	if retry {
		effect, err = tx.Begin(ctx)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	answer, changed, err := run(ctx, effect, writer, workflow, taskKey)
	if err != nil {
		if retry {
			if refusal, status := taskRetryRefusal(r, err); refusal != nil {
				if rollbackErr := effect.Rollback(ctx); rollbackErr != nil {
					s.writeHandlerError(w, r, rollbackErr)
					return
				}
				receipt := taskRetryRecovery{Issue: key, Project: writer.callerProject, Status: status, Refusal: refusal}
				if err := bindRequestKeyRecovery(ctx, tx, receipt); err != nil {
					s.writeHandlerError(w, r, err)
					return
				}
				if err := tx.Commit(ctx); err != nil {
					s.writeHandlerError(w, r, err)
					return
				}
				writeTaskRetry(w, receipt)
				return
			}
		}
		s.writeHandlerError(w, r, taskWriteError(err))
		return
	}
	if retry {
		if err := effect.Commit(ctx); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	var appending []model.Event
	if changed {
		changedTask := taskKey
		if slot, _ := workflow.MatchTask(taskKey); slot != nil {
			changedTask = slot.ID
		}
		event, err := s.deps.Events.Append(ctx, tx, issueOwner(key).event(report.TaskChangedEvent, writer.actor, report.TaskChanged{Task: changedTask}))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		appending = append(appending, event)
	}
	if take, ok := answer.(taskGrantWithNativePlan); ok {
		event, err := s.deps.Events.Append(ctx, tx, issueOwner(teamIssue).event(report.TaskChangedEvent, writer.actor,
			report.TaskChanged{Task: workflowstore.PlanningTaskKey}))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		appending = append(appending, event)
		answer = take.TaskGrant
	}
	if retry {
		grant, ok := answer.(report.TaskGrant)
		if !ok {
			s.writeHandlerError(w, r, errors.New("task retry returned no grant"))
			return
		}
		receipt := taskRetryRecovery{Issue: key, Project: writer.callerProject, Status: http.StatusOK, Grant: &grant,
			EventIDs: make([]int64, 0, len(appending))}
		for _, event := range appending {
			receipt.EventIDs = append(receipt.EventIDs, event.ID)
		}
		if err := bindRequestKeyRecovery(ctx, tx, receipt); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(ctx, appending...)
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) takeTask(w http.ResponseWriter, r *http.Request) {
	input := v2Body[report.TaskTake](r)
	if input.Retry != nil {
		var err error
		r, err = validateTaskRetryRequest(r, input)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	} else if _, keyed := r.Context().Value(requestKeyClaimKey{}).(requestKeyClaim); keyed {
		s.writeHandlerError(w, r, errorf(undeclaredKeyRefusal.Code, "only a task retry accepts an Idempotency-Key"))
		return
	}
	requireArchitectSession := s.requiresOutsideTaskArchitectSession(r)
	s.mutateTask(w, r, input.TeamIssue, false, func(ctx context.Context, tx pgx.Tx, writer issueWriter, workflow *workflowstore.TaskWorkflow, task string) (any, bool, error) {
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
		slot, definition := workflow.MatchTask(task)
		if slot == nil || definition == nil || slot.Key != definition.TaskKey() {
			return nil, false, workflowstore.ErrTaskMissing
		}
		if input.HeldAttempt != "" {
			grant, err := observeOutsideTaskGrant(ctx, tx, writer, workflow, slot, input, requireArchitectSession)
			return grant, false, err
		}
		var authority workflowstore.TaskAuthority
		var tookNativePlan bool
		held := workflow.Attempt(slot.Attempt)
		if held != nil && workflow.RevokedByFold(held) {
			return nil, false, workflowstore.ErrTaskStale
		}
		if input.Retry != nil {
			if held == nil || held.ID != input.Retry.Attempt || held.TeamRun != input.TeamRun {
				return nil, false, workflowstore.ErrTaskStale
			}
			teamIssue := cmp.Or(input.TeamIssue, workflow.Issue)
			architect, err := currentTaskArchitect(ctx, tx, teamIssue)
			if err != nil {
				return nil, false, err
			}
			if architect == "" || architect != input.ArchitectSession {
				return nil, false, errorf(apicode.RunReportForbidden, "the retry needs the current team architect's session")
			}
		}
		if !workflow.Open && workflow.HeldRetro(held) && held.TeamIssue == workflow.Issue &&
			(input.TeamIssue == "" || input.TeamIssue == workflow.Issue) && input.Capability == nil &&
			writer.provesProjectDaemon(held.TeamProject) {
			authority, err = held.Authority, requireCurrentTaskLaunchTeam(ctx, tx, workflow, held)
		} else {
			authority, err = authorizeTaskTake(ctx, tx, writer, workflow, *definition, input, &tookNativePlan, requireArchitectSession)
		}
		if err != nil {
			return nil, false, err
		}
		grant, changed, err := workflow.Take(ctx, tx, task, writer.callerProject, input, authority, func() error {
			if !workflow.Open && held != nil && held.TeamIssue != "" && held.TeamIssue != workflow.Issue {
				// A closed source can recover a saved outside grant on its executing issue.
				if latest := held.LatestLaunch(); latest != nil {
					target := runReportTarget{issue: workflow.Issue, run: held.ID}
					if err := requireUnstoppedTaskLaunch(ctx, tx, target, latest.Number, held.TeamIssue); err != nil {
						return err
					}
				}
			}
			if err := requireTaskSourceApproval(ctx, tx, workflow, *definition); err != nil {
				return err
			}
			return requireFleetSharesTaskNeeds(ctx, tx, workflow.Issue, *definition)
		})
		if err == nil && tookNativePlan {
			if !changed {
				return nil, false, workflowstore.ErrTaskStale
			}
			return taskGrantWithNativePlan{grant}, true, nil
		}
		return grant, changed, err
	})
}

func observeOutsideTaskGrant(ctx context.Context, tx pgx.Tx, writer issueWriter, workflow *workflowstore.TaskWorkflow, slot *workflowstore.TaskSlot, input workflowstore.TaskTake, requireArchitectSession bool) (workflowstore.TaskGrant, error) {
	if input.TeamIssue == "" || input.TeamIssue == workflow.Issue {
		return workflowstore.TaskGrant{}, errorf(apicode.RunReportInput, "held_attempt requires an outside team")
	}
	id, err := runReportUUID("held_attempt", input.HeldAttempt)
	if err != nil {
		return workflowstore.TaskGrant{}, err
	}
	plan, err := authorizedOutsideTeamPlan(ctx, tx, input, writer.callerProject, requireArchitectSession)
	if err != nil {
		return workflowstore.TaskGrant{}, err
	}
	attempt := workflow.Attempt(slot.Attempt)
	if plan == "" || !workflow.Open || slot.Ready || slot.ClosedAt != nil || slot.Cancelled || attempt == nil || !attempt.Current || attempt.ID != id ||
		attempt.TeamProject != writer.callerProject || attempt.TeamIssue != input.TeamIssue || attempt.TeamRun != input.TeamRun ||
		attempt.Authority.TeamPlanAttempt != plan {
		return workflowstore.TaskGrant{}, workflowstore.ErrTaskStale
	}
	if !workflow.OutsideGrantRecoverable(attempt) {
		return workflowstore.TaskGrant{}, workflowstore.ErrTaskStale
	}
	if err := requireTaskLaunchSourceApproval(ctx, tx, workflow, slot, attempt); err != nil {
		return workflowstore.TaskGrant{}, err
	}
	return workflowstore.TaskGrant{Task: slot.Key, Attempt: attempt.ID, TeamRun: attempt.TeamRun}, nil
}

func heldTaskRelease(writer issueWriter, workflow *workflowstore.TaskWorkflow, task, team string) (*workflowstore.TaskSlot, error) {
	slot, plan := workflow.MatchTask(task)
	if slot == nil || plan == nil || slot.Key != plan.TaskKey() {
		return nil, workflowstore.ErrTaskMissing
	}
	if slot.Attempt == "" && slot.ClosedAt != nil {
		return nil, workflowstore.ErrTaskStale
	}
	owner := workflow.ReleaseOwner(slot)
	if owner == nil || owner.TeamRun != team || !writer.credential.IsPerson() && !writer.provesProjectDaemon(owner.TeamProject) {
		return nil, workflowstore.ErrTaskStale
	}
	return slot, nil
}

func untakenTaskRelease(writer issueWriter, workflow *workflowstore.TaskWorkflow, task string) (*workflowstore.TaskSlot, error) {
	if !writer.credential.IsPerson() && !writer.provesProjectDaemon(workflow.Project) {
		return nil, errReportDaemon
	}
	slot := workflow.SelectedTaskSlot(task)
	if slot == nil {
		return nil, workflowstore.ErrTaskMissing
	}
	if slot.Attempt != "" {
		return nil, workflowstore.ErrTaskStale
	}
	return slot, nil
}

func (s *server) closeTask(w http.ResponseWriter, r *http.Request) {
	s.closeTaskRelease(w, r, v2Body[report.TaskCloseInput](r), false, nil)
}

func (s *server) stopTaskRelease(w http.ResponseWriter, r *http.Request) {
	s.closeTaskRelease(w, r, v2Body[report.TaskCloseInput](r), true, nil)
}

func (s *server) closeTaskRelease(w http.ResponseWriter, r *http.Request, input report.TaskCloseInput, stopTask bool, close func(context.Context, pgx.Tx, *workflowstore.TaskWorkflow, *workflowstore.TaskSlot, string) (report.TaskRelease, bool, error)) {
	if close == nil {
		close = func(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, slot *workflowstore.TaskSlot, release string) (report.TaskRelease, bool, error) {
			return workflow.CloseTask(ctx, tx, slot, release, stopTask && slot.Attempt != "")
		}
	}
	s.mutateTask(w, r, "", !stopTask, func(ctx context.Context, tx pgx.Tx, writer issueWriter, workflow *workflowstore.TaskWorkflow, task string) (any, bool, error) {
		if stopTask && input.ReleaseID != "" {
			return nil, false, errorf(apicode.RunReportInput, "a direct task stop must omit release_id")
		}
		var release string
		if input.ReleaseID != "" {
			if !writer.provesProjectDaemon(writer.callerProject) {
				return nil, false, errReportDaemon
			}
			var err error
			release, err = runReportUUID("release_id", input.ReleaseID)
			if err != nil {
				return nil, false, err
			}
		}
		if input.TeamRun == "" && input.Attempt == "" {
			if release != "" {
				return nil, false, errorf(apicode.RunReportInput, "release_id requires a held task attempt")
			}
			slot, err := untakenTaskRelease(writer, workflow, task)
			if err != nil {
				return nil, false, err
			}
			return close(ctx, tx, workflow, slot, "")
		}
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
		closed, changed, err := close(ctx, tx, workflow, slot, release)
		if err == nil && closed.ClosedAt != nil && writer.credential.IsPerson() {
			closed.StopProofLaunches = workflow.TaskStopProofLaunches(closed)
		}
		return closed, changed, err
	})
}

func (s *server) openTask(w http.ResponseWriter, r *http.Request) {
	s.mutateTask(w, r, "", true, func(ctx context.Context, tx pgx.Tx, writer issueWriter, workflow *workflowstore.TaskWorkflow, task string) (any, bool, error) {
		input := v2Body[report.TaskOpenInput](r)
		team := ""
		if input.TeamRun != "" {
			var err error
			team, err = runReportUUID("team_run", input.TeamRun)
			if err != nil {
				return nil, false, err
			}
		}
		release, err := runReportUUID("release_id", input.ReleaseID)
		if err != nil {
			return nil, false, err
		}
		if team == "" {
			if input.VerifiedTeamStop {
				return nil, false, errorf(apicode.RunReportInput, "verified_team_stop requires a held task")
			}
			slot, err := untakenTaskRelease(writer, workflow, task)
			if err != nil {
				return nil, false, err
			}
			return workflow.OpenTask(ctx, tx, slot, release, input.Ended, false)
		}
		slot, err := heldTaskRelease(writer, workflow, task, team)
		if err != nil {
			return nil, false, err
		}
		person := writer.credential.IsPerson()
		if input.VerifiedTeamStop && !person ||
			slot.ClosedAt != nil && person && !input.VerifiedTeamStop {
			return nil, false, errorf(apicode.RunReportConflict, "a person must verify the executing daemon and the task processes have stopped before attesting a release")
		}
		return workflow.OpenTask(ctx, tx, slot, release, input.Ended, input.VerifiedTeamStop)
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
	err = s.authorizeTaskLaunch(r.Context(), target, number, v2Query[report.TaskLaunchQuery](r).Task, writer, r.Header)
	if errors.Is(err, pgx.ErrNoRows) {
		err = errorf(apicode.IssueNotFound, "issue not found")
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, report.TaskLaunchEligibility{Eligible: true})
}

func (s *server) authorizeTaskLaunch(ctx context.Context, target runReportTarget, number int64, task string, writer issueWriter, headers http.Header) error {
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	ctx = taskDependencyContext(ctx, writer.callerProject)
	return pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := taskSourceScope(ctx, tx, writer, target.issue); err != nil {
			return err
		}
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
		retainedOutside := workflow.RetainsOutsideLaunch(attempt, number)
		if slot.Attempt != attempt.ID || slot.Cancelled || slot.ClosedAt != nil || !attempt.Current || workflow.RevokedByFold(attempt) || attempt.Report != nil ||
			latest == nil || latest.Number != number || latest.Retired || latest.ScopeEndedAt != nil ||
			!workflow.Open && !workflow.HeldRetro(attempt) && !retainedOutside {
			return errReportStale
		}
		ready := slot.LaunchReady || workflow.RetainedOutsideLaunchReady(attempt, number)
		if err := authorizeTaskLaunchSession(ctx, tx, target, number, writer, attempt, latest, ready, headers); err != nil {
			return err
		}
		if err := requireCurrentTaskLaunchTeam(ctx, tx, workflow, attempt); err != nil {
			return err
		}
		teamIssue := attempt.TeamIssue
		if teamIssue == "" {
			teamIssue = target.issue
		}
		return requireUnstoppedTaskLaunch(ctx, tx, target, number, teamIssue)
	})
}

func requireUnstoppedTaskLaunch(ctx context.Context, tx pgx.Tx, target runReportTarget, number int64, teamIssue string) error {
	var eligible bool
	err := tx.QueryRow(ctx, `
		with lifecycle as (
			select id, seq, stops_work from workflow_task_issue_lifecycle where issue_key = $4
			union all
			select id, seq, true from events where issue_key = $4 and
				(type = 'issue.stopped' or type = 'issue.closed' and payload #>> '{close,disposition}' = 'cancelled')
		)
		select (team.closed_at is not null or coalesce((select not stops_work from lifecycle order by seq desc limit 1), true))
			and (l.launch is null or (l.team_lifecycle_event_id is not null
				and not exists (select 1 from lifecycle where stops_work and id > l.team_lifecycle_event_id)))
		from issues team left join workflow_run_launches l on l.issue_key = $1 and l.run_id = $2 and l.launch = $3
		where team.key = $4`,
		target.issue, target.run, number, teamIssue).Scan(&eligible)
	if err != nil {
		return err
	}
	if !eligible {
		return errReportStale
	}
	return nil
}

func authorizeTaskLaunchSession(ctx context.Context, tx pgx.Tx, target runReportTarget, number int64, writer issueWriter,
	attempt *workflowstore.TaskAttempt, latest *workflowstore.AttemptLaunch, launchReady bool, headers http.Header) error {
	session := headers.Get("X-Dispatch-Task-Session")
	team := headers.Get("X-Dispatch-Task-Team")
	binding := headers.Get("X-Dispatch-Task-Binding")
	if attempt.TeamIssue != "" && writer.callerProject != attempt.TeamProject {
		return errReportSession
	}
	if session == "" && team == "" && binding == "" {
		// The bound worker can still receive a notice that its inputs changed.
		if latest.Session == "" || latest.Session != writer.caller.ID {
			return errReportSession
		}
		return nil
	}
	if !writer.provesProjectDaemon(attempt.TeamProject) || team == "" || attempt.TeamRun != team ||
		session == "" || latest.Session != session || binding == "" {
		return errReportSession
	}
	if !launchReady {
		return errReportStale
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
	ctx := taskDependencyContext(write.request.Context(), write.writer.callerProject)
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
		if err := taskSourceScope(ctx, tx, write.writer, write.issue); err != nil {
			return err
		}
		attempt := workflow.Attempt(write.run)
		if attempt == nil || attempt.TeamRun != team || !write.writer.provesProjectDaemon(attempt.TeamProject) ||
			attempt.Definition.Workspace == nil || *attempt.Definition.Workspace == "issue" ||
			attempt.Definition.PullRequest != 0 || retainedTaskLaunch(attempt, number) != nil ||
			attempt.LatestLaunch() == nil && number != 1 {
			return nil
		}
		slot := workflow.Slot(attempt.TaskKey)
		if slot == nil || slot.ReadinessRevision != input.ReadinessRevision || !workflow.LaunchAllowed(attempt) {
			return nil
		}
		if taskLaunchOpeningPull(workflow, attempt) != nil {
			return nil
		}
		if err := requireCurrentTaskLaunchTeam(ctx, tx, workflow, attempt); err != nil {
			return err
		}
		if err := requireTaskLaunchSourceApproval(ctx, tx, workflow, slot, attempt); err != nil {
			return err
		}
		requested, err := taskLaunchCapabilityRepository(workflow, attempt, input.Repository)
		if err != nil {
			return err
		}
		repository, err = taskLaunchRepository(workflow, workflowstore.PlanTask(attempt.Definition), requested)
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

func taskLaunchOpeningPull(workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt) *report.ResultPullRequest {
	plan, task := workflow.Plan, workflowstore.PlanTask(attempt.Definition)
	check := task.Testing() || task.Role == "reviewer" || task.Role == "acceptance" || task.Type == "review" || task.Type == "reviewing"
	if plan == nil || plan.Source != "default" || attempt.PlanID != plan.ID || task.Type == "production" || !check ||
		slices.ContainsFunc(plan.Tasks, workflowstore.PlanTask.ProducesWork) {
		return nil
	}
	if reference := workflow.OpeningGitHubReference.PullRequest(); reference != nil {
		if task.PullRequest > 0 && task.PullRequest != reference.Number ||
			task.Repository != "" && !strings.EqualFold(task.Repository, reference.Repository) {
			return nil
		}
		return reference
	}
	if task.PullRequest > 0 || task.Repository != "" {
		return nil
	}
	if pull := workflow.OpeningTaskPull(); pull != nil {
		return &report.ResultPullRequest{Repository: pull.Repository, Number: pull.Number}
	}
	return nil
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

func taskLaunchCapabilityRepository(workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt, requested string) (string, error) {
	capability := attempt.Authority.Capability
	if capability == nil {
		return requested, nil
	}
	_, task := workflow.MatchTask(attempt.TaskKey)
	if task == nil || task.TaskKey() != attempt.TaskKey || task.Role != capability.Role ||
		!strings.EqualFold(taskSourceRepository(workflow, *task), capability.Repository) ||
		requested != "" && !strings.EqualFold(requested, capability.Repository) {
		return "", errReportStale
	}
	return capability.Repository, nil
}

func requireCurrentTaskLaunchTeam(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt) error {
	if !workflow.Open && workflow.HeldRetro(attempt) && attempt.TeamIssue == workflow.Issue {
		held := workflow.Attempt(workflow.PlanCustody.Attempt)
		if held == nil || !held.Current || held.ID != attempt.Authority.TeamPlanAttempt ||
			held.TeamProject != attempt.TeamProject || held.TeamRun != attempt.TeamRun {
			return errReportStale
		}
		return nil
	}
	return taskAttemptTeamCurrent(ctx, tx, workflow.Issue, attempt)
}

func requireTaskLaunchSourceApproval(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow,
	slot *workflowstore.TaskSlot, attempt *workflowstore.TaskAttempt,
) error {
	approval := workflowstore.PlanTask(attempt.Definition)
	if !approval.RequiresSourceApproval() {
		return nil
	}
	task := workflow.PlanTask(slot.ID)
	if slot.Attempt != attempt.ID || task == nil || task.TaskKey() != attempt.TaskKey {
		return errReportStale
	}
	approval.ID = task.ID
	return requireTaskSourceApproval(ctx, tx, workflow, approval)
}

func (s *server) bindTaskLaunch(write *runReportWrite, input report.Binding, number int64, binding string) (any, error) {
	ctx := taskDependencyContext(write.request.Context(), write.writer.callerProject)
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
	if !write.writer.provesProjectDaemon(a.TeamProject) {
		return nil, errReportDaemon
	}
	if a.TeamRun != team || !a.Current {
		return nil, errReportStale
	}
	slot := workflow.Slot(a.TaskKey)
	if slot == nil || input.ReadinessRevision != slot.ReadinessRevision {
		return nil, errReportStale
	}
	if err := requireCurrentTaskLaunchTeam(ctx, write.tx, workflow, a); err != nil {
		return nil, err
	}
	teamIssue := a.TeamIssue
	if teamIssue == "" {
		teamIssue = write.issue
	}
	if err := requireUnstoppedTaskLaunch(ctx, write.tx, write.runReportTarget, number, teamIssue); err != nil {
		return nil, err
	}
	plan := workflow.Plan
	changedPlan := plan != nil && (plan.ID != a.PlanID || plan.Document != nil && plan.Document.Version != a.PlanVersion)
	if !hasBoundTaskSession(a, number) || changedPlan {
		if err := requireTaskLaunchSourceApproval(ctx, write.tx, workflow, slot, a); err != nil {
			return nil, err
		}
	}
	if input.Start != 0 || input.Session != "" && !text.IsSessionID(input.Session) ||
		input.AgentKey != "" && !contracts.StepAgentTextHolds(input.AgentKey) {
		return nil, errorf(apicode.RunReportInput, "the task launch has an invalid session, agent, or legacy start ordinal")
	}
	opening := taskLaunchOpeningPull(workflow, a)
	placement, err := taskLaunchPlacement(ctx, write.tx, workflow, a, input, number, opening, write.defaultHead)
	if err != nil {
		return nil, err
	}
	if !workflow.CheckInputRevisionMatches(a, placement) {
		return nil, errReportStale
	}
	if input.Session != "" {
		if err := requireTaskArchitect(ctx, write.tx, write.issue, input.Session, a); err != nil {
			return nil, err
		}
	}
	if a.LatestLaunch() == nil && placement.Repository != "" && workflowstore.PlanTask(a.Definition).ProducesWork() {
		if err := write.anchorTaskPlacement(placement); err != nil {
			return nil, err
		}
	}
	placement, err = write.confirmReviewPullPlacement(ctx, workflow, a, number, placement, opening)
	if err != nil {
		return nil, err
	}
	if workflowstore.GeneratedMerger(a.TaskKey) && retainedTaskLaunch(a, number) == nil {
		identity, ok := workflow.MergerLaunchPullIdentity(a, placement)
		if !ok {
			return nil, errReportStale
		}
		if identity.Known() {
			current, err := readLockedTaskPullHead(ctx, write.tx, placement.Repository, placement.PullRequest)
			if err != nil {
				return nil, err
			}
			if current.Ambiguous || current.State != "open" || current.Head != placement.Revision ||
				current.InRepository == nil || !*current.InRepository ||
				current.RepositoryID != identity.RepositoryID || current.PullRequestID != identity.PullID {
				return nil, errReportStale
			}
			if a.PreparedPlacement != nil && number == 1 &&
				(placement.RepositoryID != identity.RepositoryID || placement.PullID != identity.PullID) {
				return nil, errReportStale
			}
			placement.RepositoryID, placement.PullID = identity.RepositoryID, identity.PullID
		}
	}
	agent := workflowstore.TaskLaunchAgent(input, a.Definition)
	launch := workflowstore.RunLaunch{Run: a.ID, Number: number, BindingID: binding, Session: input.Session, AgentKey: agent,
		Placement: placement, ReadinessRevision: slot.ReadinessRevision,
		DurableReports: v2Query[runLaunchBindingQuery](write.request).ReportWriteRoute != nil}
	confirmation, err := workflow.ConfirmTaskLaunch(ctx, write.tx, a, launch, write.reviewComparison, write.reviewComparisonSupported)
	if err != nil {
		return nil, taskWriteError(err)
	}
	if err := workflow.RecordTaskRoleType(ctx, write.tx, a, number, input.RoleType); err != nil {
		return nil, taskWriteError(err)
	}
	if a.FixCheck != "" && input.Session != "" && !hasBoundTaskSession(a, number) {
		notices, err := appendConfirmedFixFindings(ctx, write.tx, s.deps.Events, workflow.Issue, a.ID)
		if err != nil {
			return nil, err
		}
		write.events = append(write.events, notices...)
	}
	if comparison := confirmation.ReviewComparison; comparison != nil && comparison.PreviousReceipt != "" {
		receipt, err := workflowstore.ReadRunReport(ctx, write.tx, workflow.Issue, a.Previous, comparison.PreviousReceipt)
		if err == nil {
			confirmation.PrecedingReview = &receipt
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
	}
	return confirmation, nil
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

func taskLaunchPlacement(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, a *workflowstore.TaskAttempt,
	input report.Binding, number int64, opening *report.ResultPullRequest, defaultHead taskLaunchHead) (*report.Placement, error) {
	requested, err := taskLaunchCapabilityRepository(workflow, a, input.Repository)
	if err != nil {
		return nil, err
	}
	if opening != nil && !strings.EqualFold(taskSourceRepository(workflow, workflowstore.PlanTask(a.Definition)), opening.Repository) {
		return nil, errReportStale
	}
	assigned := opening
	if assigned == nil && a.Definition.PullRequest > 0 {
		assigned = &report.ResultPullRequest{Repository: a.Definition.Repository, Number: a.Definition.PullRequest}
	}
	delivery, merge, production := workflow.ProductionMerge(a)
	if production {
		if delivery == nil || !commitid.Valid(merge) || commitid.Zero(merge) ||
			requested != "" && !strings.EqualFold(requested, delivery.Repository) {
			return nil, errReportStale
		}
		assigned = &report.ResultPullRequest{Repository: delivery.Repository, Number: delivery.Number}
		requested = delivery.Repository
	}
	if a.PreparedPlacement != nil && number == 1 {
		if production || assigned == nil || assigned.Number != a.PreparedPlacement.PullRequest ||
			!strings.EqualFold(assigned.Repository, a.PreparedPlacement.Repository) {
			return nil, errReportStale
		}
		if !assigned.MatchesIdentity(a.PreparedPlacement.RepositoryID, a.PreparedPlacement.PullID) {
			return nil, errReportStale
		}
		return preparedTaskLaunchPlacement(ctx, tx, workflow.Issue, a, input)
	}
	input.Repository = requested
	var currentHead string
	if assigned != nil {
		pull := workflow.Pull(assigned.Repository, assigned.Number)
		if assigned.RepositoryID != 0 || assigned.PullID != 0 {
			current, err := readLockedTaskPullHead(ctx, tx, assigned.Repository, assigned.Number)
			if err != nil {
				return nil, err
			}
			if current.Ambiguous || pull == nil || current.Head != pull.Head || current.State != pull.State ||
				current.InRepository == nil || !*current.InRepository ||
				!assigned.MatchesIdentity(pull.RepositoryID, pull.PullID) ||
				!assigned.MatchesIdentity(current.RepositoryID, current.PullRequestID) {
				return nil, errReportStale
			}
		}
		if pull != nil && strings.EqualFold(pull.HeadRepository, assigned.Repository) &&
			(pull.State == "open" || pull.State == "merged") {
			currentHead = pull.Head
		}
		if production {
			currentHead = merge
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
			!assigned.MatchesIdentity(p.RepositoryID, p.PullID) ||
			(production || !active) && (!commitid.Valid(currentHead) || p.Revision != currentHead)) {
			return nil, errReportStale
		}
		return p, nil
	}
	workspace := "issue"
	if a.Definition.Workspace != nil {
		workspace = *a.Definition.Workspace
	}
	repo := input.Repository
	if !production {
		repo, err = taskLaunchRepository(workflow, workflowstore.PlanTask(a.Definition), input.Repository)
		if err != nil {
			return nil, err
		}
	}
	place := &report.Placement{Workspace: workspace, PlaceKey: workflow.Issue, Repository: repo,
		Revision: input.Revision, PullRequest: input.PullRequest}
	if assigned != nil {
		if !strings.EqualFold(place.Repository, assigned.Repository) ||
			input.PullRequest != 0 && input.PullRequest != assigned.Number ||
			!commitid.Valid(currentHead) || input.Revision != "" && input.Revision != currentHead {
			return nil, errReportStale
		}
		place.Repository, place.PullRequest, place.Revision = strings.ToLower(assigned.Repository), assigned.Number, currentHead
		place.RepositoryID, place.PullID = assigned.RepositoryID, assigned.PullID
	} else if report.IsReviewTaskRole(a.Definition.Role, a.Definition.Type) &&
		slices.ContainsFunc(a.Inputs, func(input workflowstore.AttemptInput) bool { return input.Attests }) {
		pull := workflow.ReviewInputPull(a, place)
		if input.PullRequest != 0 && (pull == nil || input.PullRequest != pull.Number) {
			return nil, errReportStale
		}
		if pull != nil {
			place.PullRequest, place.Revision = pull.Number, pull.Head
		}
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

func preparedTaskLaunchPlacement(ctx context.Context, tx pgx.Tx, issue string, attempt *workflowstore.TaskAttempt,
	input report.Binding) (*report.Placement, error) {
	placement := attempt.PreparedPlacement
	latest := attempt.LatestLaunch()
	if latest == nil && (input.Repository == "" || input.Revision == "" || input.PullRequest == 0) ||
		input.Repository != "" && !strings.EqualFold(input.Repository, placement.Repository) ||
		input.Revision != "" && input.Revision != placement.Revision ||
		input.PullRequest != 0 && input.PullRequest != placement.PullRequest {
		return nil, errReportStale
	}
	if latest != nil && (latest.Number != 1 || latest.Retired ||
		latest.Placement == nil || *latest.Placement != *placement) {
		return nil, errReportStale
	}
	current, err := readLockedTaskPullHead(ctx, tx, placement.Repository, placement.PullRequest)
	if err != nil {
		return nil, err
	}
	if current.Repository != "" && (current.Ambiguous || !current.AttributionComplete || current.Issue != issue ||
		!strings.EqualFold(current.Repository, placement.Repository) || current.State != "open" || current.Head != placement.Revision ||
		current.InRepository == nil || !*current.InRepository ||
		placement.RepositoryID != 0 && placement.RepositoryID != current.RepositoryID ||
		placement.PullID != 0 && placement.PullID != current.PullRequestID) {
		return nil, errReportStale
	}
	return placement, nil
}

func readLockedTaskPullHead(ctx context.Context, tx pgx.Tx, repository string, number int) (workflowstore.TaskPullHead, error) {
	var locked bool
	err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock_shared(`+refs.PullRequestHeadLockKey+`)
		from (values ($2::bigint)) pr(number)`, repository, number).Scan(&locked)
	if err != nil {
		return workflowstore.TaskPullHead{}, err
	}
	if !locked {
		return workflowstore.TaskPullHead{}, errReportStale
	}
	return workflowstore.ReadTaskPullHead(ctx, tx, repository, number)
}

// taskReportDecision also reads imported and historical reports, whose original
// subjects came from their launch and submitted facts.
func taskReportDecision(workflow *workflowstore.TaskWorkflow, a *workflowstore.TaskAttempt, placement *report.Placement, facts report.Facts, historical, liveSubmission bool) (report.TaskDecision, int64, []string, error) {
	return taskReportDecisionWithTesting(workflow, a, placement, facts, historical, liveSubmission, nil)
}

func taskReportDecisionWithTesting(workflow *workflowstore.TaskWorkflow, a *workflowstore.TaskAttempt, placement *report.Placement, facts report.Facts, historical, liveSubmission bool, testing *testingReport) (report.TaskDecision, int64, []string, error) {
	task := workflowstore.PlanTask(a.Definition)
	if facts.ReturnTo != nil || facts.Verdict != "" && facts.Verdict != "pass" && facts.Verdict != "fail" {
		return "", 0, nil, errorf(apicode.RunReportInput, "a task report has a pass or fail verdict and no positional return")
	}
	if facts.Commit != "" && !commitid.Valid(facts.Commit) || task.ProducesWork() && facts.Commit == "" {
		return "", 0, nil, errorf(apicode.RunReportInput, "the task requires an exact commit")
	}
	if source, production := workflow.ProductionSource(a); production {
		if source == nil {
			return "", 0, nil, errReportStale
		}
		_, merge, _ := workflow.ProductionMerge(a)
		if merge == "" || placement.Revision != merge {
			return "", 0, nil, errReportStale
		}
		if facts.Commit != merge {
			if liveSubmission && !historical {
				return "", 0, nil, errorf(apicode.RunReportInput, "the production report must name its recorded merge commit %s", merge)
			}
			return "", 0, nil, errReportStale
		}
		if facts.Verdict == "" {
			return "", 0, nil, errorf(apicode.RunReportInput, "the production check requires its verdict")
		}
		if facts.Verdict == "fail" {
			if len(facts.FailedTasks) != 0 && !slices.Equal(facts.FailedTasks, []string{source.Task}) {
				return "", 0, nil, errorf(apicode.RunReportInput, "the production check must name the task it checked")
			}
			return report.TaskFail, 0, []string{source.ID}, nil
		}
		return report.TaskDecision(facts.Verdict), 0, nil, nil
	}
	reviewing := report.IsReviewTaskRole(task.Role, task.Type)
	if reviewing && placement.Revision != "" && facts.Commit == "" {
		return "", 0, nil, errorf(apicode.RunReportInput, "a review task requires the commit it reviewed")
	}
	checking := reviewing || task.Checking()
	if checking && !task.ProducesWork() && testing == nil && placement.Revision != "" && facts.Commit != "" && facts.Commit != placement.Revision {
		if liveSubmission && !historical && !task.Testing() && a.Report == nil && workflow.InputsCurrent(a) {
			return "", 0, nil, errorf(apicode.RunReportInput, "the check report must name the commit bound to this launch")
		}
		return "", 0, nil, errReportStale
	}
	if checking && !task.Testing() && facts.Verdict == "" {
		return "", 0, nil, errorf(apicode.RunReportInput, "a review or acceptance task requires its verdict")
	}
	decision, serial := report.TaskPass, int64(0)
	if facts.Verdict == "fail" {
		decision = report.TaskFail
	}
	if testing != nil {
		decision, serial = testing.result.Decision, testing.result.Serial
	} else if task.Testing() && (historical || decision != report.TaskFail) {
		decision, serial = workflow.TestingDecision(a, placement, facts.Commit, historical)
	}
	if testing != nil && decision == report.TaskWaiting && len(facts.FailedTasks) != 0 {
		if _, valid := workflowstore.TaskFailureTargets(workflow, a, facts.FailedTasks); !valid {
			return "", 0, nil, errorf(apicode.RunReportInput, "the failing task must name the attested tasks it failed")
		}
	}
	if !historical && decision == report.TaskPass && !workflow.InputsCurrent(a) && !slices.ContainsFunc(workflow.FailureRounds, func(r workflowstore.TaskFailureRound) bool {
		return slices.Contains(r.Members, a.ID)
	}) {
		decision = report.TaskStale
	}
	if decision != report.TaskFail || workflow.HeldRetro(a) {
		return decision, serial, nil, nil
	}
	var result *workflowstore.TestingResult
	if testing != nil {
		result = &testing.result
	}
	failed, valid := result.FailureTargets(workflow, a, facts.FailedTasks)
	if !valid {
		return "", 0, nil, errorf(apicode.RunReportInput, "the failing task must name the attested tasks it failed")
	}
	return decision, serial, failed, nil
}

func validateTaskMergeReport(ctx context.Context, q store.Queryer, workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt, slot *workflowstore.TaskSlot, placement *report.Placement, facts report.Facts) error {
	submitted := facts.PullRequest
	recordedMerge := submitted != nil && submitted.MergeCommit != ""
	merger := attempt.Definition.Role == "merger" && slot != nil && slot.Serves != nil
	if !merger || placement.PullRequest == 0 {
		if recordedMerge {
			return errorf(apicode.RunReportInput, "only a merger reporting its assigned pull request may send merge_commit")
		}
		return nil
	}
	if submitted == nil && facts.Verdict == "fail" && facts.ReturnTo == nil {
		return validateMergerReturn(workflow, attempt, placement, facts)
	}
	if !recordedMerge || !commitid.Valid(submitted.MergeCommit) ||
		!strings.EqualFold(submitted.Repository, placement.Repository) || submitted.Number != placement.PullRequest ||
		facts.Verdict != "" || facts.ReturnTo != nil || len(facts.FailedTasks) != 0 {
		return errorf(apicode.RunReportInput, "a merger report requires the head and merge commit of its assigned pull request, "+
			"or returns the work it merges with a failed verdict, its head and no pull_request")
	}
	pull := workflow.Pull(submitted.Repository, submitted.Number)
	if pull == nil || pull.State == "open" {
		return errorf(apicode.RunReportConflict, "Dispatch has not recorded the assigned pull request's merge yet")
	}
	if !pull.Protected || pull.Head != facts.Commit || pull.Merge != submitted.MergeCommit {
		return errorf(apicode.RunReportInput, "the merger report must match the assigned pull request's protected merge")
	}
	source := workflow.TaskResultAttempt(workflow.Slot(*slot.Serves))
	if source != nil && workflow.JoinedDeliveryOwed(pull, source.Report) {
		return errorf(apicode.RunReportConflict, "Dispatch has not verified the reviewed component content in the assigned protected merge")
	}
	if !slices.ContainsFunc(attempt.Inputs, func(input workflowstore.AttemptInput) bool {
		source := workflow.Attempt(input.Attempt)
		return source != nil && source.TaskKey == *slot.Serves && source.Delivered && workflow.ReportedPull(source) == pull
	}) {
		return errReportStale
	}
	var attributed bool
	err := q.QueryRow(ctx, `
		select exists(
			select 1 from events where issue_key = $1 and type = $2
			and lower(payload->>'repository') = lower($3)
			and payload @> jsonb_build_object(
				'number', $4::int, 'head', $5::text, 'merge', $6::text,
				'state', 'merged', 'base', $7::text, 'protected', true)
		)`, workflow.Issue, delivery.FinalizedEventType, pull.Repository, pull.Number, pull.Head, pull.Merge, pull.Base).Scan(&attributed)
	if err != nil {
		return err
	}
	if !attributed {
		return errorf(apicode.RunReportConflict, "Dispatch has not recorded protected finalization for this issue and pull request")
	}
	return nil
}

// validateMergerReturn accepts a bound merger's return for a required check failure or an
// unresolved conflict at the assigned open pull's unchanged head and current base (R13, R23).
func validateMergerReturn(workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt, placement *report.Placement, facts report.Facts) error {
	source, pull, failed := workflow.MergerReturnChecks(attempt)
	if source == nil || source.Report == nil || !source.Current || source.Delivered || source.Decision != report.TaskPass {
		return errorf(apicode.RunReportConflict, "the work this merger merges is no longer current and passing, so it has no unmerged work to return")
	}
	if pull == nil || pull.State != "open" || !strings.EqualFold(pull.Repository, placement.Repository) || pull.Number != placement.PullRequest {
		return errorf(apicode.RunReportConflict, "a merger returns only the unmerged work of its assigned open pull request")
	}
	if facts.Commit != pull.Head {
		return errorf(apicode.RunReportInput, "a merger's return names the assigned pull request's head %s", pull.Head)
	}
	if len(facts.FailedTasks) > 1 || len(facts.FailedTasks) == 1 && facts.FailedTasks[0] != source.Task && facts.FailedTasks[0] != source.TaskKey {
		return errorf(apicode.RunReportInput, "a merger's return names no task other than the one it merges, %s", source.TaskKey)
	}
	if source.Report.Commit != pull.Head {
		return errorf(apicode.RunReportConflict, "the assigned head %s is not the merged work's head %s, so the merger repairs what its base merge changed", pull.Head, source.Report.Commit)
	}
	if len(failed) == 0 && !workflow.MergerHasCurrentConflict(source, pull, placement) {
		return errorf(apicode.RunReportConflict, "Dispatch has recorded no required check that failed at %s; "+
			"a merger reports an incidental defect without returning work", pull.Head)
	}
	return nil
}

type testingReport struct {
	head   string
	result workflowstore.TestingResult
}

type taskReportWrite struct {
	workflow   *workflowstore.TaskWorkflow
	attempt    *workflowstore.TaskAttempt
	decision   report.TaskDecision
	serial     int64
	failed     []string
	testing    *testingReport
	historical bool
}

func taskReportFor(write *runReportWrite, launch workflowstore.RunLaunch, facts report.Facts) (*taskReportWrite, error) {
	ctx := taskDependencyContext(write.request.Context(), write.writer.callerProject)
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, write.tx, write.issue)
	if err != nil {
		return nil, err
	}
	a := workflow.Attempt(write.run)
	if a == nil || launch.Session == "" || launch.Placement == nil {
		return nil, errReportStale
	}
	slot := workflow.Slot(a.TaskKey)
	latest := a.LatestLaunch()
	current := a.Current && latest != nil && latest.Number == launch.Number
	retainedOutside := workflow.RetainsOutsideLaunch(a, launch.Number)
	historical := workflow.RevokedByFold(a) || launch.Retired || !workflow.Open && !(current && workflow.HeldRetro(a)) && !retainedOutside ||
		slot != nil && (slot.ClosedAt != nil || slot.Cancelled)
	if !historical && !current {
		return nil, errReportStale
	}
	if !historical {
		if err := requireTaskReportTeam(ctx, write.tx, workflow, a, slot); err != nil {
			return nil, err
		}
		if retainedOutside {
			target := runReportTarget{issue: write.issue, run: write.run}
			if err := requireUnstoppedTaskLaunch(ctx, write.tx, target, launch.Number, a.TeamIssue); err != nil {
				return nil, err
			}
		}
		if err := requireTaskArchitect(ctx, write.tx, write.issue, launch.Session, a); err != nil {
			return nil, err
		}
	}
	if refused := report.ValidateRating(a.Definition.Role == "retro", facts); refused != nil {
		return nil, errorf(apicode.RunReportInput, "%s", refused.Message)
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
	if err := validateTaskMergeReport(ctx, write.tx, workflow, a, slot, launch.Placement, facts); err != nil {
		return nil, err
	}
	var testing *testingReport
	if _, production := workflow.ProductionSource(a); !production && !historical && workflowstore.PlanTask(a.Definition).Testing() {
		placement := launch.Placement
		if output := facts.PullRequest; output != nil && placement.PullRequest > 0 &&
			(output.Number != placement.PullRequest || !strings.EqualFold(output.Repository, placement.Repository)) {
			return nil, errReportStale
		}
		head := workflow.CompletionTestHead(placement, facts.Commit)
		if facts.Commit != "" && commitid.Valid(head) && head != placement.Revision && (placement.Revision != "" || placement.PullRequest > 0) {
			current, err := workflowstore.ReadTaskPullHead(ctx, write.tx, placement.Repository, placement.PullRequest)
			if err != nil {
				return nil, err
			}
			if current.Ambiguous || !current.Identified() ||
				current.InRepository == nil || !*current.InRepository ||
				current.Issue != "" && current.Issue != workflow.Issue ||
				placement.RepositoryID != 0 && placement.RepositoryID != current.RepositoryID ||
				placement.PullID != 0 && placement.PullID != current.PullRequestID ||
				workflow.CompletionTestHead(placement, "") != current.Head {
				return nil, errReportStale
			}
			if current.Head != head {
				var former bool
				if err := write.tx.QueryRow(ctx, `select exists (
					select from pull_request_former_heads f
					join pull_request_heads h on h.repo = f.repo and h.number = f.number
					where f.repo = $1 and f.number = $2 and f.head_sha = $3 and h.head_sha = $4
					and h.state = 'open' and (greatest(h.closed_at, h.opened_at) is null
						or f.event_at > greatest(h.closed_at, h.opened_at))
				)`, current.Repository, placement.PullRequest, head, current.Head).Scan(&former); err != nil {
					return nil, err
				}
				if !former {
					return nil, errReportStale
				}
			}
		}
		testing = &testingReport{head: head, result: workflow.JudgeTesting(a, placement, head)}
	}
	decision, serial, failed, err := taskReportDecisionWithTesting(workflow, a, launch.Placement, facts, historical, true, testing)
	if err != nil {
		return nil, err
	}
	if !historical && decision == report.TaskPass && facts.Verdict == "pass" && workflowstore.PlanTask(a.Definition).ReviewsWork() {
		pending, err := workflow.ReviewChecksPending(ctx, write.tx, a, launch.Placement, facts.Commit, readReviewCIEvidence)
		if err != nil {
			return nil, err
		}
		if pending {
			decision = report.TaskWaiting
		}
	}
	return &taskReportWrite{workflow: workflow, attempt: a, decision: decision, serial: serial, failed: failed, testing: testing, historical: historical}, nil
}

// The original worker may report after its native planning grant passes to
// an outside holder. Architect decisions, takes, and launches still need
// current authority.
func requireTaskReportTeam(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt, slot *workflowstore.TaskSlot) error {
	if attempt.TeamIssue == workflow.Issue && attempt.TeamProject == workflow.Project &&
		attempt.TaskKey != workflowstore.PlanningTaskKey &&
		attempt.Definition.Role != "acceptance" && attempt.Definition.Agent != "owner" && slot != nil &&
		slot.Attempt == attempt.ID && slot.TeamRun == attempt.TeamRun && workflow.PlanCustody != nil &&
		workflow.PlanCustody.ClosedAt == nil && !workflow.PlanCustody.Cancelled {
		original := workflow.Attempt(attempt.Authority.TeamPlanAttempt)
		manager := workflow.Attempt(workflow.PlanCustody.Attempt)
		if original != nil && !original.Current && original.TaskKey == workflowstore.PlanningTaskKey &&
			original.TeamIssue == "" && original.TeamProject == attempt.TeamProject && original.TeamRun == attempt.TeamRun &&
			manager != nil && manager.Current && manager.TaskKey == workflowstore.PlanningTaskKey &&
			manager.Previous == original.ID &&
			manager.TeamIssue != "" && manager.TeamIssue != workflow.Issue {
			return requireActiveTaskIssue(ctx, tx, workflow.Issue)
		}
	}
	return requireCurrentTaskLaunchTeam(ctx, tx, workflow, attempt)
}

// historicalTaskReport keeps a late report as authored evidence. A historical report records no
// delivered defect and changes no standing or failure round; an inconclusive tester report only
// tells the architect.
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
	if task.decision == report.TaskWaiting && workflowstore.PlanTask(task.attempt.Definition).Testing() {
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
	return receipt, bindRequestKeyRecovery(ctx, write.tx, runReportRecovery{Receipt: receipt.ID, Answer: &receipt})
}

func (s *server) noticeUndecidedHistoricalTest(write *runReportWrite, attempt *workflowstore.TaskAttempt, receipt report.Receipt, placement *report.Placement) error {
	ctx := write.request.Context()
	architect, err := currentTaskArchitect(ctx, write.tx, write.issue)
	if err != nil || architect == "" {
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

func (s *server) acceptedTestingNotices(ctx context.Context, tx pgx.Tx, task *taskReportWrite, receipt report.Receipt) ([]model.Event, error) {
	issue := receipt.Issue
	var messages []taskNoticeMessage
	if receipt.Verdict != "" {
		messages = append(messages, taskNoticeMessage{session: receipt.Session,
			body: fmt.Sprintf("VERDICT_NOT_TAKEN: Dispatch recorded tester report `%s`. Applicable check states decide the result.", receipt.ID)})
	}
	if task.decision == report.TaskWaiting {
		var architect string
		if task.testing.head == "" {
			var err error
			architect, err = currentTaskArchitect(ctx, tx, issue)
			if err != nil {
				return nil, err
			}
		}
		if architect != "" {
			messages = append(messages, taskNoticeMessage{session: architect,
				body: fmt.Sprintf("Tester report `%s` for task `%s` identifies no tested revision. The task is still testing.", receipt.ID, task.attempt.Task)})
		} else if _, err := tx.Exec(ctx, `
			with waiting as (
				update workflow_run_reports
				set testing_notice_due_at = statement_timestamp() + case when tested_head = '' then interval '0' else interval '10 minutes' end
				where issue_key = $1 and id = $2 returning id
			)
			select pg_notify('dispatch_check_states_owed', '') from waiting`, issue, receipt.ID); err != nil {
			return nil, err
		}
	}
	return appendTaskNotices(ctx, tx, s.deps.Events, issue, messages)
}

// appendDueTestingNotices runs after check settlement under the same issue lock.
// Clearing the deadline and publishing the notice commit together.
func appendDueTestingNotices(ctx context.Context, tx pgx.Tx, broker *events.Broker, issue string) ([]model.Event, error) {
	rows, err := tx.Query(ctx, `
		select r.id::text, r.run_id::text, r.tested_head `+schedulableTestingNotices+`
		and r.issue_key = $1 and r.testing_notice_due_at <= statement_timestamp()
		order by r.seq`, issue)
	if err != nil {
		return nil, err
	}
	type pendingTest struct{ Receipt, Run, Head string }
	due, err := pgx.CollectRows(rows, pgx.RowToStructByPos[pendingTest])
	if err != nil || len(due) == 0 {
		return nil, err
	}
	architect, err := currentTaskArchitect(ctx, tx, issue)
	if err != nil || architect == "" {
		return nil, err
	}
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, issue)
	if err != nil || !workflow.Open {
		return nil, err
	}
	var messages []taskNoticeMessage
	for _, reportDue := range due {
		if _, err := tx.Exec(ctx, `update workflow_run_reports set testing_notice_due_at = null
			where issue_key = $1 and id = $2`, issue, reportDue.Receipt); err != nil {
			return nil, err
		}
		attempt := workflow.Attempt(reportDue.Run)
		if attempt == nil || !attempt.Current || attempt.Report == nil || attempt.Report.ID != reportDue.Receipt {
			continue
		}
		launch := attempt.LatestLaunch()
		if launch == nil || launch.Retired || launch.Placement == nil || attempt.Report.Launch != uint64(launch.Number) {
			continue
		}
		body := fmt.Sprintf("Tester report `%s` for task `%s` identifies no tested revision. The task is still testing.", reportDue.Receipt, attempt.Task)
		if reportDue.Head != "" {
			result := workflow.JudgeTesting(attempt, launch.Placement, reportDue.Head)
			var reason string
			switch {
			case !result.ScopeKnown:
				reason = fmt.Sprintf("Dispatch is waiting for the applicable check set at `%s`", reportDue.Head)
			case len(result.Missing) != 0:
				reason = fmt.Sprintf("Dispatch is waiting for these check states at `%s`: %s", reportDue.Head, strings.Join(result.Missing, ", "))
			default:
				reason = fmt.Sprintf("Dispatch is waiting for the check decision at `%s` (serial %d)", reportDue.Head, result.Serial)
			}
			body = fmt.Sprintf("Tester report `%s` for task `%s` is still waiting after ten minutes. %s.", reportDue.Receipt, attempt.Task, reason)
		}
		messages = append(messages, taskNoticeMessage{session: architect, body: body})
	}
	return appendTaskNotices(ctx, tx, broker, issue, messages)
}

func requireTaskArchitect(ctx context.Context, q store.Queryer, issue, session string, attempt *workflowstore.TaskAttempt) error {
	if attempt.Definition.Role != workflowstore.RoleAcceptance && attempt.Definition.Agent != "owner" {
		return nil
	}
	if attempt.TeamIssue != "" {
		issue = attempt.TeamIssue
	}
	assigned, err := currentTaskArchitect(ctx, q, issue)
	if err != nil {
		return err
	}
	if session != assigned {
		return errorf(apicode.RunReportForbidden, "this task belongs to the issue's assigned architect")
	}
	return nil
}
