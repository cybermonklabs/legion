package workflowstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
)

var (
	ErrTaskMissing            = errors.New("no task or attempt with that identity")
	ErrTaskStale              = errors.New("the task's saved authority or readiness is no longer current")
	ErrTaskExecutionAuthority = errors.New("only the task's executing daemon can record its launch observations")
	ErrTaskExecutionConflict  = errors.New("the launch already holds a different execution observation")
	ErrTaskScopeInput         = errors.New("scope evidence requires a stopped generation or a launch that never started")
	ErrTaskScopeConflict      = errors.New("the launch already holds different scope evidence")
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
		if take.Retry != nil {
			return report.TaskGrant{}, false, ErrTaskStale
		}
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
	if slot.ReadinessRevision != take.ReadinessRevision || take.Retry == nil && !slot.Ready {
		return report.TaskGrant{}, false, ErrTaskStale
	}
	inputs, ready := w.taskInputs(*task)
	if !ready {
		return report.TaskGrant{}, false, ErrTaskStale
	}
	var round string
	if basis := take.Retry; basis != nil {
		if !w.Open || slot.ClosedAt != nil || slot.Cancelled || previous == nil || previous.ID != basis.Attempt ||
			!previous.Current || previous.Delivered || basis.ExpectedRevision != w.Revision ||
			!sameAttemptInputs(basis.Inputs, inputs) || !sameAttemptInputs(previous.Inputs, inputs) {
			return report.TaskGrant{}, false, ErrTaskStale
		}
		if basis.Round != "" {
			round, err = w.retryRound(previous, basis)
			if err != nil {
				return report.TaskGrant{}, false, err
			}
		} else if w.failedInOpenRound(previous.ID) {
			return report.TaskGrant{}, false, ErrTaskStale
		}
	}
	fix := ""
	replacingUnreported := take.Retry == nil && previous != nil && previous.Report == nil
	if replacingUnreported {
		fix = previous.FixCheck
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
	var id string
	if take.Retry != nil && take.Retry.CI != nil {
		id, err = w.takeCIRetry(ctx, tx, slot, previous, round, take.Retry.CI)
	} else {
		taskForAttempt := *task
		taskForAttempt.DependencyInputs = dependencies
		id, err = w.insertTaskAttempt(ctx, tx, slot, taskForAttempt, take.TeamRun, project, inputs, fix, authority)
	}
	if err != nil {
		return report.TaskGrant{}, false, err
	}
	if take.Retry != nil && id != previous.ID && previous.TeamIssue != "" && previous.TeamIssue != w.Issue {
		// The executing daemon uses retirement to identify the exact scope it must end.
		if launch := previous.LatestLaunch(); launch != nil && !launch.Retired {
			if err := RetireRunLaunch(ctx, tx, w.Issue, previous.ID, launch.Number, launch.EndResult); err != nil {
				return report.TaskGrant{}, false, err
			}
		}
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
	if round != "" && take.Retry.CI == nil {
		if err := w.linkRound(ctx, tx, id, round); err != nil {
			return report.TaskGrant{}, false, err
		}
		slot.Attempt = id
		if err := w.FinishFailureRounds(ctx, tx); err != nil {
			return report.TaskGrant{}, false, err
		}
	}
	if err := w.replaceReleasedMember(ctx, tx, slot.Key, id, inputs); err != nil {
		return report.TaskGrant{}, false, err
	}
	return report.TaskGrant{Task: slot.Key, Attempt: id, TeamRun: take.TeamRun}, true, w.custodyChanged(ctx, tx, slot)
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
		values ($1, $2, $3, $4, $5, $6, $7, $8, nullif($9::text, '')::uuid, nullif($10, ''),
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
		if err := w.saveFailureRound(ctx, tx, &r); err != nil {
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

// OutsideGrantRecoverable checks the eligibility of an existing grant after
// the caller and source approval have been checked. A team can retain custody
// of a selected plan without having started a planner.
func (w *TaskWorkflow) OutsideGrantRecoverable(a *TaskAttempt) bool {
	if a != nil && a.TaskKey == PlanningTaskKey && w.Plan != nil && a.LatestLaunch() == nil {
		slot := w.PlanCustody
		return w.Open && slot.Attempt == a.ID && slot.ClosedAt == nil && !slot.Cancelled &&
			a.Current && !w.RevokedByFold(a) && a.Report == nil && !w.InputsHeld(a.TaskKey, a.ID, a.Inputs)
	}
	return w.LaunchAllowed(a)
}

// RetainsOutsideLaunch identifies a confirmed launch that still belongs to a different
// executing issue after its source is cancelled. The caller checks that team's authority.
func (w *TaskWorkflow) RetainsOutsideLaunch(a *TaskAttempt, number int64) bool {
	latest := w.retainedOutsideLaunch(a, number)
	return latest != nil && latest.Session != ""
}

// RetainedOutsideLaunchReady checks that the original execution can keep using its inputs.
func (w *TaskWorkflow) RetainedOutsideLaunchReady(a *TaskAttempt, number int64) bool {
	return w.RetainsOutsideLaunch(a, number) && a.LatestLaunch().ScopeEndedAt == nil && w.launchAllowed(a, true)
}

// PreparedOutsideRegistrationReady permits the original holder to complete the existing launch binding.
func (w *TaskWorkflow) PreparedOutsideRegistrationReady(a *TaskAttempt, number, readiness int64) bool {
	latest := w.retainedOutsideLaunch(a, number)
	return latest != nil && latest.Session == "" && latest.Placement != nil &&
		latest.EndedAt == nil && latest.ScopeEndedAt == nil && latest.ReadinessRevision == readiness && w.launchAllowed(a, true)
}

func (w *TaskWorkflow) retainedOutsideLaunch(a *TaskAttempt, number int64) *AttemptLaunch {
	if !w.cancelledClose || a == nil || !a.Current || w.RevokedByFold(a) || a.Report != nil ||
		a.TeamIssue == "" || a.TeamIssue == w.Issue {
		return nil
	}
	latest := a.LatestLaunch()
	if latest == nil || latest.Number != number || latest.Retired {
		return nil
	}
	return latest
}

// LaunchAllowed reports whether the selected attempt can confirm a launch.
func (w *TaskWorkflow) LaunchAllowed(a *TaskAttempt) bool {
	return w.launchAllowed(a, false)
}

func (w *TaskWorkflow) launchAllowed(a *TaskAttempt, retainedOutside bool) bool {
	if a == nil || !a.Current || w.RevokedByFold(a) || a.Report != nil || w.InputsHeld(a.TaskKey, a.ID, a.Inputs) {
		return false
	}
	if w.HeldRetro(a) || retainedOutside && IsGeneratedRetro(a) {
		return true
	}
	if !w.Open && !retainedOutside {
		return false
	}
	if a.TaskKey == PlanningTaskKey {
		return w.Plan == nil || a.LatestLaunch() != nil
	}
	slot, task := w.MatchTask(a.TaskKey)
	if task == nil || task.TaskKey() != a.TaskKey {
		return false
	}
	if w.FixesDefect(slot) != "" {
		latest := a.LatestLaunch()
		// Only a running, bound launch keeps its authority while a retro holds the next change.
		if w.nextChangeHeld || w.nextChangeRetroHeld &&
			(latest == nil || latest.Retired || latest.Session == "" || latest.EndedAt != nil || latest.ScopeEndedAt != nil) {
			return false
		}
	}
	dependencies, ready := w.DependencyInputs(*task)
	if !ready || !slices.Equal(dependencies, a.Definition.DependencyInputs) {
		return false
	}
	if slices.ContainsFunc(w.FailureRounds, func(r TaskFailureRound) bool {
		return slices.Contains(r.Members, a.ID) && !slices.Contains(r.Released, a.ID)
	}) {
		return true
	}
	expected, ready := w.taskInputs(*task)
	return ready && sameAttemptInputs(expected, a.Inputs)
}

func (w *TaskWorkflow) MatchesCurrentInputs(a *TaskAttempt) bool {
	_, task := w.MatchTask(a.TaskKey)
	if task == nil || task.TaskKey() != a.TaskKey {
		return false
	}
	expected, ready := w.taskInputs(*task)
	return ready && sameAttemptInputs(expected, a.Inputs)
}

func (w *TaskWorkflow) taskInputs(task PlanTask) ([]AttemptInput, bool) {
	if duty, generated := generatedTaskOf(task.TaskKey()); generated {
		return w.generatedInputs(duty)
	}
	return w.CurrentInputs(task)
}

func (w *TaskWorkflow) readyForTaskInputs(slot *TaskSlot, inputs []AttemptInput) bool {
	if w.InputsHeld(slot.Key, "", inputs) || slot.Attempt == "" && w.byTaskKey[slot.Key].failedWhenClosed {
		return false
	}
	if slot.Attempt != "" && slices.ContainsFunc(w.FailureRounds, func(round TaskFailureRound) bool {
		return slices.Contains(round.Failed, slot.Attempt)
	}) {
		return false
	}
	a := w.TaskResultAttempt(slot)
	if a == nil {
		if len(w.FailureRounds) > 0 {
			if released := w.releasedTaskAttempt(slot); released != nil {
				return !slices.ContainsFunc(w.FailureRounds, func(round TaskFailureRound) bool {
					return slices.Contains(round.Failed, released.ID)
				})
			}
		}
		return true
	}
	latest := a.LatestLaunch()
	// A report does not establish that a confirmed outside launch and its work have ended.
	if a.TeamIssue != "" && a.TeamIssue != w.Issue && slot.Attempt == a.ID && latest != nil && !latest.Retired {
		return false
	}
	if a.Report == nil {
		return (latest == nil || latest.Retired) &&
			(!sameAttemptInputs(inputs, a.Inputs) || !slices.Equal(w.dependencies[slot.Key].inputs, a.Definition.DependencyInputs))
	}
	if a.PassStands {
		return false
	}
	if definition := PlanTask(a.Definition); slot.Attempt == "" && slot.ReleaseID != "" && (latest == nil || latest.Retired) &&
		definition.Testing() && !definition.ProducesWork() && a.CheckSerial > 0 &&
		w.byAttempt[a.ID].decision == report.TaskPass && !w.testingInputsMatchPlan(a) {
		_, selected := w.MatchTask(slot.Key)
		return selected != nil && selected.Testing() && !selected.ProducesWork()
	}
	return !a.Delivered && a.Decision != report.TaskWaiting
}

func sameAttemptInputs(expected, saved []AttemptInput) bool {
	return len(expected) == len(saved) && !slices.ContainsFunc(expected, func(edge AttemptInput) bool {
		return !slices.Contains(saved, edge)
	})
}

// CheckInputRevisionMatches verifies the exact commit of each contribution on the bound pull request.
func (w *TaskWorkflow) CheckInputRevisionMatches(attempt *TaskAttempt, placement *report.Placement) bool {
	task := PlanTask(attempt.Definition)
	if !task.Checking() || task.ProducesWork() || placement.PullRequest == 0 {
		return true
	}
	seen := make(map[string]bool)
	var matches func(*TaskAttempt) bool
	matches = func(input *TaskAttempt) bool {
		if input == nil || seen[input.ID] {
			return true
		}
		seen[input.ID] = true
		if input.Report != nil && PlanTask(input.Definition).ProducesWork() {
			if pull := w.ReportedPull(input); pull != nil && pull.Number == placement.PullRequest && strings.EqualFold(pull.Repository, placement.Repository) {
				return input.Report.Commit == placement.Revision
			}
		}
		return !slices.ContainsFunc(input.Inputs, func(edge AttemptInput) bool {
			return !matches(w.Attempt(edge.Attempt))
		})
	}
	return matches(attempt)
}

func (w *TaskWorkflow) taskLaunchEnds(key string) (active, recorded []LaunchEnd) {
	active, recorded = []LaunchEnd{}, []LaunchEnd{}
	for _, attempt := range w.Attempts {
		if attempt.TaskKey != key {
			continue
		}
		for _, launch := range attempt.Launches {
			end := LaunchEnd{Attempt: attempt.ID, Number: launch.Number, Result: launch.EndResult}
			if !launch.Retired {
				active = append(active, end)
			} else if end.Result != "" {
				recorded = append(recorded, end)
			}
		}
	}
	return active, recorded
}

func (w *TaskWorkflow) retiredOutsideLaunchesWithoutEnd(slot *TaskSlot) []LaunchEnd {
	held := w.Attempt(slot.Attempt)
	if held == nil || held.TeamIssue == "" || held.TeamIssue == w.Issue {
		return nil
	}
	var pending []LaunchEnd
	for attempt := held; attempt != nil; attempt = w.outsideCustodyPredecessor(attempt) {
		for _, launch := range attempt.Launches {
			if launch.Retired && launch.ScopeEndedAt == nil {
				pending = append(pending, LaunchEnd{Attempt: attempt.ID, Number: launch.Number})
			}
		}
	}
	return pending
}

func (w *TaskWorkflow) outsideCustodyPredecessor(attempt *TaskAttempt) *TaskAttempt {
	// Older rows used Previous for both replacement and fresh grants.
	previous := attempt.Previous
	if custody := w.byAttempt[attempt.ID].custodyPrevious; custody != nil {
		previous = *custody
	}
	prior := w.Attempt(previous)
	if prior == nil || w.byAttempt[prior.ID].custodyReleased || prior.TaskKey != attempt.TaskKey ||
		!taskTeamMatches(prior.TeamRun, prior.TeamProject, attempt.TeamRun, attempt.TeamProject) ||
		!taskAuthorityMatches(prior.Authority, attempt.Authority) {
		return nil
	}
	return prior
}

// ReleaseOwner is the attempt whose team holds or last held the slot's custody.
func (w *TaskWorkflow) ReleaseOwner(slot *TaskSlot) *TaskAttempt {
	if a := w.Attempt(slot.Attempt); a != nil {
		return a
	}
	for i := len(w.Attempts) - 1; i >= 0; i-- {
		if w.Attempts[i].TaskKey == slot.Key {
			return &w.Attempts[i]
		}
	}
	return nil
}

func (w *TaskWorkflow) SelectedTaskSlot(key string) *TaskSlot {
	if task := w.Plan.TaskByKey(key); task != nil && task.BlockID == key {
		key = task.TaskKey()
	}
	slot := w.Slot(key)
	if slot == nil || w.Plan == nil || key == PlanningTaskKey {
		return nil
	}
	if duty, generated := generatedTaskOf(key); generated {
		source, _ := w.generatedSource(duty)
		if source == nil || duty.role == generatedProduction && w.Plan.ProductionCheckRole == "" {
			return nil
		}
		return slot
	}
	if task := w.PlanTask(slot.ID); task != nil && task.TaskKey() == key {
		return slot
	}
	return nil
}

// CloseTask freezes the exact attempt and tells the caller which launches to end.
// A direct stop also records the attempt whose proven launch ends retire as stopped.
// The caller has checked that it may close the slot.
func (w *TaskWorkflow) CloseTask(ctx context.Context, tx pgx.Tx, slot *TaskSlot, releaseID string, stopTask bool) (TaskRelease, bool, error) {
	active, _ := w.taskLaunchEnds(slot.Key)
	result := TaskRelease{Task: slot.Key, ReleaseID: slot.ReleaseID, ClosedAt: slot.ClosedAt,
		Launches: active, RetiredWithoutEnd: w.retiredOutsideLaunchesWithoutEnd(slot), ScopeEndCensus: true}
	if slot.Cancelled || stopTask && slot.Attempt == "" {
		return result, false, ErrTaskStale
	}
	if slot.ClosedAt != nil || releaseID != "" && slot.ReleaseID == releaseID {
		if stopTask {
			sameStop, err := w.taskHasDirectStop(ctx, tx, slot)
			if err != nil {
				return result, false, err
			}
			if !sameStop {
				return result, false, fmt.Errorf("%w: the task is already closed for release", ErrTaskStale)
			}
			changed, err := w.settleStoppedTaskLaunches(ctx, tx, slot, &result)
			return result, changed, err
		}
		return result, false, nil
	}
	if err := tx.QueryRow(ctx, `update workflow_task_slots
		set closed_at = clock_timestamp(), release_id = coalesce(nullif($3::text, '')::uuid, gen_random_uuid()),
		    stopped_attempt = case when $4::boolean then attempt end
		where issue_key = $1 and task_key = $2 returning closed_at, release_id::text`, w.Issue, slot.Key, releaseID, stopTask).
		Scan(&result.ClosedAt, &result.ReleaseID); err != nil {
		return result, false, err
	}
	if stopTask {
		if _, err := w.settleStoppedTaskLaunches(ctx, tx, slot, &result); err != nil {
			return result, false, err
		}
	}
	return result, true, w.custodyChanged(ctx, tx, slot)
}

func (w *TaskWorkflow) taskHasDirectStop(ctx context.Context, tx pgx.Tx, slot *TaskSlot) (bool, error) {
	var direct bool
	err := tx.QueryRow(ctx, `select coalesce(stopped_attempt = attempt, false)
		from workflow_task_slots where issue_key = $1 and task_key = $2`, w.Issue, slot.Key).Scan(&direct)
	return direct, err
}

func (w *TaskWorkflow) settleStoppedTaskLaunches(ctx context.Context, tx pgx.Tx, slot *TaskSlot, result *TaskRelease) (bool, error) {
	pending := result.Launches[:0]
	for _, end := range result.Launches {
		if end.Attempt == slot.Attempt {
			retired, err := retireStoppedTaskLaunch(ctx, tx, w.Issue, end.Attempt, end.Number)
			if err != nil {
				return false, err
			}
			if retired {
				continue
			}
		}
		pending = append(pending, end)
	}
	changed := len(pending) != len(result.Launches)
	result.Launches = pending
	return changed, nil
}

const exactTaskExecutionLaunch = `(l.kind = 'task' or (l.kind = 'step' and exists (
	select 1 from workflow_task_import_continuations c
	where c.issue_key = l.issue_key and c.run_id = l.run_id
	  and c.contents #>> '{attempt,launches,0,number}' = l.launch::text
	  and c.contents #>> '{attempt,launches,0,binding_id}' = l.binding_id::text
	  and c.contents #>> '{attempt,launches,0,session}' = l.session
)))`

func retireStoppedTaskLaunch(ctx context.Context, tx pgx.Tx, issue, attempt string, number int64) (bool, error) {
	tag, err := tx.Exec(ctx, `update workflow_run_launches l set retired = true, end_result = $4
		from workflow_task_slots s
		join workflow_task_attempts a on a.issue_key = s.issue_key and a.task_key = s.task_key and a.id = s.attempt
		where l.issue_key = $1 and l.run_id = $2 and l.launch = $3 and `+exactTaskExecutionLaunch+`
		    and a.issue_key = l.issue_key and a.id = l.run_id and s.stopped_attempt = s.attempt
		    and s.closed_at is not null and not s.cancelled and not l.retired and l.ended_at is not null
		    and (coalesce(nullif(a.task->>'team_issue', ''), a.issue_key) = a.issue_key or l.scope_end is not null)`,
		issue, attempt, number, report.TaskLaunchStopped)
	return tag.RowsAffected() == 1, err
}

// TaskStopProofLaunches names the launches for which a person must provide an exact binding.
func (w *TaskWorkflow) TaskStopProofLaunches(closed TaskRelease) []LaunchEnd {
	var result []LaunchEnd
	for _, end := range slices.Concat(closed.Launches, closed.RetiredWithoutEnd) {
		if launch := w.outsideLaunchWithoutScopeEnd(end); launch != nil {
			if binding := w.launchBinding(end.Attempt, launch.Number); binding != "" {
				end.BindingID = binding
				result = append(result, end)
			}
		}
	}
	return result
}

func (w *TaskWorkflow) outsideLaunchWithoutScopeEnd(end LaunchEnd) *AttemptLaunch {
	a := w.Attempt(end.Attempt)
	if a == nil || a.TeamIssue == "" || a.TeamIssue == w.Issue {
		return nil
	}
	for i := range a.Launches {
		launch := &a.Launches[i]
		if launch.Number == end.Number && launch.ScopeEndedAt == nil {
			return launch
		}
	}
	return nil
}

func (w *TaskWorkflow) settledStopProofCount(ctx context.Context, tx pgx.Tx, slot *TaskSlot, ended []LaunchEnd) (int, error) {
	attempt := w.Attempt(slot.Attempt)
	if attempt == nil {
		return 0, nil
	}
	direct, err := w.taskHasDirectStop(ctx, tx, slot)
	if err != nil || !direct {
		return 0, err
	}
	outside := attempt.TeamIssue != "" && attempt.TeamIssue != w.Issue
	count := 0
	for _, launch := range attempt.Launches {
		if !launch.Retired || launch.EndResult != report.TaskLaunchStopped || launch.EndedAt == nil || outside && launch.ScopeEndedAt == nil {
			continue
		}
		binding := w.launchBinding(attempt.ID, launch.Number)
		if binding == "" {
			continue
		}
		end := LaunchEnd{Attempt: attempt.ID, Number: launch.Number}
		bound := LaunchEnd{Attempt: attempt.ID, Number: launch.Number, BindingID: binding}
		if slices.Contains(ended, end) || slices.Contains(ended, bound) {
			count++
		}
	}
	return count, nil
}

// OpenTask clears custody only for the same release and exact launch-end proof.
// The caller has checked that it may release the slot.
func (w *TaskWorkflow) OpenTask(ctx context.Context, tx pgx.Tx, slot *TaskSlot, releaseID string, ended []LaunchEnd, personAttested bool) (TaskRelease, bool, error) {
	result := TaskRelease{Task: slot.Key, ReleaseID: slot.ReleaseID, Launches: []LaunchEnd{}}
	if slot.Cancelled || slot.ReleaseID != releaseID {
		return result, false, ErrTaskStale
	}
	if slot.ClosedAt == nil {
		return result, false, nil
	}
	retired := w.retiredOutsideLaunchesWithoutEnd(slot)
	if !personAttested && len(retired) != 0 {
		return result, false, fmt.Errorf("%w: a retired outside launch needs an exact recorded end", ErrTaskStale)
	}
	actual, recorded := w.taskLaunchEnds(slot.Key)
	required := len(actual) + len(retired)
	if len(ended) > required {
		settled, err := w.settledStopProofCount(ctx, tx, slot, ended)
		if err != nil {
			return result, false, err
		}
		required += settled
	}
	if ended == nil || len(ended) != required {
		return result, false, fmt.Errorf("%w: the end proof must name each launch that requires an end", ErrTaskStale)
	}
	for _, end := range actual {
		if personAttested {
			if err := w.acceptPersonTaskStop(ctx, tx, end, ended, false); err != nil {
				return result, false, err
			}
			continue
		}
		attempt := w.Attempt(end.Attempt)
		if attempt == nil {
			return result, false, ErrTaskStale
		}
		launch, err := ReadTaskLaunchExecution(ctx, tx, w.Issue, end.Attempt, end.Number)
		if err != nil {
			return result, false, err
		}
		outside := attempt.TeamIssue != "" && attempt.TeamIssue != w.Issue
		if outside && launch.ScopeEnd == nil {
			return result, false, fmt.Errorf("%w: a confirmed outside launch needs an exact recorded end", ErrTaskStale)
		}
		if launch.BindingID != "" && (outside || launch.EndedAt != nil) && slices.Contains(ended, end) {
			continue
		}
		end.BindingID = launch.BindingID
		if end.BindingID == "" || !slices.Contains(ended, end) {
			return result, false, fmt.Errorf("%w: a confirmed launch is missing from the end proof", ErrTaskStale)
		}
	}
	for _, end := range retired {
		if err := w.acceptPersonTaskStop(ctx, tx, end, ended, true); err != nil {
			return result, false, err
		}
	}
	if _, err := tx.Exec(ctx, `update workflow_run_launches l set retired = true
		from workflow_task_attempts a where a.issue_key = $1 and a.task_key = $2 and l.issue_key = a.issue_key and l.run_id = a.id and not l.retired`, w.Issue, slot.Key); err != nil {
		return result, false, err
	}
	kept := w.byTaskKey[slot.Key].resultAttempt
	// The releasing team's view of dependencies cannot erase an accepted result.
	if a := w.Attempt(slot.Attempt); slot.Key != PlanningTaskKey && a != nil && (w.byAttempt[a.ID].decision == report.TaskPass || a.Delivered) {
		kept = a.ID
	}
	if _, err := tx.Exec(ctx, `update workflow_task_slots set closed_at = null, attempt = null, result_attempt = nullif($3::text, '')::uuid
		where issue_key = $1 and task_key = $2`, w.Issue, slot.Key, kept); err != nil {
		return result, false, err
	}
	for i := range w.FailureRounds {
		r := &w.FailureRounds[i]
		if slices.Contains(r.Members, slot.Attempt) && !slices.Contains(r.Released, slot.Attempt) {
			r.Released = append(r.Released, slot.Attempt)
			if err := w.saveFailureRound(ctx, tx, r); err != nil {
				return result, false, err
			}
		}
	}
	slot.Attempt, slot.ClosedAt = "", nil
	w.setSlotResultAttempt(slot, kept)
	if err := w.FinishFailureRounds(ctx, tx); err != nil {
		return result, false, err
	}
	result.Launches = recorded
	return result, true, w.custodyChanged(ctx, tx, slot)
}

func (w *TaskWorkflow) acceptPersonTaskStop(ctx context.Context, tx pgx.Tx, end LaunchEnd, ended []LaunchEnd, requireBinding bool) error {
	if w.Attempt(end.Attempt) == nil {
		return ErrTaskStale
	}
	if launch := w.outsideLaunchWithoutScopeEnd(end); launch != nil {
		end.BindingID = w.launchBinding(end.Attempt, launch.Number)
		requireBinding = true
	}
	if !slices.Contains(ended, end) || requireBinding && end.BindingID == "" {
		return fmt.Errorf("%w: verified stop must name the exact outside launch and binding", ErrTaskStale)
	}
	if requireBinding {
		tag, err := tx.Exec(ctx, `update workflow_run_launches
			set scope_end = jsonb_build_object('kind', 'attested', 'at', transaction_timestamp()),
			    ended_at = coalesce(ended_at, transaction_timestamp())
			where issue_key = $1 and run_id = $2 and launch = $3 and binding_id = $4::uuid and scope_end is null`,
			w.Issue, end.Attempt, end.Number, end.BindingID)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrTaskStale
		}
		return err
	}
	return nil
}

func (w *TaskWorkflow) custodyChanged(ctx context.Context, tx pgx.Tx, slot *TaskSlot) error {
	if slot.Key == PlanningTaskKey {
		_, err := tx.Exec(ctx, `update workflow_task_slots set readiness_revision = readiness_revision + 1
			where issue_key = $1 and task_key = $2`, w.Issue, slot.Key)
		return err
	}
	return TaskReadinessChanged(ctx, tx, w.Plan, []string{slot.ID})
}

// ReadTaskLaunch reads one saved launch of a task attempt.
func ReadTaskLaunch(ctx context.Context, tx pgx.Tx, issue, attempt string, number int64) (RunLaunch, error) {
	var l RunLaunch
	err := tx.QueryRow(ctx, `select `+launchColumns+`, agent_key, placement from workflow_run_launches
		where issue_key = $1 and run_id = $2 and launch = $3`, issue, attempt, number).
		Scan(&l.Run, &l.Session, &l.BindingID, &l.Number, &l.Start, &l.Retired, &l.EndResult, &l.ReadinessRevision,
			&l.DurableReports, &l.AgentKey, &l.Placement)
	return l, err
}

// TaskLaunchExecution is the saved team, binding and execution observations of one task launch.
type TaskLaunchExecution struct {
	Task, TeamRun, TeamProject, BindingID, Session string
	Model                                          *string
	EndedAt                                        *time.Time
	ScopeEnd                                       *report.TaskScopeEnd
}

// ReadTaskLaunchExecution reads the saved team, binding and execution observations of one task launch.
func ReadTaskLaunchExecution(ctx context.Context, tx pgx.Tx, issue, attempt string, number int64) (TaskLaunchExecution, error) {
	var launch TaskLaunchExecution
	err := tx.QueryRow(ctx, `select a.task_id, a.team_run::text, a.team_project, l.binding_id::text, l.session, l.execution_model, l.ended_at, l.scope_end
		from workflow_task_attempts a
		join workflow_run_launches l on l.issue_key = a.issue_key and l.run_id = a.id
		where a.issue_key = $1 and a.id = $2 and l.launch = $3 and `+exactTaskExecutionLaunch,
		issue, attempt, number).Scan(&launch.Task, &launch.TeamRun, &launch.TeamProject, &launch.BindingID, &launch.Session, &launch.Model, &launch.EndedAt, &launch.ScopeEnd)
	return launch, err
}

// RecordTaskLaunchExecution adds observations to the exact stored launch. An
// old team's proven daemon may add its late facts; it cannot change custody.
// project is the proven daemon project, or empty when the caller proves none.
// Scope evidence names the launch's session, or no session for a stopped
// generation; Dispatch keeps the launch's own session with it.
func RecordTaskLaunchExecution(ctx context.Context, tx pgx.Tx, issue, attempt string, number int64, project string, value report.LaunchExecution) (string, bool, error) {
	var task, teamRun, teamProject, binding, session string
	var model *string
	var ended *time.Time
	var prior *report.TaskScopeEnd
	err := tx.QueryRow(ctx, `select a.task_id, a.team_run::text, a.team_project, l.binding_id::text, l.session, l.execution_model, l.ended_at, l.scope_end
		from workflow_task_attempts a
		join workflow_run_launches l on l.issue_key = a.issue_key and l.run_id = a.id
		where a.issue_key = $1 and a.id = $2 and l.launch = $3 and `+exactTaskExecutionLaunch,
		issue, attempt, number).Scan(&task, &teamRun, &teamProject, &binding, &session, &model, &ended, &prior)
	if err != nil {
		return "", false, err
	}
	if project == "" || teamProject != project {
		return "", false, ErrTaskExecutionAuthority
	}
	if !taskTeamMatches(teamRun, teamProject, value.TeamRun, project) || binding != value.BindingID {
		return "", false, ErrTaskStale
	}
	if proof := value.ScopeEnd; proof != nil {
		if !proof.Valid() {
			return "", false, ErrTaskScopeInput
		}
		if proof.Session != session && (proof.Kind != report.TaskScopeStopped || proof.Session != "") {
			return "", false, ErrTaskStale
		}
		// Confirmation can commit before the executing daemon saves the session locally.
		// The exact binding still names the witnessed process; keep Dispatch's session with it.
		bound := *proof
		bound.At, bound.Session = bound.At.UTC().Truncate(time.Microsecond), session
		if prior != nil && (prior.Kind != bound.Kind || prior.Session != bound.Session ||
			prior.Generation != bound.Generation || !prior.At.Equal(bound.At)) {
			return "", false, ErrTaskScopeConflict
		}
		value.ScopeEnd = &bound
	}
	if value.ExecutionModel != nil && model != nil && *value.ExecutionModel != *model ||
		value.EndedAt != nil && ended != nil && !value.EndedAt.Equal(*ended) {
		return "", false, ErrTaskExecutionConflict
	}
	if (value.ExecutionModel == nil || model != nil) && (value.EndedAt == nil || ended != nil) &&
		(value.ScopeEnd == nil || prior != nil) {
		if value.EndedAt != nil || value.ScopeEnd != nil {
			changed, err := retireStoppedTaskLaunch(ctx, tx, issue, attempt, number)
			return task, changed, err
		}
		return task, false, nil
	}
	_, err = tx.Exec(ctx, `update workflow_run_launches l
		set execution_model = coalesce(execution_model, $4),
		    ended_at = coalesce(ended_at, $5, ($6::jsonb->>'at')::timestamptz),
		    scope_end = coalesce(scope_end, $6::jsonb)
		where l.issue_key = $1 and l.run_id = $2 and l.launch = $3 and `+exactTaskExecutionLaunch,
		issue, attempt, number, value.ExecutionModel, value.EndedAt, value.ScopeEnd)
	if err == nil && (value.EndedAt != nil || value.ScopeEnd != nil) {
		_, err = retireStoppedTaskLaunch(ctx, tx, issue, attempt, number)
	}
	return task, err == nil, err
}

// RecordTaskLaunchIdentity adds GitHub IDs to a task launch's placement that recorded none, and keeps
// every field the launch wrote. pullID is 0 where the IDs are not those of the launch's own pull
// request. It reports false when the placement already holds an ID, as when another writer recorded
// one first.
func RecordTaskLaunchIdentity(ctx context.Context, tx pgx.Tx, issue, attempt string, number, repositoryID, pullID int64) (bool, error) {
	tag, err := tx.Exec(ctx, `update workflow_run_launches
		set placement = placement || jsonb_build_object('repository_id', $4::bigint)
			|| case when $5::bigint > 0 then jsonb_build_object('pull_id', $5::bigint) else '{}'::jsonb end
		where issue_key = $1 and run_id = $2 and launch = $3 and kind = 'task' and $4::bigint > 0
			and coalesce((placement->>'repository_id')::bigint, 0) = 0 and coalesce((placement->>'pull_id')::bigint, 0) = 0`,
		issue, attempt, number, repositoryID, pullID)
	return tag.RowsAffected() == 1, err
}

// TaskLaunchOwner checks the team identity and exact readiness revision of a launch request.
func (w *TaskWorkflow) TaskLaunchOwner(id, team, project string, revision int64) (*TaskAttempt, error) {
	a := w.Attempt(id)
	if a == nil {
		return nil, ErrTaskMissing
	}
	slot := w.Slot(a.TaskKey)
	if !taskTeamMatches(a.TeamRun, a.TeamProject, team, project) || slot == nil || slot.ReadinessRevision != revision {
		return nil, ErrTaskStale
	}
	return a, nil
}

// ReviewComparisonSubject selects a review's frozen pull base and preceding report from the snapshot.
func (w *TaskWorkflow) ReviewComparisonSubject(a *TaskAttempt, placement *report.Placement) *report.ReviewComparison {
	if placement == nil || placement.PullRequest <= 0 || !report.IsReviewTaskRole(a.Definition.Role, a.Definition.Type) {
		return nil
	}
	if _, production := w.ProductionSource(a); production {
		return nil
	}
	subject := &report.ReviewComparison{Repository: placement.Repository, PullRequest: placement.PullRequest,
		Head: placement.Revision, State: report.ReviewComparisonUnavailable}
	if pull := w.Pull(placement.Repository, placement.PullRequest); pull != nil && pull.Head == placement.Revision &&
		strings.EqualFold(pull.HeadRepository, placement.Repository) &&
		len(pull.BaseCommit) == len(pull.Head) && commitid.Valid(pull.BaseCommit) && !commitid.Zero(pull.BaseCommit) {
		subject.Base = pull.BaseCommit
	}
	previous := w.Attempt(a.Previous)
	if previous == nil || previous.TaskKey != a.TaskKey || !report.IsReviewTaskRole(previous.Definition.Role, previous.Definition.Type) {
		return subject
	}
	r := previous.Report
	if r == nil || r.ID == "" || r.Run != previous.ID {
		return subject
	}
	subject.PreviousReceipt = r.ID
	if !commitid.Valid(r.Commit) || commitid.Zero(r.Commit) || len(r.Commit) != len(subject.Head) {
		return subject
	}
	for _, prior := range previous.Launches {
		if p := prior.Placement; uint64(prior.Number) == r.Launch && p != nil && p.Revision == r.Commit &&
			p.PullRequest == placement.PullRequest && strings.EqualFold(p.Repository, placement.Repository) {
			subject.Previous = r.Commit
			break
		}
	}
	return subject
}

func (w *TaskWorkflow) ConfirmTaskLaunch(ctx context.Context, tx pgx.Tx, a *TaskAttempt, launch RunLaunch, evidence *report.ReviewComparison, supportsComparison bool) (report.Confirmation, error) {
	confirmation := report.Confirmation{Placement: launch.Placement}
	if launch.DurableReports {
		confirmation.ReportWriteRoute = report.DurableWriteRoute
	}
	prepared := launch.Session != "" && w.PreparedOutsideRegistrationReady(a, launch.Number, launch.ReadinessRevision)
	if !w.LaunchAllowed(a) && !w.RetainedOutsideLaunchReady(a, launch.Number) && !prepared {
		return report.Confirmation{}, ErrTaskStale
	}
	if launch.Session == "" && w.nextChangeRetroHeld {
		slot, _ := w.MatchTask(a.TaskKey)
		if w.FixesDefect(slot) != "" {
			return report.Confirmation{}, ErrTaskStale
		}
	}
	latest := a.LatestLaunch()
	if a.TaskKey == PlanningTaskKey && w.Plan != nil && (latest == nil || launch.Number != latest.Number) {
		return report.Confirmation{}, ErrTaskStale
	}
	if latest == nil || launch.Number > latest.Number {
		want := int64(1)
		if latest != nil {
			want = latest.Number + 1
			if !latest.Retired {
				return report.Confirmation{}, ErrTaskStale
			}
		}
		if launch.Number < want {
			return report.Confirmation{}, ErrTaskStale
		}
		// A seal consumes its exact number. Every number before the requested one must be accounted for.
		var available bool
		err := tx.QueryRow(ctx, `select count(*) = $4::bigint - $3::bigint
				and not coalesce(bool_or(launch = $4), false)
			from workflow_run_launch_seals
			where issue_key = $1 and run_id = $2 and launch between $3 and $4`,
			w.Issue, a.ID, want, launch.Number).Scan(&available)
		if err != nil {
			return report.Confirmation{}, err
		}
		if !available {
			return report.Confirmation{}, ErrTaskStale
		}
		var pullBase *string
		comparison := w.ReviewComparisonSubject(a, launch.Placement)
		if comparison != nil {
			pullBase = &comparison.Base
			switch {
			case !supportsComparison:
				comparison = nil
			case evidence != nil && evidence.Matches(*launch.Placement, comparison.Base) &&
				evidence.PreviousReceipt == comparison.PreviousReceipt && evidence.Previous == comparison.Previous:
				comparison = evidence
			}
		}
		err = tx.QueryRow(ctx, `insert into workflow_run_launches
			(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, agent_key, placement, readiness_revision, review_base, review_comparison, durable_reports)
			values ($1, $2::uuid, $3, $2::uuid::text, 'task', 0, 1, $4, $5, $6, $7, $8,
				nullif(coalesce($9::text, (select base_sha from merge_window_repositories where repo = lower($7::jsonb->>'repository'))), ''), $10, $11)
			returning coalesce(review_base, '')`,
			w.Issue, a.ID, launch.Number, launch.Session, launch.BindingID, launch.AgentKey, launch.Placement, launch.ReadinessRevision,
			pullBase, comparison, launch.DurableReports).Scan(&confirmation.ReviewBase)
		confirmation.ReviewComparison = comparison
		return confirmation, err
	}
	outside := a.TeamIssue != "" && a.TeamIssue != w.Issue
	if launch.Number != latest.Number || latest.Retired ||
		outside && (latest.EndedAt != nil || latest.ScopeEndedAt != nil) && (launch.Session == "" || latest.Session == "") {
		return report.Confirmation{}, ErrTaskStale
	}
	stored, err := ReadTaskLaunch(ctx, tx, w.Issue, a.ID, launch.Number)
	if err != nil {
		return report.Confirmation{}, err
	}
	if stored.BindingID != launch.BindingID || *stored.Placement != *launch.Placement || stored.DurableReports != launch.DurableReports ||
		stored.Session != "" && stored.Session != launch.Session && (outside || launch.Session != "") ||
		stored.AgentKey != "" && launch.AgentKey != "" && stored.AgentKey != launch.AgentKey {
		return report.Confirmation{}, ErrTaskStale
	}
	if stored.Session == "" && launch.Session != "" {
		_, err = tx.Exec(ctx, `update workflow_run_launches set session = $4, agent_key = $5
			where issue_key = $1 and run_id = $2 and launch = $3`, w.Issue, a.ID, launch.Number, launch.Session, launch.AgentKey)
	}
	confirmation.ReviewBase, confirmation.ReviewComparison = latest.ReviewBase, latest.ReviewComparison
	return confirmation, err
}

func (w *TaskWorkflow) RecordTaskRoleType(ctx context.Context, tx pgx.Tx, attempt *TaskAttempt, launch int64, roleType string) error {
	recorded := w.byAttempt[attempt.ID].launchRoleTypes[launch]
	if roleType == "" || recorded == roleType {
		return nil
	}
	if recorded != "" {
		return ErrTaskStale
	}
	_, err := tx.Exec(ctx, `update workflow_task_attempts
		set task = jsonb_set(task, '{launch_role_types}', coalesce(task->'launch_role_types', '{}'::jsonb)
			|| jsonb_build_object($3::bigint::text, $4::text))
		where issue_key = $1 and id = $2`, w.Issue, attempt.ID, launch, roleType)
	return err
}

// TaskLaunchAgent uses the exact executing agent when supplied, otherwise the saved role assignment.
func TaskLaunchAgent(input report.Binding, task report.AttemptPlanTask) string {
	if input.AgentKey != "" {
		return input.AgentKey
	}
	return task.Agent
}
