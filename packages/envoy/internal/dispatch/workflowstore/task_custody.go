package workflowstore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

var (
	ErrTaskMissing            = errors.New("no task or attempt with that identity")
	ErrTaskStale              = errors.New("the task's saved authority or readiness is no longer current")
	ErrTaskExecutionAuthority = errors.New("only the task's executing daemon can record its launch observations")
	ErrTaskExecutionConflict  = errors.New("the launch already holds a different execution observation")
	ErrTaskScopeInput         = errors.New("scope evidence requires a stopped generation or a launch that never started")
	ErrTaskScopeConflict      = errors.New("the launch already holds different scope evidence")
	ErrTaskIssueClosed        = errors.New("the issue is closed, so its closed task stays closed")
	// ErrTaskHandbackMismatch refuses a hand back whose attempt, launch or binding differs from
	// what Dispatch holds; the team closes the task instead.
	ErrTaskHandbackMismatch = errors.New("the task's held attempt, launches or binding differ from the hand back")
)

type TaskTakeSuperseded struct{ Reason string }

func (e *TaskTakeSuperseded) Error() string { return e.Reason }

// PlanningTaskKey identifies the issue's plan independently of its selected version.
const PlanningTaskKey = "@plan"

type (
	TaskTake      = report.TaskTake
	TaskGrant     = report.TaskGrant
	TaskAuthority = report.TaskAuthority
	TaskRelease   = report.TaskRelease
	LaunchEnd     = report.LaunchEnd
)

type storedTaskDefinition struct {
	PlanTask
	TaskAuthority
	CustodyPrevious      *string            `json:"custody_previous,omitempty"`
	LaunchRoleTypes      map[int64]string   `json:"launch_role_types,omitempty"`
	RevokedByFold        bool               `json:"revoked_by_fold,omitempty"`
	TestedFailure        *testedTaskFailure `json:"tested_failure,omitempty"`
	CorrectionRepository string             `json:"correction_repository,omitempty"`
}

// RevokeFoldedTaskAttempts fences the source issue's selected attempts while leaving their release grants in place.
// The caller holds the issue owner lock and records the fold in the same transaction.
func RevokeFoldedTaskAttempts(ctx context.Context, tx pgx.Tx, issue string) error {
	_, err := tx.Exec(ctx, `update workflow_task_attempts a
		set task = jsonb_set(a.task, '{revoked_by_fold}', 'true'::jsonb)
		from workflow_task_slots s
		where s.issue_key = $1 and not s.cancelled
		  and a.issue_key = s.issue_key and a.task_key = s.task_key and a.id = s.attempt
		  and coalesce(nullif(a.task->>'team_issue', ''), a.issue_key) = a.issue_key
		  and a.task->'revoked_by_fold' is distinct from 'true'::jsonb`, issue)
	return err
}

func taskAuthorityMatches(authority, other TaskAuthority) bool {
	return authority.TeamIssue == other.TeamIssue && authority.TeamPlanAttempt == other.TeamPlanAttempt &&
		(authority.Capability == nil && other.Capability == nil ||
			authority.Capability != nil && other.Capability != nil && *authority.Capability == *other.Capability)
}

func taskTeamMatches(savedRun, savedProject, run, project string) bool {
	return savedRun == run && savedProject == project
}

type taskTakeAnswer struct {
	task, team, project, attempt, refusal    string
	revision                                 int64
	returned, refused, sameBody, legacyFence bool
}

func (w *TaskWorkflow) readTaskTakeAnswer(ctx context.Context, tx pgx.Tx, take report.TaskTake) (taskTakeAnswer, error) {
	var answer taskTakeAnswer
	err := tx.QueryRow(ctx, `select coalesce(r.task_key, ''), coalesce(r.team_run::text, ''), coalesce(r.team_project, ''),
			coalesce(r.return_readiness_revision, r.readiness_revision, 0), coalesce(r.attempt::text, ''),
			r.return_digest is not null, r.refusal is not null or f.refusal is not null,
			r.take_body is null or r.take_body = $3::jsonb or
				(r.attempt is not null and not ($3::jsonb ? 'architect_session')
					and r.take_body - 'architect_session' = $3::jsonb),
			coalesce(r.refusal->>'reason', ''),
			coalesce(r.attempt is null and not (r.take_body ? 'architect_session')
				and r.take_body = $3::jsonb - 'architect_session', false)
		from (values ($1::text, $2::uuid)) wanted(issue_key, request_id)
		left join workflow_task_take_requests r using (issue_key, request_id)
		left join workflow_task_return_refusals f using (issue_key, request_id)
		where r.request_id is not null or f.request_id is not null`, w.Issue, take.RequestID, take).
		Scan(&answer.task, &answer.team, &answer.project, &answer.revision, &answer.attempt, &answer.returned,
			&answer.refused, &answer.sameBody, &answer.refusal, &answer.legacyFence)
	return answer, err
}

func (a taskTakeAnswer) matches(task, project string, take report.TaskTake) bool {
	return a.task == task && taskTeamMatches(a.team, a.project, take.TeamRun, project) &&
		a.revision == take.ReadinessRevision
}

// SettleOutsideTake reads or refuses a request under the same owner lock as Take.
// It never grants custody, even when the old repository is current again.
func (w *TaskWorkflow) SettleOutsideTake(ctx context.Context, tx pgx.Tx, taskKey string,
	project, plan, architect string, take report.TaskTake, requireReady bool) (report.TaskTakeSettlement, error) {
	settlement := report.TaskTakeSettlement{RequestID: take.RequestID}
	slot, task := w.MatchTask(taskKey)
	if slot != nil {
		taskKey = slot.Key
	}
	answer, err := w.readTaskTakeAnswer(ctx, tx, take)
	switch {
	case err == nil:
		if !answer.matches(taskKey, project, take) || !answer.sameBody || answer.returned {
			return settlement, ErrTaskStale
		}
		if answer.refused {
			settlement.Refusal = answer.refusal
			return settlement, nil
		}
		saved := w.Attempt(answer.attempt)
		authority := TaskAuthority{TeamIssue: take.TeamIssue, TeamPlanAttempt: plan, Capability: take.Capability}
		if saved == nil || !taskAuthorityMatches(saved.Authority, authority) ||
			!slices.Equal(saved.Definition.DependencyInputs, take.DependencyInputs) {
			return settlement, ErrTaskStale
		}
		settlement.Grant = &report.TaskGrant{Task: answer.task, TeamRun: answer.team, Attempt: answer.attempt}
		return settlement, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return settlement, err
	}
	if slot == nil || task == nil || taskKey != task.TaskKey() {
		return settlement, ErrTaskMissing
	}
	repository := w.TaskTakeRepository(*task)
	if repository == "" || take.Capability.Role != task.Role || !w.Open || slot.Cancelled || slot.ClosedAt != nil {
		return settlement, ErrTaskStale
	}
	if requireReady && (!slot.Ready || slot.ReadinessRevision != take.ReadinessRevision || !slices.Equal(slot.DependencyInputs, take.DependencyInputs)) {
		return settlement, nil
	}
	switch {
	case !strings.EqualFold(repository, take.Capability.Repository):
		settlement.Refusal = "the task requires a different repository"
	case take.ArchitectSession != "" && take.ArchitectSession != architect:
		settlement.Refusal = "the architect that reserved the task no longer holds its role"
	default:
		return settlement, nil
	}
	_, err = tx.Exec(ctx, `insert into workflow_task_take_requests
		(issue_key, request_id, task_key, team_run, team_project, readiness_revision, take_body, refusal)
		values ($1, $2, $3, $4, $5, $6, $7::jsonb, jsonb_build_object('reason', $8::text))`,
		w.Issue, take.RequestID, slot.Key, take.TeamRun, project, take.ReadinessRevision, take, settlement.Refusal)
	return settlement, err
}

// Take grants one team the selected ready slot, or recovers its exact current grant.
func (w *TaskWorkflow) Take(ctx context.Context, tx pgx.Tx, taskKey, project string, take report.TaskTake, authority TaskAuthority,
	legacy bool, legacyRetry *report.TaskRetry, authorizeGrant func() error,
) (report.TaskGrant, bool, error) {
	slot, task := w.MatchTask(taskKey)
	if slot == nil || task == nil || slot.Key != task.TaskKey() {
		return report.TaskGrant{}, false, ErrTaskMissing
	}
	previous := w.Attempt(slot.Attempt)
	if w.RevokedByFold(previous) {
		return report.TaskGrant{}, false, ErrTaskStale
	}
	answer, err := w.readTaskTakeAnswer(ctx, tx, take)
	switch {
	case err == nil:
		if !answer.matches(slot.Key, project, take) || answer.returned && (!legacy || answer.revision <= 0) {
			return report.TaskGrant{}, false, ErrTaskStale
		}
		if answer.refused && (answer.sameBody || answer.legacyFence) && answer.refusal != "" {
			return report.TaskGrant{}, false, &TaskTakeSuperseded{Reason: answer.refusal}
		}
		saved := w.Attempt(answer.attempt)
		if answer.refused || saved == nil || slot.ClosedAt != nil || slot.Cancelled || slot.Attempt != answer.attempt ||
			!taskAuthorityMatches(saved.Authority, authority) || !slices.Equal(saved.Definition.DependencyInputs, take.DependencyInputs) {
			return report.TaskGrant{}, false, ErrTaskStale
		}
		if saved.TeamIssue != "" && saved.TeamIssue != w.Issue {
			latest := saved.LatestLaunch()
			retained := latest != nil && (w.RetainedOutsideLaunchReady(saved, latest.Number) ||
				w.PreparedOutsideRegistrationReady(saved, latest.Number, slot.ReadinessRevision))
			if !w.OutsideGrantRecoverable(saved) && !retained {
				return report.TaskGrant{}, false, ErrTaskStale
			}
			if err := authorizeGrant(); err != nil {
				return report.TaskGrant{}, false, err
			}
		} else if !w.Open && !w.HeldRetro(saved) {
			return report.TaskGrant{}, false, ErrTaskStale
		}
		return report.TaskGrant{Task: slot.Key, Attempt: answer.attempt, TeamRun: answer.team}, false, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return report.TaskGrant{}, false, err
	}
	corrected := w.canRetakeCorrectedOutsideTask(slot, *task, previous)
	if previous != nil {
		sameCustody := taskAuthorityMatches(previous.Authority, authority)
		if corrected {
			sameCustody = previous.TeamIssue == authority.TeamIssue &&
				previous.Authority.TeamPlanAttempt == authority.TeamPlanAttempt &&
				authority.Capability != nil && authority.Capability.Role == task.Role &&
				strings.EqualFold(authority.Capability.Repository, w.TaskTakeRepository(*task))
		}
		if !taskTeamMatches(previous.TeamRun, previous.TeamProject, take.TeamRun, project) || !sameCustody {
			return report.TaskGrant{}, false, fmt.Errorf("%w: held by team run %s", ErrTaskStale, previous.TeamRun)
		}
	}
	if legacyRetry != nil {
		take.Retry = legacyRetry
		grant, err := w.RetryTask(ctx, tx, taskKey, project, take, func(*TaskAttempt, PlanTask) error {
			return authorizeGrant()
		})
		if err != nil {
			return report.TaskGrant{}, false, err
		}
		return grant, true, w.recordTaskTake(ctx, tx, project, take, grant)
	}
	if !slot.Ready || slot.ReadinessRevision != take.ReadinessRevision {
		return report.TaskGrant{}, false, ErrTaskStale
	}
	inputs, ready := w.taskInputs(*task, false)
	if !ready {
		return report.TaskGrant{}, false, ErrTaskStale
	}
	replaced := w.releasedFix(slot)
	if previous != nil && previous.Report == nil {
		replaced = previous
	}
	fix := ""
	if replaced != nil {
		fix = replaced.FixCheck
	}
	dependencies, ready := w.DependencyInputs(*task)
	if !ready || !slices.Equal(dependencies, take.DependencyInputs) {
		return report.TaskGrant{}, false, ErrTaskStale
	}
	if err := authorizeGrant(); err != nil {
		return report.TaskGrant{}, false, err
	}
	if corrected {
		if launch := previous.LatestLaunch(); launch != nil && !launch.Retired {
			if err := RetireRunLaunch(ctx, tx, w.Issue, previous.ID, launch.Number, report.RepositoryCorrected); err != nil {
				return report.TaskGrant{}, false, err
			}
		}
	}
	if slot.Key == PlanningTaskKey {
		if _, err := tx.Exec(ctx, `insert into workflow_task_slots (issue_key, task_key, task_id)
			values ($1, $2, $2) on conflict (issue_key, task_key) do nothing`, w.Issue, PlanningTaskKey); err != nil {
			return report.TaskGrant{}, false, err
		}
	}
	taskForAttempt := *task
	taskForAttempt.DependencyInputs = dependencies
	selected := storedTaskDefinition{PlanTask: taskForAttempt, TaskAuthority: authority}
	if corrected {
		selected.CorrectionRepository = authority.Capability.Repository
	}
	id, err := w.insertTaskAttempt(ctx, tx, slot, selected, take.TeamRun, project, inputs, fix)
	if err != nil {
		return report.TaskGrant{}, false, err
	}
	grant := report.TaskGrant{Task: slot.Key, Attempt: id, TeamRun: take.TeamRun}
	if err := w.recordTaskTake(ctx, tx, project, take, grant); err != nil {
		return report.TaskGrant{}, false, err
	}
	if replaced != nil {
		if err := w.replaceRoundMember(ctx, tx, replaced, id); err != nil {
			return report.TaskGrant{}, false, err
		}
	}
	if err := w.replaceReleasedMember(ctx, tx, slot.Key, id, inputs); err != nil {
		return report.TaskGrant{}, false, err
	}
	return grant, true, w.custodyChanged(ctx, tx, slot)
}

func (w *TaskWorkflow) recordTaskTake(ctx context.Context, tx pgx.Tx, project string, take report.TaskTake, grant report.TaskGrant) error {
	var basis *report.TaskTake
	if take.Retry == nil && take.TeamIssue != "" && take.TeamIssue != w.Issue {
		basis = &take
	}
	_, err := tx.Exec(ctx, `insert into workflow_task_take_requests
		(issue_key, request_id, task_key, team_run, team_project, readiness_revision, attempt, take_body)
		values ($1, $2, $3, $4, $5, $6, $7, $8::jsonb)`, w.Issue, take.RequestID, grant.Task, take.TeamRun, project, take.ReadinessRevision, grant.Attempt, basis)
	return err
}

// RestartTasksForRepository replaces unfinished attempts that use the issue's repository.
// The caller holds the issue owner lock and changes the repository in the same transaction.
func RestartTasksForRepository(ctx context.Context, tx pgx.Tx, issue, corrected string) error {
	hasAttempts, err := IssueHasTaskAttempts(ctx, tx, issue)
	if err != nil || !hasAttempts {
		return err
	}
	w, err := ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		return err
	}
	var changed []string
	for i := range w.Tasks {
		slot := &w.Tasks[i]
		task := w.Plan.TaskByKey(slot.Key)
		a := w.Attempt(slot.Attempt)
		if task == nil || !w.usesIssueRepository(*task) || a == nil || !a.Current ||
			!w.usesIssueRepository(PlanTask(a.Definition)) || a.TeamIssue != "" && a.TeamIssue != issue ||
			a.PassStands || a.Delivered || slot.CompletedWithoutCommit {
			continue
		}
		launch := a.LatestLaunch()
		placement := a.PreparedPlacement
		if launch != nil && launch.Placement != nil {
			placement = launch.Placement
		}
		if placement != nil && placement.Repository != "" && (strings.EqualFold(placement.Repository, corrected) ||
			w.Repository == nil || !strings.EqualFold(placement.Repository, *w.Repository)) {
			continue
		}
		if launch != nil && !launch.Retired {
			if err := RetireRunLaunch(ctx, tx, issue, a.ID, launch.Number, report.RepositoryCorrected); err != nil {
				return err
			}
		}
		unsettled := a.Report == nil || a.Decision == report.TaskWaiting
		fix := ""
		if unsettled {
			fix = a.FixCheck
		}
		selected := w.taskAttemptDefinition(*task, a.Authority)
		selected.CorrectionRepository = corrected
		next, err := w.insertTaskAttempt(ctx, tx, slot, selected, a.TeamRun, a.TeamProject, a.Inputs, fix)
		if err != nil {
			return err
		}
		if unsettled {
			if err := w.replaceRoundMember(ctx, tx, a, next); err != nil {
				return err
			}
		}
		changed = append(changed, slot.ID)
	}
	return TaskReadinessChanged(ctx, tx, w.Plan, changed)
}

func (w *TaskWorkflow) usesIssueRepository(task PlanTask) bool {
	opening, _ := w.TaskOpeningPull(task)
	return task.Repository == "" && task.PullRequest == 0 && opening == nil
}

func (w *TaskWorkflow) newTaskAttempt(ctx context.Context, tx pgx.Tx, slot *TaskSlot, task PlanTask, team, project string, inputs []AttemptInput, fix string) (string, error) {
	authority := TaskAuthority{}
	if previous := w.Attempt(slot.Attempt); previous != nil {
		authority = previous.Authority
	}
	return w.insertTaskAttempt(ctx, tx, slot, w.taskAttemptDefinition(task, authority), team, project, inputs, fix)
}

// RetryTask checks the holder's exact return decision and opens its next attempt under the task take lock.
func (w *TaskWorkflow) RetryTask(ctx context.Context, tx pgx.Tx, key, project string, take report.TaskTake,
	authorize func(*TaskAttempt, PlanTask) error,
) (report.TaskGrant, error) {
	retry := take.Retry
	slot, task := w.MatchTask(key)
	if slot == nil || task == nil || task.TaskKey() != slot.Key {
		return report.TaskGrant{}, ErrTaskMissing
	}
	source := w.Attempt(slot.Attempt)
	if source == nil || source.ID != retry.Attempt || slot.ClosedAt != nil || slot.Cancelled ||
		!taskTeamMatches(source.TeamRun, source.TeamProject, take.TeamRun, project) ||
		cmp.Or(source.TeamIssue, w.Issue) != cmp.Or(take.TeamIssue, w.Issue) {
		return report.TaskGrant{}, fmt.Errorf("%w: the failed attempt's holder changed", ErrTaskStale)
	}
	if !w.returnableAttempt(source) || slot.ReadinessRevision != take.ReadinessRevision ||
		source.Report.ID != retry.Receipt || !slices.Equal(source.Inputs, retry.Inputs) {
		return report.TaskGrant{}, fmt.Errorf("%w: the failed attempt or its inputs changed", ErrTaskStale)
	}
	if w.heldByMerger(source) {
		return report.TaskGrant{}, fmt.Errorf("%w: a merger still holds the failed attempt", ErrTaskStale)
	}
	dependencies, ready := w.DependencyInputs(*task)
	if !ready || !slices.Equal(dependencies, take.DependencyInputs) {
		return report.TaskGrant{}, fmt.Errorf("%w: the task's dependency inputs changed", ErrTaskStale)
	}
	if retry.Round == nil || retry.Round.Superseded {
		return report.TaskGrant{}, fmt.Errorf("%w: the failure round changed", ErrTaskStale)
	}
	i := slices.IndexFunc(w.FailureRounds, func(round TaskFailureRound) bool {
		return round.ID == retry.Round.ID && slices.Contains(round.Failed, source.ID)
	})
	if i < 0 || !sameFailureRound(w.FailureRounds[i], *retry.Round) {
		return report.TaskGrant{}, fmt.Errorf("%w: the failure round changed", ErrTaskStale)
	}
	round := &w.FailureRounds[i]
	if !w.roundInputsCurrent(*round) || !slices.Equal(w.roundFindings(*round, source.ID), retry.Findings) {
		return report.TaskGrant{}, fmt.Errorf("%w: the failure round's inputs or findings changed", ErrTaskStale)
	}
	ci := w.currentCIReturns(source, round.ID)
	if !slices.Equal(ci, retry.CI) {
		return report.TaskGrant{}, fmt.Errorf("%w: the applicable CI result changed", ErrTaskStale)
	}
	fix := ""
	if len(ci) > 0 {
		fix = ci[0].Check
	} else if len(retry.Findings) == 0 || slices.ContainsFunc(round.Members, func(id string) bool {
		return !w.roundMemberSettled(*round, w.Attempt(id))
	}) {
		return report.TaskGrant{}, fmt.Errorf("%w: the confirmed checks have not settled a failure for this attempt", ErrTaskStale)
	}
	if err := authorize(source, *task); err != nil {
		return report.TaskGrant{}, err
	}
	taskForAttempt := *task
	taskForAttempt.DependencyInputs = dependencies
	selected := storedTaskDefinition{PlanTask: taskForAttempt, TaskAuthority: source.Authority}
	id, err := w.insertTaskAttempt(ctx, tx, slot, selected, source.TeamRun, source.TeamProject, source.Inputs, fix)
	if err != nil {
		return report.TaskGrant{}, err
	}
	if err := w.linkRound(ctx, tx, id, round.ID); err != nil {
		return report.TaskGrant{}, err
	}
	if err := w.storeReturnFindings(ctx, tx, id, w.returnFindings(*round, source, retry.Findings, fix != "")); err != nil {
		return report.TaskGrant{}, err
	}
	if fix != "" {
		for _, result := range ci {
			tag, err := tx.Exec(ctx, `with recorded_failure as (
				delete from workflow_task_pending_ci_failures
				where issue_key = $1 and source = $2 and lower(repo) = lower($3) and check_id = $4
				  and head = $6 and event_cursor = $7 and round = $8
				returning issue_key, source, round, repo, head, check_id, serial, ci_result_id, log_url, job_name, event_cursor
			)
			insert into workflow_task_ci_failures
				(issue_key, source, fix, round, repo, head, check_id, serial, ci_result_id, log_url, job_name, event_cursor)
			select issue_key, source, $5::uuid, round, repo, head, check_id, serial, ci_result_id, log_url, job_name, event_cursor
			from recorded_failure`, w.Issue, source.ID, result.Repository, result.Check, id, result.Head, result.Cursor, round.ID)
			if err != nil {
				return report.TaskGrant{}, err
			}
			if tag.RowsAffected() != 1 {
				return report.TaskGrant{}, fmt.Errorf("the checked CI failure %s could not be linked to its fix", result.Check)
			}
		}
		round.Members = unionTaskIDs(round.Members, []string{id})
		if err := w.saveFailureRound(ctx, tx, *round); err != nil {
			return report.TaskGrant{}, err
		}
	}
	slot.Attempt, source.Current = id, false
	w.byAttempt[id] = taskAttemptState{round: round.ID}
	w.addAttempt(TaskAttempt{ID: id, Task: task.ID, TaskKey: slot.Key, TeamRun: source.TeamRun, TeamProject: source.TeamProject,
		TeamIssue: source.TeamIssue, Authority: source.Authority, Previous: source.ID, Current: true, FixCheck: fix})
	if err := w.FinishFailureRounds(ctx, tx); err != nil {
		return report.TaskGrant{}, err
	}
	return report.TaskGrant{Task: slot.Key, Attempt: id, TeamRun: take.TeamRun}, w.custodyChanged(ctx, tx, slot)
}

func (w *TaskWorkflow) returnFindings(round TaskFailureRound, source *TaskAttempt, findings []string, ciFix bool) []string {
	for _, member := range round.Members {
		check := w.Attempt(member)
		if check != nil && check.Report != nil && check.Decision == report.TaskPass &&
			PlanTask(check.Definition).Checking() && slices.Contains(round.Reports, check.Report.ID) &&
			slices.Contains(check.Inputs, AttemptInput{Attempt: source.ID, Attests: true}) {
			findings = unionTaskIDs(slices.Clone(findings), []string{check.Report.ID})
		}
	}
	if (ciFix || source.FixCheck != "") && slices.Contains(round.Reports, source.Report.ID) {
		findings = unionTaskIDs(slices.Clone(findings), []string{source.Report.ID})
	}
	return findings
}

func (w *TaskWorkflow) storeReturnFindings(ctx context.Context, tx pgx.Tx, attempt string, findings []string) error {
	_, err := tx.Exec(ctx, `update workflow_task_attempts set task = jsonb_set(task, '{return_findings}', to_jsonb(coalesce($3::text[], '{}')))
		where issue_key = $1 and id = $2`, w.Issue, attempt, findings)
	return err
}

func sameFailureRound(a, b TaskFailureRound) bool {
	return a.ID == b.ID && slices.Equal(a.Inputs, b.Inputs) && slices.Equal(a.Members, b.Members) &&
		slices.Equal(a.Failed, b.Failed) && slices.Equal(a.Reports, b.Reports) && slices.Equal(a.Released, b.Released)
}

func (w *TaskWorkflow) taskAttemptDefinition(task PlanTask, authority TaskAuthority) storedTaskDefinition {
	task.DependencyInputs, _ = w.DependencyInputs(task)
	return storedTaskDefinition{PlanTask: task, TaskAuthority: authority}
}

func (w *TaskWorkflow) insertTaskAttempt(ctx context.Context, tx pgx.Tx, slot *TaskSlot, stored storedTaskDefinition, team, project string, inputs []AttemptInput, fix string) (string, error) {
	planID := ""
	version := 0
	if w.Plan != nil {
		planID = w.Plan.ID
		if w.Plan.Document != nil {
			version = w.Plan.Document.Version
		}
	}
	task, authority := stored.PlanTask, stored.TaskAuthority
	if authority.TeamIssue != "" && authority.TeamIssue != w.Issue {
		if slot.Attempt == "" {
			stored.CustodyPrevious = new("")
		} else if held := w.Attempt(slot.Attempt); held != nil && held.TaskKey == slot.Key &&
			taskTeamMatches(held.TeamRun, held.TeamProject, team, project) && taskAuthorityMatches(held.Authority, authority) {
			stored.CustodyPrevious = new(held.ID)
		}
	}
	previous := slot.Attempt
	if previous == "" {
		for i := len(w.Attempts) - 1; i >= 0; i-- {
			if w.Attempts[i].TaskKey == slot.Key {
				previous = w.Attempts[i].ID
				break
			}
		}
	}
	if stored.CorrectionRepository == "" && previous != "" && w.usesIssueRepository(task) {
		stored.CorrectionRepository = w.byAttempt[previous].correctionRepository
	}
	var id string
	if err := tx.QueryRow(ctx, `insert into workflow_task_attempts
		(issue_key, task_key, task_id, team_run, team_project, plan_id, plan_version, task, previous_attempt, fix_check, failure_round)
		values ($1, $2, $3, $4, $5, $6, $7,
			$8::jsonb || jsonb_build_object('team_seq', (select last_seq from issues where key = coalesce(nullif($8::jsonb->>'team_issue', ''), $1) and closed_at is null)),
			nullif($9::text, '')::uuid, nullif($10, ''),
			case when $11 then (
				select id from workflow_task_failure_rounds
				where issue_key = $1 and nullif($9::text, '')::uuid = any(failed) and finished_at is not null and merged_into is null
				order by finished_at desc, id limit 1
			) end) returning id::text`,
		w.Issue, slot.Key, task.ID, team, project, planID, version, stored, previous, fix,
		slot.Attempt == "" && slot.ReleaseID != "" && previous != "").Scan(&id); err != nil {
		return "", err
	}
	if len(inputs) > 0 {
		ids := make([]string, len(inputs))
		attests := make([]bool, len(inputs))
		for i, input := range inputs {
			ids[i], attests[i] = input.Attempt, input.Attests
		}
		if _, err := tx.Exec(ctx, `insert into workflow_task_attempt_inputs (issue_key, attempt, input_attempt, attests)
			select $1, $2, u.id::uuid, u.attests from unnest($3::text[], $4::boolean[]) u(id, attests)`, w.Issue, id, ids, attests); err != nil {
			return "", err
		}
	}
	_, err := tx.Exec(ctx, `update workflow_task_slots set attempt = $3, result_attempt = null
		where issue_key = $1 and task_key = $2`, w.Issue, slot.Key, id)
	return id, err
}

func (w *TaskWorkflow) replaceRoundMember(ctx context.Context, tx pgx.Tx, previous *TaskAttempt, next string) error {
	if _, err := tx.Exec(ctx, `update workflow_task_attempts replacement
		set failure_round = coalesce(prior.failure_round, replacement.failure_round),
		    task = case when prior.task ? 'return_findings'
		                then jsonb_set(replacement.task, '{return_findings}', prior.task->'return_findings')
		                else replacement.task end
		from workflow_task_attempts prior
		where replacement.issue_key = $1 and replacement.id = $3
		  and prior.issue_key = replacement.issue_key and prior.id = $2
		  and (prior.failure_round is not null or prior.task ? 'return_findings')`,
		w.Issue, previous.ID, next); err != nil {
		return err
	}
	for i := range w.FailureRounds {
		r := &w.FailureRounds[i]
		member := slices.Index(r.Members, previous.ID)
		if member < 0 {
			continue
		}
		r.Members[member] = next
		r.Released = slices.DeleteFunc(r.Released, func(id string) bool { return id == previous.ID })
		if err := w.saveFailureRound(ctx, tx, *r); err != nil {
			return err
		}
		if previous.FixCheck != "" {
			if _, err := tx.Exec(ctx, `update workflow_task_ci_failures set fix = $4
				where issue_key = $1 and round = $2 and fix = $3`, w.Issue, r.ID, previous.ID, next); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *TaskWorkflow) releasedFix(slot *TaskSlot) *TaskAttempt {
	if slot.Attempt != "" {
		return nil
	}
	owner := w.ReleaseOwner(slot)
	if owner == nil || owner.Report != nil || owner.FixCheck == "" || w.byAttempt[owner.ID].round == "" ||
		!slices.ContainsFunc(w.FailureRounds, func(r TaskFailureRound) bool {
			return slices.Contains(r.Members, owner.ID) && slices.Contains(r.Released, owner.ID)
		}) {
		return nil
	}
	return owner
}

func (w *TaskWorkflow) replaceReleasedMember(ctx context.Context, tx pgx.Tx, key, attempt string, inputs []AttemptInput) error {
	for _, r := range w.FailureRounds {
		if !slices.ContainsFunc(inputs, func(in AttemptInput) bool { return in.Attests && w.attemptOrLater(in.Attempt, r.Inputs) }) {
			continue
		}
		if !slices.ContainsFunc(r.Released, func(id string) bool { return w.Attempt(id).TaskKey == key }) {
			continue
		}
		if _, err := tx.Exec(ctx, `update workflow_task_failure_rounds set members = array_append(members, $3)
			where issue_key = $1 and id = $2 and not ($3 = any(members))`, w.Issue, r.ID, attempt); err != nil {
			return err
		}
	}
	return nil
}

func (w *TaskWorkflow) attemptOrLater(id string, of []string) bool {
	a := w.Attempt(id)
	if a == nil {
		return false
	}
	if slices.Contains(of, a.ID) {
		return true
	}
	for previous := range w.earlierAttempts(a) {
		if previous.TaskKey != a.TaskKey {
			return false
		}
		if slices.Contains(of, previous.ID) {
			return true
		}
	}
	return false
}

//carry:part task_launch_rules.go

//carry:part task_release.go

//carry:part task_launches.go
