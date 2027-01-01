package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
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
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	caller, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	project, _, err := s.CallerProject(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer, err := s.readIssueWorkflowFor(core.TaskDependencyContext(r.Context(), project), key, &caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := core.IssueWriter{Actor: caller, Credential: caller.Credential, CallerProject: project}
	seen := core.ReferenceSeen(r.Context())
	visibleTeam := func(teamProject string) bool {
		return teamProject == answer.TaskWorkflow.Project || teamProject == project || seen(teamProject)
	}
	if err := answer.TaskWorkflow.ProjectNativeSteps(r.Context(), s.Deps.Store.Pool, nil, visibleTeam); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !reader.ProvesProjectDaemon(answer.TaskWorkflow.Project) {
		answer.People.Waits = slices.DeleteFunc(answer.People.Waits, func(wait workflowstore.WorkflowWait) bool {
			if wait.TaskWait == nil {
				return false
			}
			attempt := answer.TaskWorkflow.Attempt(wait.TaskWait.Attempt)
			return attempt == nil || attempt.TeamProject != "" && !visibleTeam(attempt.TeamProject)
		})
		answer.TaskWorkflow.FilterTaskTeamIdentity(visibleTeam)
	}
	answer.TaskWorkflow.ExposeOutsideLaunchBindings(reader.ProvesProjectDaemon)
	if reader.ProvesProjectDaemon(project) {
		answer.TaskWorkflow.ProjectFailureRoundFacts()
	}
	answer.TaskWorkflow.Tasks = answer.TaskWorkflow.VisibleTaskSlots()
	if texttrees.Wanted(r) {
		trees := texttrees.Built(true)
		read := issueWorkflowRead{
			issueWorkflowSnapshot: answer,
			People:                newWorkflowPeopleRead(answer.People, trees),
			Asks:                  make([]workflowIssueAskRead, len(answer.Asks)),
		}
		for index, ask := range answer.Asks {
			if wait := ask.Wait; wait != nil {
				read.Asks[index].Wait = &workflowIssueWaitRead{
					workflowIssueWait: *wait,
					Answer:            texttrees.NewAskAnswer(wait.Answer, trees),
				}
			}
		}
		trees.Resolve()
		// workflowIssueAsks keeps the same ask rows in the same order and adds their waits.
		for index := range read.Asks {
			read.Asks[index].workflowAskRead = read.People.Asks[index]
		}
		core.WriteJSON(w, http.StatusOK, read)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) readIssueWorkflow(ctx context.Context, key string) (answer issueWorkflowSnapshot, err error) {
	return s.readIssueWorkflowFor(ctx, key, nil)
}

func (s *server) readIssueWorkflowFor(ctx context.Context, key string, caller *model.Actor) (answer issueWorkflowSnapshot, err error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return answer, err
	}
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, key)
		if err != nil {
			return err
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
			plan := core.PlanRecord(*workflow.Plan)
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
		}
		return nil
	})
	return answer, err
}

func taskWriteError(err error) error {
	switch {
	case errors.Is(err, workflowstore.ErrTaskMissing):
		return core.Errorf(apicode.RunReportMissing, "%s", err)
	case errors.Is(err, workflowstore.ErrTaskStale):
		return core.Errorf(apicode.RunReportConflict, "%s", err)
	case errors.Is(err, workflowstore.ErrTaskReportInput):
		return core.Errorf(apicode.RunReportInput, "%s", err)
	case errors.Is(err, workflowstore.ErrTaskReportHeld):
		return errReportHeld
	default:
		return err
	}
}

// A take may acquire the executing issue's native plan in the same transaction.
type taskGrantWithNativePlan struct{ workflowstore.TaskGrant }

var errTaskTeamIssue = core.Errorf(apicode.RunReportForbidden, "the executing daemon must name its own team's issue")

type taskTeam struct {
	issue            string
	absentWhenLocked bool
}

func (s *server) mutateTask(w http.ResponseWriter, r *http.Request, personAllowed bool, run func(context.Context, pgx.Tx, core.IssueWriter, *workflowstore.TaskWorkflow, string) (any, bool, error)) {
	s.mutateTaskGraph(w, r, personAllowed, nil, run)
}

func (s *server) mutateTaskGraph(w http.ResponseWriter, r *http.Request, personAllowed bool, lock func(context.Context, pgx.Tx, core.IssueWriter, string) error, run func(context.Context, pgx.Tx, core.IssueWriter, *workflowstore.TaskWorkflow, string) (any, bool, error)) {
	s.mutateTeamTask(w, r, &taskTeam{}, personAllowed, lock, run)
}

func (s *server) mutateTeamTask(w http.ResponseWriter, r *http.Request, team *taskTeam, personAllowed bool, lock func(context.Context, pgx.Tx, core.IssueWriter, string) error, run func(context.Context, pgx.Tx, core.IssueWriter, *workflowstore.TaskWorkflow, string) (any, bool, error)) {
	writer, err := s.RequestWriter(r, nil)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	if !writer.ProvesProjectDaemon(writer.CallerProject) && !(personAllowed && writer.Credential.IsPerson()) {
		s.WriteHandlerError(w, r, errReportDaemon)
		return
	}
	ctx, key := r.Context(), r.PathValue("key")
	if access.HidesIssue(ctx, key) {
		core.WriteError(w, r, apicode.IssueNotFound, "issue not found")
		return
	}
	if lock != nil {
		core.MarkDependencyWrite(ctx)
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	owners := taskTakeOwners(key, team.issue)
	if team.issue != "" && team.issue != key {
		if core.LegionProjectOf(team.issue) != writer.CallerProject {
			s.WriteHandlerError(w, r, errTaskTeamIssue)
			return
		}
		project, _, err := core.IssueProject(ctx, tx, team.issue)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if team.absentWhenLocked = project == ""; team.absentWhenLocked {
			owners = taskTakeOwners(key, "")
		}
	}
	project, _, err := core.IssueProject(ctx, tx, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if project == "" {
		core.WriteError(w, r, apicode.IssueNotFound, "issue not found")
		return
	}
	if lock != nil {
		if err := lock(ctx, tx, writer, project); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if err := store.LockOwners(ctx, tx, owners...); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	err = core.TaskSourceScope(ctx, tx, writer, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	workflow, err := workflowstore.ReadTaskWorkflow(core.TaskDependencyContext(ctx, writer.CallerProject), tx, key)
	if errors.Is(err, pgx.ErrNoRows) {
		err = core.Errorf(apicode.IssueNotFound, "issue not found")
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	taskKey := r.PathValue("task")
	answer, changed, err := run(ctx, tx, writer, workflow, taskKey)
	if err != nil {
		s.WriteHandlerError(w, r, taskWriteError(err))
		return
	}
	var appending []model.Event
	if changed {
		changedTask := taskKey
		if slot, _ := workflow.MatchTask(taskKey); slot != nil {
			changedTask = slot.ID
		}
		event, err := s.Deps.Events.Append(ctx, tx, model.WorkflowTaskChanged.New(core.IssueOwner(key).Event("", writer.Actor, nil), writer.Actor, report.TaskChanged{Task: changedTask}))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if returned, ok := answer.(taskReturnGrant); ok {
			if _, err := tx.Exec(ctx, `insert into workflow_task_take_requests
				(issue_key, request_id, task_key, team_run, team_project, readiness_revision, attempt, return_digest, event_id)
				values ($1, $2, $3, $4, $5, 0, $6, $7, $8)`, key, returned.requestID, returned.Task,
				returned.TeamRun, writer.CallerProject, returned.Attempt, returned.digest, event.ID); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
		appending = append(appending, event)
	}
	if take, ok := answer.(taskGrantWithNativePlan); ok {
		event, err := s.Deps.Events.Append(ctx, tx, model.WorkflowTaskChanged.New(core.IssueOwner(team.issue).Event("", writer.Actor, nil), writer.Actor,
			report.TaskChanged{Task: workflowstore.PlanningTaskKey}))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		appending = append(appending, event)
		answer = take.TaskGrant
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	switch result := answer.(type) {
	case taskReturnRefusal:
		code, ok := apicode.ByName(result.Code)
		if !ok {
			s.WriteHandlerError(w, r, fmt.Errorf("unknown task return refusal code %q", result.Code))
			return
		}
		s.WriteHandlerError(w, r, &apicode.Refused{Code: code, Message: result.Reason, Input: result.Input,
			StatusOverride: result.Status, RetryAfter: result.RetryAfter, Scope: result.Scope})
		return
	case taskReturnGrant:
		if !changed {
			events.ObserveCommittedID(ctx, result.eventID)
		}
		answer = result.TaskGrant
	}
	s.Publish(ctx, appending...)
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) takeTask(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[report.TaskTake](r)
	returning := core.V2Query[taskTakeQuery](r).Return
	requireArchitectSession := s.requiresOutsideTaskArchitectSession(r)
	team := taskTeam{issue: input.TeamIssue}
	s.mutateTeamTask(w, r, &team, false, nil, func(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, workflow *workflowstore.TaskWorkflow, task string) (any, bool, error) {
		var err error
		if input.TeamRun, err = core.RunReportUUID("team_run", input.TeamRun); err != nil {
			return nil, false, err
		}
		if input.RequestID, err = core.RunReportUUID("request_id", input.RequestID); err != nil {
			return nil, false, err
		}
		if input.ReadinessRevision < 1 {
			return nil, false, core.Errorf(apicode.RunReportInput, "readiness_revision must be positive")
		}
		if returning != (input.Retry != nil) {
			return nil, false, core.Errorf(apicode.RunReportInput, "return=true and retry must be sent together")
		}
		if input.Retry != nil {
			return retryHeldTask(ctx, tx, writer, workflow, task, input)
		}
		slot, definition := workflow.MatchTask(task)
		if slot == nil || definition == nil || slot.Key != definition.TaskKey() {
			return nil, false, workflowstore.ErrTaskMissing
		}
		if input.HeldAttempt != "" {
			grant, err := observeOutsideTaskGrant(ctx, tx, writer, workflow, slot, input, requireArchitectSession, team.absentWhenLocked)
			return grant, false, err
		}
		var authority workflowstore.TaskAuthority
		var tookNativePlan bool
		held := workflow.Attempt(slot.Attempt)
		if held != nil && workflow.RevokedByFold(held) {
			return nil, false, workflowstore.ErrTaskStale
		}
		if !workflow.Open && workflow.HeldRetro(held) && held.TeamIssue == workflow.Issue &&
			(input.TeamIssue == "" || input.TeamIssue == workflow.Issue) && input.Capability == nil &&
			writer.ProvesProjectDaemon(held.TeamProject) {
			authority, err = held.Authority, requireCurrentTaskLaunchTeam(ctx, tx, workflow, held)
		} else {
			authority, err = authorizeTaskTake(ctx, tx, writer, workflow, *definition, input, &tookNativePlan, requireArchitectSession, team.absentWhenLocked)
		}
		if err != nil {
			return nil, false, err
		}
		grant, changed, err := workflow.Take(ctx, tx, task, writer.CallerProject, input, authority, func() error {
			if !workflow.Open && held != nil && held.TeamIssue != "" && held.TeamIssue != workflow.Issue {
				// A closed source can recover a saved outside grant on its executing issue.
				if latest := held.LatestLaunch(); latest != nil {
					target := core.RunReportTarget{Issue: workflow.Issue, Run: held.ID}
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

type taskReturnGrant struct {
	report.TaskGrant
	requestID string
	digest    string
	eventID   int64
}

type taskReturnRefusal struct {
	Code       string `json:"code"`
	Reason     string `json:"reason,omitempty"`
	Input      string `json:"input,omitempty"`
	Status     int    `json:"status,omitempty"`
	RetryAfter int    `json:"retry_after,omitempty"`
	Scope      string `json:"scope,omitempty"`
}

func retryHeldTask(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, workflow *workflowstore.TaskWorkflow,
	task string, input report.TaskTake,
) (any, bool, error) {
	encoded, err := json.Marshal(struct {
		Task string
		Body report.TaskTake
	}{task, input})
	if err != nil {
		return nil, false, err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(encoded))
	kept := taskReturnGrant{TaskGrant: report.TaskGrant{TeamRun: input.TeamRun}}
	var storedDigest, previous string
	var refusal *taskReturnRefusal
	var matchesTeam bool
	err = tx.QueryRow(ctx, `select r.task_key, coalesce(r.attempt::text, ''), coalesce(r.return_digest, ''),
			r.refusal, coalesce(r.event_id, 0), coalesce(a.previous_attempt::text, ''),
			r.team_run = $3::uuid and r.team_project = $4
		from workflow_task_take_requests r
		left join workflow_task_attempts a on (a.issue_key, a.id) = (r.issue_key, r.attempt)
		where r.issue_key = $1 and r.request_id = $2`,
		workflow.Issue, input.RequestID, input.TeamRun, writer.CallerProject).
		Scan(&kept.Task, &kept.Attempt, &storedDigest, &refusal, &kept.eventID, &previous, &matchesTeam)
	switch {
	case err == nil:
		if !matchesTeam || storedDigest != digest || refusal == nil && previous != input.Retry.Attempt {
			return nil, false, core.Errorf(apicode.RunReportConflict, "the request identifier already names another take")
		}
		if refusal != nil {
			return *refusal, false, nil
		}
		return kept, false, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return nil, false, err
	}
	var grant report.TaskGrant
	if input.HeldAttempt != "" || input.Capability != nil || input.Retry.Attempt == "" || input.Retry.Receipt == "" {
		err = core.Errorf(apicode.RunReportInput, "retry requires a failed attempt and receipt and cannot observe or take another team's grant")
	} else {
		grant, err = workflow.RetryTask(ctx, tx, task, writer.CallerProject, input, func(attempt *workflowstore.TaskAttempt, definition workflowstore.PlanTask) error {
			if slices.Contains(model.IssueStatusesParked, workflow.Status) {
				return core.Errorf(apicode.RunReportConflict, "the source issue is stopped")
			}
			if err := requireCurrentTaskLaunchTeam(ctx, tx, workflow, attempt); err != nil {
				return err
			}
			teamIssue := attempt.TeamIssue
			if teamIssue == "" {
				teamIssue = workflow.Issue
			}
			current, err := core.CurrentTaskArchitect(ctx, tx, teamIssue)
			if err != nil {
				return err
			}
			if current != input.ArchitectSession || current == "" && teamIssue != workflow.Issue {
				return core.Errorf(apicode.RunReportForbidden, "the return needs the executing team's current architect")
			}
			if err := requireTaskSourceApproval(ctx, tx, workflow, definition); err != nil {
				return err
			}
			return requireFleetSharesTaskNeeds(ctx, tx, workflow.Issue, definition)
		})
	}
	if err == nil {
		return taskReturnGrant{TaskGrant: grant, requestID: input.RequestID, digest: digest}, true, nil
	}
	var refusalError *apicode.Refused
	if err = taskWriteError(err); !errors.As(err, &refusalError) {
		return nil, false, err
	}
	answer := taskReturnRefusal{Code: refusalError.Code.Name(), Reason: refusalError.Message, Input: refusalError.Input,
		Status: refusalError.StatusOverride, RetryAfter: refusalError.RetryAfter, Scope: refusalError.Scope}
	_, err = tx.Exec(ctx, `insert into workflow_task_take_requests
		(issue_key, request_id, task_key, team_run, team_project, readiness_revision, return_digest, refusal)
		values ($1, $2, $3, $4, $5, 0, $6, $7)`, workflow.Issue, input.RequestID, task, input.TeamRun, writer.CallerProject, digest, answer)
	return answer, false, err
}

func observeOutsideTaskGrant(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, workflow *workflowstore.TaskWorkflow, slot *workflowstore.TaskSlot, input workflowstore.TaskTake, requireArchitectSession, teamAbsentWhenLocked bool) (workflowstore.TaskGrant, error) {
	if input.TeamIssue == "" || input.TeamIssue == workflow.Issue {
		return workflowstore.TaskGrant{}, core.Errorf(apicode.RunReportInput, "held_attempt requires an outside team")
	}
	id, err := core.RunReportUUID("held_attempt", input.HeldAttempt)
	if err != nil {
		return workflowstore.TaskGrant{}, err
	}
	plan, err := authorizedOutsideTeamPlan(ctx, tx, input, writer.CallerProject, requireArchitectSession, teamAbsentWhenLocked)
	if err != nil {
		return workflowstore.TaskGrant{}, err
	}
	attempt := workflow.Attempt(slot.Attempt)
	if plan == "" || !workflow.Open || slot.Ready || slot.ClosedAt != nil || slot.Cancelled || attempt == nil || !attempt.Current || attempt.ID != id ||
		attempt.TeamProject != writer.CallerProject || attempt.TeamIssue != input.TeamIssue || attempt.TeamRun != input.TeamRun ||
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

func heldTaskRelease(writer core.IssueWriter, workflow *workflowstore.TaskWorkflow, task, team string) (*workflowstore.TaskSlot, error) {
	slot, plan := workflow.MatchTask(task)
	if slot == nil || plan == nil || slot.Key != plan.TaskKey() {
		return nil, workflowstore.ErrTaskMissing
	}
	if slot.Attempt == "" && slot.ClosedAt != nil {
		return nil, workflowstore.ErrTaskStale
	}
	owner := workflow.ReleaseOwner(slot)
	if owner == nil || owner.TeamRun != team || !writer.Credential.IsPerson() && !writer.ProvesProjectDaemon(owner.TeamProject) {
		return nil, workflowstore.ErrTaskStale
	}
	return slot, nil
}

func untakenTaskRelease(writer core.IssueWriter, workflow *workflowstore.TaskWorkflow, task string) (*workflowstore.TaskSlot, error) {
	if !writer.Credential.IsPerson() && !writer.ProvesProjectDaemon(workflow.Project) {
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
	s.mutateTask(w, r, true, func(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, workflow *workflowstore.TaskWorkflow, task string) (any, bool, error) {
		input := core.V2Body[report.TaskCloseInput](r)
		var release string
		if input.ReleaseID != "" {
			if !writer.ProvesProjectDaemon(writer.CallerProject) {
				return nil, false, errReportDaemon
			}
			var err error
			release, err = core.RunReportUUID("release_id", input.ReleaseID)
			if err != nil {
				return nil, false, err
			}
		}
		if input.TeamRun == "" && input.Attempt == "" {
			if release != "" {
				return nil, false, core.Errorf(apicode.RunReportInput, "release_id requires a held task attempt")
			}
			slot, err := untakenTaskRelease(writer, workflow, task)
			if err != nil {
				return nil, false, err
			}
			return workflow.CloseTask(ctx, tx, slot, "")
		}
		team, err := core.RunReportUUID("team_run", input.TeamRun)
		if err != nil {
			return nil, false, err
		}
		slot, err := heldTaskRelease(writer, workflow, task, team)
		if err != nil {
			return nil, false, err
		}
		attempt, err := core.RunReportUUID("attempt", input.Attempt)
		if err != nil {
			return nil, false, err
		}
		if slot.Attempt != attempt {
			return nil, false, workflowstore.ErrTaskStale
		}
		closed, changed, err := workflow.CloseTask(ctx, tx, slot, release)
		if err == nil && closed.ClosedAt != nil && writer.Credential.IsPerson() {
			closed.StopProofLaunches = workflow.TaskStopProofLaunches(closed)
		}
		return closed, changed, err
	})
}

func (s *server) openTask(w http.ResponseWriter, r *http.Request) {
	s.mutateTask(w, r, true, func(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, workflow *workflowstore.TaskWorkflow, task string) (any, bool, error) {
		input := core.V2Body[report.TaskOpenInput](r)
		team := ""
		if input.TeamRun != "" {
			var err error
			team, err = core.RunReportUUID("team_run", input.TeamRun)
			if err != nil {
				return nil, false, err
			}
		}
		release, err := core.RunReportUUID("release_id", input.ReleaseID)
		if err != nil {
			return nil, false, err
		}
		if team == "" {
			if input.VerifiedTeamStop {
				return nil, false, core.Errorf(apicode.RunReportInput, "verified_team_stop requires a held task")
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
		person := writer.Credential.IsPerson()
		if input.VerifiedTeamStop && !person ||
			slot.ClosedAt != nil && person && !input.VerifiedTeamStop {
			return nil, false, core.Errorf(apicode.RunReportConflict, "a person must verify the executing daemon and the task processes have stopped before attesting a release")
		}
		return workflow.OpenTask(ctx, tx, slot, release, input.Ended, input.VerifiedTeamStop)
	})
}

func (s *server) getTaskLaunch(w http.ResponseWriter, r *http.Request) {
	writer, err := s.RequestWriter(r, nil)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	target, err := core.RunReportTargetOf(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if access.HidesIssue(r.Context(), target.Issue) {
		core.WriteError(w, r, apicode.IssueNotFound, "issue not found")
		return
	}
	number, err := runReportLaunchNumber(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	text, err := s.authorizeTaskLaunch(r.Context(), target, number, core.V2Query[report.TaskLaunchQuery](r).Task, writer, r.Header)
	if errors.Is(err, pgx.ErrNoRows) {
		err = core.Errorf(apicode.IssueNotFound, "issue not found")
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, report.TaskLaunchEligibility{Eligible: true, TaskText: &text})
}

func (s *server) authorizeTaskLaunch(ctx context.Context, target core.RunReportTarget, number int64, task string, writer core.IssueWriter, headers http.Header) (report.SavedTaskText, error) {
	var text report.SavedTaskText
	pool, err := s.ReadyPool()
	if err != nil {
		return text, err
	}
	ctx = core.TaskDependencyContext(ctx, writer.CallerProject)
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := core.TaskSourceScope(ctx, tx, writer, target.Issue); err != nil {
			return err
		}
		workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, target.Issue)
		if err != nil {
			return err
		}
		if _, err := authorizeCurrentTaskLaunch(ctx, tx, workflow, target, number, task, writer, headers); err != nil {
			return err
		}
		text, err = workflowstore.ReadTaskTextTimes(ctx, tx, target.Issue, target.Run, number)
		return err
	})
	return text, err
}

// authorizeCurrentTaskLaunch refuses a launch that may not work on task any more, and a caller that is
// neither its worker nor its daemon. It answers whether the launch's inputs are ready, which it
// requires of the daemon alone: a worker still hears of changes while its inputs are not.
func authorizeCurrentTaskLaunch(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, target core.RunReportTarget, number int64,
	task string, writer core.IssueWriter, headers http.Header) (bool, error) {
	attempt := workflow.Attempt(target.Run)
	slot, _ := workflow.MatchTask(task)
	if attempt == nil || slot == nil || attempt.TaskKey != slot.Key {
		return false, errReportMissing
	}
	latest := attempt.LatestLaunch()
	retainedOutside := workflow.RetainsOutsideLaunch(attempt, number)
	if slot.Attempt != attempt.ID || slot.Cancelled || slot.ClosedAt != nil || !attempt.Current || workflow.RevokedByFold(attempt) || attempt.Report != nil ||
		latest == nil || latest.Number != number || latest.Retired || latest.ScopeEndedAt != nil ||
		!workflow.Open && !workflow.HeldRetro(attempt) && !retainedOutside {
		return false, core.ErrReportStale
	}
	ready := slot.LaunchReady || workflow.RetainedOutsideLaunchReady(attempt, number)
	if err := authorizeTaskLaunchSession(ctx, tx, target, number, writer, attempt, latest, ready, headers); err != nil {
		return false, err
	}
	if err := requireCurrentTaskLaunchTeam(ctx, tx, workflow, attempt); err != nil {
		return false, err
	}
	teamIssue := attempt.TeamIssue
	if teamIssue == "" {
		teamIssue = target.Issue
	}
	return ready, requireUnstoppedTaskLaunch(ctx, tx, target, number, teamIssue)
}

func requireUnstoppedTaskLaunch(ctx context.Context, tx pgx.Tx, target core.RunReportTarget, number int64, teamIssue string) error {
	var eligible bool
	err := tx.QueryRow(ctx, `
		with lifecycle as (
			select id, seq, stops_work from workflow_task_issue_lifecycle where issue_key = $4
			union all
			select id, seq, true from events where issue_key = $4 and
				(type = 'issue.stopped' or type = 'issue.closed' and payload #>> '{close,disposition}' = 'cancelled'
					and seq > coalesce((select (task->>'team_seq')::bigint from workflow_task_attempts where issue_key = $1 and id = $2), 0))
		)
		select (team.closed_at is not null or coalesce((select not stops_work from lifecycle order by seq desc limit 1), true))
			and (l.launch is null or (l.team_lifecycle_event_id is not null
				and not exists (select 1 from lifecycle where stops_work and id > l.team_lifecycle_event_id)))
		from issues team left join workflow_run_launches l on l.issue_key = $1 and l.run_id = $2 and l.launch = $3
		where team.key = $4`,
		target.Issue, target.Run, number, teamIssue).Scan(&eligible)
	if err != nil {
		return err
	}
	if !eligible {
		return core.ErrReportStale
	}
	return nil
}

func authorizeTaskLaunchSession(ctx context.Context, tx pgx.Tx, target core.RunReportTarget, number int64, writer core.IssueWriter,
	attempt *workflowstore.TaskAttempt, latest *workflowstore.AttemptLaunch, launchReady bool, headers http.Header) error {
	session := headers.Get("X-Dispatch-Task-Session")
	team := headers.Get("X-Dispatch-Task-Team")
	binding := headers.Get("X-Dispatch-Task-Binding")
	if attempt.TeamIssue != "" && writer.CallerProject != attempt.TeamProject {
		return core.ErrReportSession
	}
	if session == "" && team == "" && binding == "" {
		// The bound worker can still receive a notice that its inputs changed.
		if latest.Session == "" || latest.Session != writer.Caller.ID {
			return core.ErrReportSession
		}
		return nil
	}
	if !writer.ProvesProjectDaemon(attempt.TeamProject) || team == "" || attempt.TeamRun != team ||
		session == "" || latest.Session != session || binding == "" {
		return core.ErrReportSession
	}
	if !launchReady {
		return core.ErrReportStale
	}
	launch, err := workflowstore.ReadTaskLaunch(ctx, tx, target.Issue, attempt.ID, number)
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare([]byte(launch.BindingID), []byte(binding)) != 1 {
		return core.ErrReportSession
	}
	return nil
}

type taskLaunchHead struct {
	repository string
	revision   string
}

func (s *server) prepareTaskLaunchHead(write *runReportWrite) error {
	input := core.V2Body[report.Binding](write.request)
	if input.TeamRun == "" || input.Revision != "" || input.PullRequest != 0 {
		return nil
	}
	team, err := core.RunReportUUID("team_run", input.TeamRun)
	if err != nil {
		return err
	}
	if _, err := core.RunReportUUID("binding_id", input.BindingID); err != nil {
		return err
	}
	number, err := runReportLaunchNumber(write.request)
	if err != nil {
		return err
	}
	ctx := core.TaskDependencyContext(write.request.Context(), write.writer.CallerProject)
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	repository := ""
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, write.Issue)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := core.TaskSourceScope(ctx, tx, write.writer, write.Issue); err != nil {
			return err
		}
		attempt := workflow.Attempt(write.Run)
		if attempt == nil || attempt.TeamRun != team || !write.writer.ProvesProjectDaemon(attempt.TeamProject) ||
			attempt.Definition.Workspace == nil || *attempt.Definition.Workspace == "issue" ||
			attempt.Definition.PullRequest != 0 ||
			attempt.LatestLaunch() == nil && number != 1 {
			return nil
		}
		latest, err := retainedTaskLaunch(ctx, tx, write.Issue, attempt, number)
		if err != nil || latest != nil {
			return err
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
		return core.Errorf(apicode.RunReportInput, "the placement repository must name a GitHub repository")
	}
	client := s.Deps.GitHub
	token, err := client.RepositoryToken(ctx, owner, name)
	if err != nil {
		return core.Errorf(apicode.RunReportInput, "cannot read the default branch of %s", repository)
	}
	repo, err := client.Repository(ctx, token, owner, name)
	if err != nil {
		return core.Errorf(apicode.RunReportInput, "cannot read the default branch of %s", repository)
	}
	revision, err := client.Branch(ctx, token, owner, name, repo.DefaultBranch)
	if err != nil {
		return core.Errorf(apicode.RunReportInput, "cannot read the head of %s's default branch", repository)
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

func initialOrFailedTaskCheckout(latest *workflowstore.AttemptLaunch, number int64) bool {
	return latest == nil || latest.Retired && latest.EndResult == report.CheckoutMismatch && number == latest.Number+1
}

func retainedTaskLaunch(ctx context.Context, tx pgx.Tx, issue string, a *workflowstore.TaskAttempt, number int64) (*workflowstore.AttemptLaunch, error) {
	latest := a.LatestLaunch()
	if !initialOrFailedTaskCheckout(latest, number) {
		return latest, nil
	}
	if latest == nil {
		return nil, nil
	}
	imported, err := importedTaskWorktreePlacement(ctx, tx, issue, a.ID, latest.Placement)
	if err != nil || !imported {
		return nil, err
	}
	return latest, nil
}

func importedTaskWorktreePlacement(ctx context.Context, tx pgx.Tx, issue, attempt string, place *report.Placement) (bool, error) {
	if place == nil || place.Workspace != "worktree" || place.PlaceKey == "" || place.Repository == "" {
		return false, nil
	}
	placement := *place
	placement.RepositoryID, placement.PullID = 0, 0
	var imported bool
	err := tx.QueryRow(ctx, `select exists (
		select from workflow_task_attempts a
		cross join lateral (
			select imported.attempt
			from workflow_task_imports i
			cross join lateral jsonb_array_elements(i.contents->'attempts') imported(attempt)
			where i.issue_key = a.issue_key and i.plan_id::text = a.plan_id
			union all
			select c.contents->'attempt'
			from workflow_task_import_continuations c
			where c.issue_key = a.issue_key and c.run_id = a.id and c.contents->>'plan_id' = a.plan_id
		) saved(attempt)
		cross join lateral jsonb_array_elements(saved.attempt->'launches') l(launch)
		where a.issue_key = $1 and a.id = $2::uuid
		  and saved.attempt->>'id' = a.id::text and saved.attempt->>'task' = a.task_id
		  and saved.attempt->>'team_run' = a.team_run::text
		  and saved.attempt->>'legacy_task' <> '' and (saved.attempt->>'legacy_place')::int > 0
		  and ((l.launch->'placement') - array['repository_id', 'pull_id']) = $3::jsonb
	)`, issue, attempt, placement).Scan(&imported)
	return imported, err
}

func taskLaunchRepository(workflow *workflowstore.TaskWorkflow, task workflowstore.PlanTask, requested string) (string, error) {
	if task.Repository != "" {
		if requested != "" && !strings.EqualFold(requested, task.Repository) {
			return "", core.ErrReportStale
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
		return "", core.ErrReportStale
	}
	return capability.Repository, nil
}

func requireCurrentTaskLaunchTeam(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt) error {
	if !workflow.Open && workflow.HeldRetro(attempt) && attempt.TeamIssue == workflow.Issue {
		held := workflow.Attempt(workflow.PlanCustody.Attempt)
		if held == nil || !held.Current || held.ID != attempt.Authority.TeamPlanAttempt ||
			held.TeamProject != attempt.TeamProject || held.TeamRun != attempt.TeamRun {
			return core.ErrReportStale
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
		return core.ErrReportStale
	}
	approval.ID = task.ID
	return requireTaskSourceApproval(ctx, tx, workflow, approval)
}

func bindTaskLaunch(write *runReportWrite, input report.Binding, number int64, binding string) (any, error) {
	ctx := core.TaskDependencyContext(write.request.Context(), write.writer.CallerProject)
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, write.tx, write.Issue)
	if err != nil {
		return nil, err
	}
	a := workflow.Attempt(write.Run)
	if a == nil {
		return nil, errReportMissing
	}
	team, err := core.RunReportUUID("team_run", input.TeamRun)
	if err != nil {
		return nil, err
	}
	if !write.writer.ProvesProjectDaemon(a.TeamProject) {
		return nil, errReportDaemon
	}
	if a.TeamRun != team || !a.Current {
		return nil, core.ErrReportStale
	}
	slot := workflow.Slot(a.TaskKey)
	if slot == nil || input.ReadinessRevision != slot.ReadinessRevision {
		return nil, core.ErrReportStale
	}
	if err := requireCurrentTaskLaunchTeam(ctx, write.tx, workflow, a); err != nil {
		return nil, err
	}
	teamIssue := a.TeamIssue
	if teamIssue == "" {
		teamIssue = write.Issue
	}
	if err := requireUnstoppedTaskLaunch(ctx, write.tx, write.RunReportTarget, number, teamIssue); err != nil {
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
		return nil, core.Errorf(apicode.RunReportInput, "the task launch has an invalid session, agent, or legacy start ordinal")
	}
	opening := taskLaunchOpeningPull(workflow, a)
	placement, err := taskLaunchPlacement(ctx, write.tx, workflow, a, input, number, opening, write.defaultHead)
	if err != nil {
		return nil, err
	}
	if !workflow.CheckInputRevisionMatches(a, placement) {
		return nil, core.ErrReportStale
	}
	if input.Session != "" {
		if err := requireTaskArchitect(ctx, write.tx, write.Issue, input.Session, a); err != nil {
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
	if workflowstore.GeneratedMerger(a.TaskKey) && initialOrFailedTaskCheckout(a.LatestLaunch(), number) {
		identity, ok := workflow.MergerLaunchPullIdentity(a, placement)
		if !ok {
			return nil, core.ErrReportStale
		}
		if identity.Known() {
			current, err := readLockedTaskPullHead(ctx, write.tx, placement.Repository, placement.PullRequest)
			if err != nil {
				return nil, err
			}
			if current.Ambiguous || current.State != "open" || current.Head != placement.Revision ||
				current.InRepository == nil || !*current.InRepository ||
				current.RepositoryID != identity.RepositoryID || current.PullRequestID != identity.PullID {
				return nil, core.ErrReportStale
			}
			if a.PreparedPlacement != nil && number == 1 &&
				(placement.RepositoryID != identity.RepositoryID || placement.PullID != identity.PullID) {
				return nil, core.ErrReportStale
			}
			placement.RepositoryID, placement.PullID = identity.RepositoryID, identity.PullID
		}
	}
	agent := workflowstore.TaskLaunchAgent(input, a.Definition)
	launch := workflowstore.RunLaunch{Run: a.ID, Number: number, BindingID: binding, Session: input.Session, AgentKey: agent,
		Placement: placement, ReadinessRevision: slot.ReadinessRevision,
		DurableReports: core.V2Query[runLaunchBindingQuery](write.request).ReportWriteRoute != nil}
	confirmation, err := workflow.ConfirmTaskLaunch(ctx, write.tx, a, launch, write.reviewComparison, write.reviewComparisonSupported)
	if err != nil {
		return nil, taskWriteError(err)
	}
	if input.Session != "" && !hasBoundTaskSession(a, number) && workflow.StandaloneTestingBasis(a, placement) {
		if _, err := write.tx.Exec(ctx, `select check_states_owe($1)`, write.Issue); err != nil {
			return nil, err
		}
	}
	if err := workflow.RecordTaskRoleType(ctx, write.tx, a, number, input.RoleType); err != nil {
		return nil, taskWriteError(err)
	}
	if comparison := confirmation.ReviewComparison; comparison != nil && comparison.PreviousReceipt != "" {
		receipt, err := workflowstore.ReadRunReport(ctx, write.tx, workflow.Issue, a.Previous, comparison.PreviousReceipt)
		if err == nil {
			confirmation.PrecedingReview = &receipt
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
	}
	confirmation.TaskText, err = bindTaskText(ctx, write.tx, workflow, a.ID, number, input.TaskText, confirmation)
	if err != nil {
		return nil, err
	}
	return confirmation, nil
}

func (write *runReportWrite) anchorTaskPlacement(placement *report.Placement) error {
	pull := report.ResultPullRequest{Repository: placement.Repository, Number: placement.PullRequest}
	if read := write.pullRead; read != nil {
		if read.pull != pull || !read.launch {
			return core.ErrReportStale
		}
		sent := report.ResultPullRequest{RepositoryID: placement.RepositoryID, PullID: placement.PullID}
		repositoryID, pullID := cmp.Or(read.id.RepositoryID, sent.RepositoryID), cmp.Or(read.id.PullID, sent.PullID)
		switch {
		case read.conflict:
			return unconfirmedLaunchPull(pull, "GitHub's answers for the repository and the pull request name different repositories")
		case !sent.MatchesIdentity(cmp.Or(read.redirectedTo, repositoryID), pullID):
			return conflictingReportPull(&pull, "GitHub names IDs that differ from the IDs this launch must match")
		case repositoryID == 0 && pullID != 0 && read.redirectedTo != 0:
			return unconfirmedLaunchPull(pull, "the launch has its pull ID without its repository ID, and GitHub answers for the repository under another name")
		case repositoryID == 0 && pullID != 0:
			return unconfirmedLaunchPull(pull, "the launch has its pull ID without its repository ID, and GitHub did not answer with one")
		}
		placement.RepositoryID, placement.PullID = repositoryID, pullID
		return nil
	}
	return &runReportPullRead{pull: pull, launch: true}
}

func unconfirmedLaunchPull(pull report.ResultPullRequest, reason string) error {
	return core.Errorf(apicode.RunReportPullIdentityUnavailable,
		"Dispatch cannot confirm the identity of %s#%d yet: %s. No launch is stored. Confirm it again.",
		pull.Repository, pull.Number, reason)
}

func taskLaunchPlacement(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, a *workflowstore.TaskAttempt,
	input report.Binding, number int64, opening *report.ResultPullRequest, defaultHead taskLaunchHead) (*report.Placement, error) {
	requested, err := taskLaunchCapabilityRepository(workflow, a, input.Repository)
	if err != nil {
		return nil, err
	}
	if opening != nil && !strings.EqualFold(taskSourceRepository(workflow, workflowstore.PlanTask(a.Definition)), opening.Repository) {
		return nil, core.ErrReportStale
	}
	assigned := opening
	if assigned == nil && a.Definition.PullRequest > 0 {
		assigned = &report.ResultPullRequest{Repository: a.Definition.Repository, Number: a.Definition.PullRequest}
	}
	delivery, merge, production := workflow.ProductionMerge(a)
	if production {
		if delivery == nil || !commitid.Valid(merge) || commitid.Zero(merge) ||
			requested != "" && !strings.EqualFold(requested, delivery.Repository) {
			return nil, core.ErrReportStale
		}
		assigned = &report.ResultPullRequest{Repository: delivery.Repository, Number: delivery.Number}
		requested = delivery.Repository
	}
	if a.PreparedPlacement != nil && number == 1 {
		if production || assigned == nil || assigned.Number != a.PreparedPlacement.PullRequest ||
			!strings.EqualFold(assigned.Repository, a.PreparedPlacement.Repository) {
			return nil, core.ErrReportStale
		}
		if !assigned.MatchesIdentity(a.PreparedPlacement.RepositoryID, a.PreparedPlacement.PullID) {
			return nil, core.ErrReportStale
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
				return nil, core.ErrReportStale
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
	reviewInputs := report.IsReviewTaskRole(a.Definition.Role, a.Definition.Type) &&
		slices.ContainsFunc(a.Inputs, func(input workflowstore.AttemptInput) bool { return input.Attests })
	latest, err := retainedTaskLaunch(ctx, tx, workflow.Issue, a, number)
	if err != nil {
		return nil, err
	}
	if latest != nil {
		p := latest.Placement
		if p == nil || input.Repository != "" && !strings.EqualFold(input.Repository, p.Repository) ||
			input.Revision != "" && input.Revision != p.Revision || input.PullRequest != 0 && input.PullRequest != p.PullRequest {
			return nil, core.ErrReportStale
		}
		active := !latest.Retired && latest.Number == number && latest.Session != "" && latest.Session == input.Session
		if assigned != nil && (p.PullRequest != assigned.Number || !strings.EqualFold(p.Repository, assigned.Repository) ||
			!assigned.MatchesIdentity(p.RepositoryID, p.PullID) ||
			(production || !active) && (!commitid.Valid(currentHead) || p.Revision != currentHead)) {
			return nil, core.ErrReportStale
		}
		if initialOrFailedTaskCheckout(latest, number) && assigned == nil && p.PullRequest > 0 {
			if reviewInputs && workflow.ReviewInputPull(a, p) == nil {
				return nil, core.ErrReportStale
			}
			if !reviewInputs && input.PullRequest != 0 && input.Revision != "" {
				if pull := workflow.Pull(p.Repository, p.PullRequest); pull != nil && p.Revision != pull.Head {
					return nil, core.ErrReportStale
				}
			}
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
			return nil, core.ErrReportStale
		}
		place.Repository, place.PullRequest, place.Revision = strings.ToLower(assigned.Repository), assigned.Number, currentHead
		place.RepositoryID, place.PullID = assigned.RepositoryID, assigned.PullID
	} else if reviewInputs {
		pull := workflow.ReviewInputPull(a, place)
		if input.PullRequest != 0 && (pull == nil || input.PullRequest != pull.Number) {
			return nil, core.ErrReportStale
		}
		if pull != nil {
			place.PullRequest, place.Revision = pull.Number, pull.Head
		}
	} else if pull := workflow.Pull(place.Repository, place.PullRequest); pull != nil {
		if place.Revision != "" && place.Revision != pull.Head {
			return nil, core.ErrReportStale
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
		return nil, core.Errorf(apicode.RunReportInput, "the placement requires a valid repository, revision and pull request where applicable")
	}
	return place, nil
}

func preparedTaskLaunchPlacement(ctx context.Context, tx pgx.Tx, issue string, attempt *workflowstore.TaskAttempt,
	input report.Binding) (*report.Placement, error) {
	prepared := attempt.PreparedPlacement
	placement := prepared
	latest := attempt.LatestLaunch()
	if latest == nil && (input.Repository == "" || input.Revision == "" || input.PullRequest == 0) ||
		input.Repository != "" && !strings.EqualFold(input.Repository, placement.Repository) ||
		input.Revision != "" && input.Revision != placement.Revision ||
		input.PullRequest != 0 && input.PullRequest != placement.PullRequest {
		return nil, core.ErrReportStale
	}
	if latest != nil {
		if latest.Number != 1 || latest.Retired || latest.Placement == nil {
			return nil, core.ErrReportStale
		}
		confirmed := *latest.Placement
		if prepared.RepositoryID == 0 {
			confirmed.RepositoryID = 0
		}
		if prepared.PullID == 0 {
			confirmed.PullID = 0
		}
		if confirmed != *prepared {
			return nil, core.ErrReportStale
		}
		placement = latest.Placement
	}
	current, err := readLockedTaskPullHead(ctx, tx, placement.Repository, placement.PullRequest)
	if err != nil {
		return nil, err
	}
	if current.Repository != "" && (current.Ambiguous || !current.AttributionComplete || current.Issue != issue ||
		!strings.EqualFold(current.Repository, placement.Repository) || current.State != "open" || current.Head != placement.Revision ||
		current.InRepository == nil || !*current.InRepository ||
		!(report.ResultPullRequest{RepositoryID: prepared.RepositoryID, PullID: prepared.PullID}).MatchesIdentity(current.RepositoryID, current.PullRequestID) ||
		current.RepositoryID != 0 && placement.RepositoryID != 0 && placement.RepositoryID != current.RepositoryID ||
		current.PullRequestID != 0 && placement.PullID != 0 && placement.PullID != current.PullRequestID) {
		return nil, core.ErrReportStale
	}
	return placement, nil
}

func readLockedTaskPullHead(ctx context.Context, tx pgx.Tx, repository string, number int) (workflowstore.TaskPullHead, error) {
	var locked bool
	err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock_shared(`+store.PullRequestHeadLockKey+`)
		from (values ($2::bigint)) pr(number)`, repository, number).Scan(&locked)
	if err != nil {
		return workflowstore.TaskPullHead{}, err
	}
	if !locked {
		return workflowstore.TaskPullHead{}, core.ErrReportStale
	}
	return workflowstore.ReadTaskPullHead(ctx, tx, repository, number)
}

// taskReportDecision keeps the scheduler's rules (production checks on their recorded merge,
// review commits, the tester's own failure, held retros) and ReportCustody's rule that every
// current non-testing checker names the commit bound to its launch.
func taskReportDecision(workflow *workflowstore.TaskWorkflow, a *workflowstore.TaskAttempt, placement *report.Placement, facts report.Facts, historical, liveSubmission bool) (report.TaskDecision, int64, []string, error) {
	task := workflowstore.PlanTask(a.Definition)
	if facts.ReturnTo != nil || facts.Verdict != "" && facts.Verdict != "pass" && facts.Verdict != "fail" {
		return "", 0, nil, core.Errorf(apicode.RunReportInput, "a task report has a pass or fail verdict and no positional return")
	}
	if facts.Commit != "" && !commitid.Valid(facts.Commit) || task.ProducesWork() && facts.Commit == "" {
		return "", 0, nil, core.Errorf(apicode.RunReportInput, "the task requires an exact commit")
	}
	if source, production := workflow.ProductionSource(a); production {
		if source == nil {
			return "", 0, nil, core.ErrReportStale
		}
		_, merge, _ := workflow.ProductionMerge(a)
		if merge == "" || placement.Revision != merge {
			return "", 0, nil, core.ErrReportStale
		}
		if facts.Commit != merge {
			if liveSubmission && !historical {
				return "", 0, nil, core.Errorf(apicode.RunReportInput, "the production report must name its recorded merge commit %s", merge)
			}
			return "", 0, nil, core.ErrReportStale
		}
		if facts.Verdict == "" {
			return "", 0, nil, core.Errorf(apicode.RunReportInput, "the production check requires its verdict")
		}
		if facts.Verdict == "fail" {
			if len(facts.FailedTasks) != 0 && !slices.Equal(facts.FailedTasks, []string{source.Task}) {
				return "", 0, nil, core.Errorf(apicode.RunReportInput, "the production check must name the task it checked")
			}
			return report.TaskFail, 0, []string{source.ID}, nil
		}
		return report.TaskDecision(facts.Verdict), 0, nil, nil
	}
	reviewing := report.IsReviewTaskRole(task.Role, task.Type)
	if reviewing && placement.Revision != "" && facts.Commit == "" {
		return "", 0, nil, core.Errorf(apicode.RunReportInput, "a review task requires the commit it reviewed")
	}
	checking := reviewing || task.Checking()
	if checking && !task.ProducesWork() && placement.Revision != "" && facts.Commit != "" && facts.Commit != placement.Revision {
		if liveSubmission && !historical && !task.Testing() && a.Report == nil && workflow.InputsCurrent(a) {
			return "", 0, nil, core.Errorf(apicode.RunReportInput, "the check report must name the commit bound to this launch")
		}
		return "", 0, nil, core.ErrReportStale
	}
	if checking && !task.Testing() && facts.Verdict == "" {
		return "", 0, nil, core.Errorf(apicode.RunReportInput, "a review or acceptance task requires its verdict")
	}
	decision, serial := report.TaskPass, int64(0)
	if facts.Verdict == "fail" {
		decision = report.TaskFail
	}
	if task.Testing() && (historical || decision != report.TaskFail) {
		decision, serial = workflow.TestingDecision(a, placement, facts.Commit, historical)
	}
	if !historical && decision == report.TaskPass && !workflow.InputsCurrent(a) && !slices.ContainsFunc(workflow.FailureRounds, func(r workflowstore.TaskFailureRound) bool {
		return slices.Contains(r.Members, a.ID)
	}) {
		decision = report.TaskStale
	}
	if decision != report.TaskFail || workflow.HeldRetro(a) {
		return decision, serial, nil, nil
	}
	failed, valid := workflowstore.TaskFailureTargets(workflow, a, facts.FailedTasks)
	if !valid {
		return "", 0, nil, core.Errorf(apicode.RunReportInput, "the failing task must name the attested tasks it failed")
	}
	return decision, serial, failed, nil
}

func validateTaskMergeReport(ctx context.Context, q store.Queryer, workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt, slot *workflowstore.TaskSlot, placement *report.Placement, facts report.Facts) error {
	submitted := facts.PullRequest
	recordedMerge := submitted != nil && submitted.MergeCommit != ""
	merger := attempt.Definition.Role == "merger" && slot != nil && slot.Serves != nil
	if !merger || placement.PullRequest == 0 {
		if recordedMerge {
			return core.Errorf(apicode.RunReportInput, "only a merger reporting its assigned pull request may send merge_commit")
		}
		return nil
	}
	if submitted == nil && facts.Verdict == "fail" && facts.ReturnTo == nil {
		return validateMergerReturn(workflow, attempt, placement, facts)
	}
	if !recordedMerge || !commitid.Valid(submitted.MergeCommit) ||
		!strings.EqualFold(submitted.Repository, placement.Repository) || submitted.Number != placement.PullRequest ||
		facts.Verdict != "" || facts.ReturnTo != nil || len(facts.FailedTasks) != 0 {
		return core.Errorf(apicode.RunReportInput, "a merger report requires the head and merge commit of its assigned pull request, "+
			"or returns the work it merges with a failed verdict, its head and no pull_request")
	}
	pull := workflow.Pull(submitted.Repository, submitted.Number)
	if pull == nil || pull.State == "open" {
		return core.Errorf(apicode.RunReportConflict, "Dispatch has not recorded the assigned pull request's merge yet")
	}
	if !pull.Protected || pull.Head != facts.Commit || pull.Merge != submitted.MergeCommit {
		return core.Errorf(apicode.RunReportInput, "the merger report must match the assigned pull request's protected merge")
	}
	source := workflow.TaskResultAttempt(workflow.Slot(*slot.Serves))
	if source != nil && workflow.JoinedDeliveryOwed(pull, source.Report) {
		return core.Errorf(apicode.RunReportConflict, "Dispatch has not verified the reviewed component content in the assigned protected merge")
	}
	if !slices.ContainsFunc(attempt.Inputs, func(input workflowstore.AttemptInput) bool {
		source := workflow.Attempt(input.Attempt)
		return source != nil && source.TaskKey == *slot.Serves && source.Delivered && workflow.ReportedPull(source) == pull
	}) {
		return core.ErrReportStale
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
		return core.Errorf(apicode.RunReportConflict, "Dispatch has not recorded protected finalization for this issue and pull request")
	}
	return nil
}

// validateMergerReturn accepts a bound merger's return for a required check failure or an
// unresolved conflict at the assigned open pull's unchanged head and current base (R13, R23).
func validateMergerReturn(workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt, placement *report.Placement, facts report.Facts) error {
	source, pull, failed := workflow.MergerReturnChecks(attempt)
	if source == nil || source.Report == nil || !source.Current || source.Delivered || source.Decision != report.TaskPass {
		return core.Errorf(apicode.RunReportConflict, "the work this merger merges is no longer current and passing, so it has no unmerged work to return")
	}
	if pull == nil || pull.State != "open" || !strings.EqualFold(pull.Repository, placement.Repository) || pull.Number != placement.PullRequest {
		return core.Errorf(apicode.RunReportConflict, "a merger returns only the unmerged work of its assigned open pull request")
	}
	if facts.Commit != pull.Head {
		return core.Errorf(apicode.RunReportInput, "a merger's return names the assigned pull request's head %s", pull.Head)
	}
	if len(facts.FailedTasks) > 1 || len(facts.FailedTasks) == 1 && facts.FailedTasks[0] != source.Task && facts.FailedTasks[0] != source.TaskKey {
		return core.Errorf(apicode.RunReportInput, "a merger's return names no task other than the one it merges, %s", source.TaskKey)
	}
	if source.Report.Commit != pull.Head {
		return core.Errorf(apicode.RunReportConflict, "the assigned head %s is not the merged work's head %s, so the merger repairs what its base merge changed", pull.Head, source.Report.Commit)
	}
	if len(failed) == 0 && !workflow.MergerHasCurrentConflict(source, pull, placement) {
		return core.Errorf(apicode.RunReportConflict, "Dispatch has recorded no required check that failed at %s; "+
			"a merger reports an incidental defect without returning work", pull.Head)
	}
	return nil
}

type taskReportWrite struct {
	workflow   *workflowstore.TaskWorkflow
	attempt    *workflowstore.TaskAttempt
	decision   report.TaskDecision
	serial     int64
	failed     []string
	historical bool
}

func taskReportFor(write *runReportWrite, launch workflowstore.RunLaunch, facts report.Facts) (*taskReportWrite, error) {
	ctx := core.TaskDependencyContext(write.request.Context(), write.writer.CallerProject)
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, write.tx, write.Issue)
	if err != nil {
		return nil, err
	}
	a := workflow.Attempt(write.Run)
	if a == nil || launch.Session == "" || launch.Placement == nil {
		return nil, core.ErrReportStale
	}
	slot := workflow.Slot(a.TaskKey)
	latest := a.LatestLaunch()
	current := a.Current && latest != nil && latest.Number == launch.Number
	retainedOutside := workflow.RetainsOutsideLaunch(a, launch.Number)
	historical := workflow.RevokedByFold(a) || launch.Retired || !workflow.Open && !(current && workflow.HeldRetro(a)) && !retainedOutside ||
		slot != nil && (slot.ClosedAt != nil || slot.Cancelled)
	if !historical && !current {
		return nil, core.ErrReportStale
	}
	if !historical {
		if err := requireTaskReportTeam(ctx, write.tx, workflow, a, slot); err != nil {
			return nil, err
		}
		if retainedOutside {
			target := core.RunReportTarget{Issue: write.Issue, Run: write.Run}
			if err := requireUnstoppedTaskLaunch(ctx, write.tx, target, launch.Number, a.TeamIssue); err != nil {
				return nil, err
			}
		}
		if err := requireTaskArchitect(ctx, write.tx, write.Issue, launch.Session, a); err != nil {
			return nil, err
		}
	}
	if refused := report.ValidateRating(a.Definition.Role == "retro", facts); refused != nil {
		return nil, core.Errorf(apicode.RunReportInput, "%s", refused.Message)
	}
	if strings.TrimSpace(facts.Summary) == "" {
		return nil, core.Errorf(apicode.RunReportInput, "summary is required")
	}
	role := a.Definition.Role
	phase := report.HandoffPhase(role)
	if facts.Body == "" && phase != "" && role != "joiner" || facts.Body != "" && phase == "" {
		return nil, core.Errorf(apicode.RunReportInput, "the task report's handoff body does not match its role")
	}
	if facts.Body != "" {
		if refusal := report.ValidateBody(facts.Body); refusal != nil {
			return nil, core.Errorf(apicode.RunReportInput, "%s", refusal.Message)
		}
	}
	if err := validateTaskMergeReport(ctx, write.tx, workflow, a, slot, launch.Placement, facts); err != nil {
		return nil, err
	}
	decision, serial, failed, err := taskReportDecision(workflow, a, launch.Placement, facts, historical, true)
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
	return &taskReportWrite{workflow: workflow, attempt: a, decision: decision, serial: serial, failed: failed, historical: historical}, nil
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
			return core.RequireActiveTaskIssue(ctx, tx, workflow.Issue)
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
	receipt := report.Receipt{Issue: write.Issue, Run: write.Run, Launch: input.Launch, Session: launch.Session, Status: report.Historical, Facts: input.Facts}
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
	event, err := s.AppendEvent(ctx, write.tx, model.WorkflowTaskChanged.New(
		core.IssueOwner(write.Issue).Event("", author, nil), author, report.TaskChanged{Task: task.attempt.Task}))
	if err != nil {
		return report.Receipt{}, err
	}
	write.events = append(write.events, event)
	return receipt, core.BindRequestKeyRecovery(ctx, write.tx, core.RunReportRecovery{Receipt: receipt.ID, Answer: &receipt})
}

func (s *server) noticeUndecidedHistoricalTest(write *runReportWrite, attempt *workflowstore.TaskAttempt, receipt report.Receipt, placement *report.Placement) error {
	ctx := write.request.Context()
	architect, err := core.CurrentTaskArchitect(ctx, write.tx, write.Issue)
	if err != nil || architect == "" {
		return err
	}
	reason := "the report and launch identify no tested revision"
	if head := workflowstore.TestedHead(placement, receipt.Commit); head != "" {
		reason = fmt.Sprintf("the applicable check states at revision `%s` were inconclusive", head)
	}
	body := fmt.Sprintf("Dispatch kept tester report `%s` for task `%s` as history because %s. Dispatch will leave this report undecided.", receipt.ID, attempt.Task, reason)
	events, err := appendTaskNotices(ctx, write.tx, s.Deps.Events, write.Issue, []taskNoticeMessage{{session: architect, body: body}})
	write.events = append(write.events, events...)
	return err
}

func requireTaskArchitect(ctx context.Context, q store.Queryer, issue, session string, attempt *workflowstore.TaskAttempt) error {
	if attempt.Definition.Role != workflowstore.RoleAcceptance && attempt.Definition.Agent != "owner" {
		return nil
	}
	if attempt.TeamIssue != "" {
		issue = attempt.TeamIssue
	}
	assigned, err := core.CurrentTaskArchitect(ctx, q, issue)
	if err != nil {
		return err
	}
	if session != assigned {
		return core.Errorf(apicode.RunReportForbidden, "this task belongs to the issue's assigned architect")
	}
	return nil
}
