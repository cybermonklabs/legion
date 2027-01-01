package workflowstore

import (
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
)

// PlanningTaskKey identifies the issue's plan independently of its selected version.
const PlanningTaskKey = "@plan"

type (
	TaskTake       = report.TaskTake
	TaskGrant      = report.TaskGrant
	TaskCapability = report.TaskCapability
	TaskAuthority  = report.TaskAuthority
	TaskRelease    = report.TaskRelease
	LaunchEnd      = report.LaunchEnd
)

type storedTaskDefinition struct {
	PlanTask
	TaskAuthority
	CustodyPrevious *string          `json:"custody_previous,omitempty"`
	LaunchRoleTypes map[int64]string `json:"launch_role_types,omitempty"`
	RevokedByFold   bool             `json:"revoked_by_fold,omitempty"`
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

// Take grants one team the selected ready slot, or recovers its exact current grant.
func (w *TaskWorkflow) Take(ctx context.Context, tx pgx.Tx, taskKey, project string, take report.TaskTake, authority TaskAuthority, authorizeGrant func() error) (report.TaskGrant, bool, error) {
	slot, task := w.MatchTask(taskKey)
	if slot == nil || task == nil || slot.Key != task.TaskKey() {
		return report.TaskGrant{}, false, ErrTaskMissing
	}
	previous := w.Attempt(slot.Attempt)
	if w.RevokedByFold(previous) {
		return report.TaskGrant{}, false, ErrTaskStale
	}
	var keptTask, keptTeam, keptProject, attempt string
	var revision int64
	err := tx.QueryRow(ctx, `select task_key, team_run::text, team_project, readiness_revision, attempt::text
		from workflow_task_take_requests where issue_key = $1 and request_id = $2`, w.Issue, take.RequestID).
		Scan(&keptTask, &keptTeam, &keptProject, &revision, &attempt)
	switch {
	case err == nil:
		saved := w.Attempt(attempt)
		if saved == nil || slot.ClosedAt != nil || slot.Cancelled || slot.Attempt != attempt ||
			keptTask != slot.Key ||
			!taskTeamMatches(keptTeam, keptProject, take.TeamRun, project) || revision != take.ReadinessRevision ||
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
		return report.TaskGrant{Task: slot.Key, Attempt: attempt, TeamRun: keptTeam}, false, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return report.TaskGrant{}, false, err
	}
	if previous != nil && (!taskTeamMatches(previous.TeamRun, previous.TeamProject, take.TeamRun, project) ||
		!taskAuthorityMatches(previous.Authority, authority)) {
		return report.TaskGrant{}, false, fmt.Errorf("%w: held by team run %s", ErrTaskStale, previous.TeamRun)
	}
	if !slot.Ready || slot.ReadinessRevision != take.ReadinessRevision {
		return report.TaskGrant{}, false, ErrTaskStale
	}
	inputs, ready := w.taskInputs(*task, false)
	if !ready {
		return report.TaskGrant{}, false, ErrTaskStale
	}
	fix := ""
	replacingUnreported := previous != nil && previous.Report == nil
	released := w.releasedFix(slot)
	if replacingUnreported {
		fix = previous.FixCheck
	} else if released != nil {
		fix = released.FixCheck
	}
	dependencies, ready := w.DependencyInputs(*task)
	if !ready || !slices.Equal(dependencies, take.DependencyInputs) {
		return report.TaskGrant{}, false, ErrTaskStale
	}
	if err := authorizeGrant(); err != nil {
		return report.TaskGrant{}, false, err
	}
	if slot.Key == PlanningTaskKey {
		if _, err := tx.Exec(ctx, `insert into workflow_task_slots (issue_key, task_key, task_id)
			values ($1, $2, $2) on conflict (issue_key, task_key) do nothing`, w.Issue, PlanningTaskKey); err != nil {
			return report.TaskGrant{}, false, err
		}
	}
	taskForAttempt := *task
	taskForAttempt.DependencyInputs = dependencies
	id, err := w.insertTaskAttempt(ctx, tx, slot, taskForAttempt, take.TeamRun, project, inputs, fix, authority)
	if err != nil {
		return report.TaskGrant{}, false, err
	}
	if _, err := tx.Exec(ctx, `insert into workflow_task_take_requests
		(issue_key, request_id, task_key, team_run, team_project, readiness_revision, attempt)
		values ($1, $2, $3, $4, $5, $6, $7)`, w.Issue, take.RequestID, slot.Key, take.TeamRun, project, take.ReadinessRevision, id); err != nil {
		return report.TaskGrant{}, false, err
	}
	if replacingUnreported {
		if err := w.replaceUnreportedRoundMember(ctx, tx, previous, id); err != nil {
			return report.TaskGrant{}, false, err
		}
	}
	if released != nil {
		if err := w.adoptReleasedFix(ctx, tx, released, id); err != nil {
			return report.TaskGrant{}, false, err
		}
	}
	if err := w.replaceReleasedMember(ctx, tx, slot.Key, id, inputs); err != nil {
		return report.TaskGrant{}, false, err
	}
	return report.TaskGrant{Task: slot.Key, Attempt: id, TeamRun: take.TeamRun}, true, w.custodyChanged(ctx, tx, slot)
}

// RestartTasksForRepository replaces unfinished attempts that use the issue's repository, and
// answers the tasks whose run it ended.
// The caller holds the issue owner lock and changes the repository in the same transaction.
func RestartTasksForRepository(ctx context.Context, tx pgx.Tx, issue, corrected string) ([]string, error) {
	hasAttempts, err := IssueHasTaskAttempts(ctx, tx, issue)
	if err != nil || !hasAttempts {
		return nil, err
	}
	w, err := ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	var changed, ended []string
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
				return nil, err
			}
			if slices.ContainsFunc(a.Launches, func(launch AttemptLaunch) bool { return launch.Session != "" }) {
				ended = append(ended, slot.ID)
			}
		}
		unsettled := a.Report == nil || a.Decision == report.TaskWaiting
		fix := ""
		if unsettled {
			fix = a.FixCheck
		}
		next, err := w.newTaskAttempt(ctx, tx, slot, *task, a.TeamRun, a.TeamProject, a.Inputs, fix)
		if err != nil {
			return nil, err
		}
		if unsettled {
			if err := w.replaceUnreportedRoundMember(ctx, tx, a, next); err != nil {
				return nil, err
			}
		}
		changed = append(changed, slot.ID)
	}
	return ended, TaskReadinessChanged(ctx, tx, w.Plan, changed)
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
	task.DependencyInputs, _ = w.DependencyInputs(task)
	return w.insertTaskAttempt(ctx, tx, slot, task, team, project, inputs, fix, authority)
}

func (w *TaskWorkflow) insertTaskAttempt(ctx context.Context, tx pgx.Tx, slot *TaskSlot, task PlanTask, team, project string, inputs []AttemptInput, fix string, authority TaskAuthority) (string, error) {
	planID := ""
	version := 0
	if w.Plan != nil {
		planID = w.Plan.ID
		if w.Plan.Document != nil {
			version = w.Plan.Document.Version
		}
	}
	stored := storedTaskDefinition{PlanTask: task, TaskAuthority: authority}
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

func (w *TaskWorkflow) replaceUnreportedRoundMember(ctx context.Context, tx pgx.Tx, previous *TaskAttempt, next string) error {
	if round := w.byAttempt[previous.ID].round; round != "" {
		if err := w.linkRound(ctx, tx, next, round); err != nil {
			return err
		}
	}
	for _, r := range w.FailureRounds {
		i := slices.Index(r.Members, previous.ID)
		if i < 0 || slices.Contains(r.Released, previous.ID) {
			continue
		}
		r.Members[i] = next
		if err := w.saveFailureRound(ctx, tx, r); err != nil {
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

func (w *TaskWorkflow) adoptReleasedFix(ctx context.Context, tx pgx.Tx, released *TaskAttempt, next string) error {
	if err := w.linkRound(ctx, tx, next, w.byAttempt[released.ID].round); err != nil {
		return err
	}
	for i := range w.FailureRounds {
		r := &w.FailureRounds[i]
		member := slices.Index(r.Members, released.ID)
		if member < 0 || !slices.Contains(r.Released, released.ID) {
			continue
		}
		r.Members[member] = next
		r.Released = slices.DeleteFunc(r.Released, func(id string) bool { return id == released.ID })
		if err := w.saveFailureRound(ctx, tx, *r); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update workflow_task_ci_failures set fix = $4
			where issue_key = $1 and round = $2 and fix = $3`, w.Issue, r.ID, released.ID, next); err != nil {
			return err
		}
	}
	return nil
}

func (w *TaskWorkflow) replaceReleasedMember(ctx context.Context, tx pgx.Tx, key, attempt string, inputs []AttemptInput) error {
	for _, r := range w.FailureRounds {
		if !slices.ContainsFunc(inputs, func(in AttemptInput) bool { return in.Attests && slices.Contains(r.Inputs, in.Attempt) }) {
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

//carry:part task_launch_rules.go

//carry:part task_release.go

//carry:part task_launches.go
