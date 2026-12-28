package workflowstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

var (
	ErrTaskMissing            = errors.New("no task or attempt with that identity")
	ErrTaskStale              = errors.New("the task's saved authority or readiness is no longer current")
	ErrTaskExecutionAuthority = errors.New("only the task's executing daemon can record its launch observations")
	ErrTaskExecutionConflict  = errors.New("the launch already holds a different execution observation")
)

type (
	TaskRelease = report.TaskRelease
	LaunchEnd   = report.LaunchEnd
)

func taskTeamMatches(savedRun, savedProject, run, project string) bool {
	return savedRun == run && savedProject == project
}

// Take grants one team the selected ready slot, or recovers its exact current grant.
func (w *TaskWorkflow) Take(ctx context.Context, tx pgx.Tx, taskKey, project string, take report.TaskTake) (report.TaskGrant, bool, error) {
	slot, task := w.MatchTask(taskKey)
	if slot == nil || task == nil || slot.Key != task.TaskKey() {
		return report.TaskGrant{}, false, ErrTaskMissing
	}
	var keptTask, keptTeam, keptProject, attempt string
	var revision int64
	err := tx.QueryRow(ctx, `select task_key, team_run::text, team_project, readiness_revision, attempt::text
		from workflow_task_take_requests where issue_key = $1 and request_id = $2`, w.Issue, take.RequestID).
		Scan(&keptTask, &keptTeam, &keptProject, &revision, &attempt)
	switch {
	case err == nil:
		if slot.ClosedAt != nil || slot.Cancelled || slot.Attempt != attempt || !w.Open || keptTask != slot.Key ||
			!taskTeamMatches(keptTeam, keptProject, take.TeamRun, project) || revision != take.ReadinessRevision {
			return report.TaskGrant{}, false, ErrTaskStale
		}
		return report.TaskGrant{Task: slot.Key, Attempt: attempt, TeamRun: keptTeam}, false, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return report.TaskGrant{}, false, err
	}
	if !slot.Ready || slot.ReadinessRevision != take.ReadinessRevision {
		return report.TaskGrant{}, false, ErrTaskStale
	}
	previous := w.Attempt(slot.Attempt)
	if previous != nil && !taskTeamMatches(previous.TeamRun, previous.TeamProject, take.TeamRun, project) {
		return report.TaskGrant{}, false, ErrTaskStale
	}
	inputs, ready := w.CurrentInputs(*task)
	if !ready {
		return report.TaskGrant{}, false, ErrTaskStale
	}
	fix := ""
	replacingUnreported := previous != nil && previous.Report == nil
	if replacingUnreported {
		fix = previous.FixCheck
	}
	id, err := w.newTaskAttempt(ctx, tx, slot, *task, take.TeamRun, project, inputs, fix)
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
	if err := w.replaceReleasedMember(ctx, tx, slot.Key, id, inputs); err != nil {
		return report.TaskGrant{}, false, err
	}
	return report.TaskGrant{Task: slot.Key, Attempt: id, TeamRun: take.TeamRun}, true, TaskReadinessChanged(ctx, tx, w.Plan, []string{task.ID})
}

func (w *TaskWorkflow) newTaskAttempt(ctx context.Context, tx pgx.Tx, slot *TaskSlot, task PlanTask, team, project string, inputs []AttemptInput, fix string) (string, error) {
	version := 0
	if w.Plan.Document != nil {
		version = w.Plan.Document.Version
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
		w.Issue, slot.Key, task.ID, team, project, w.Plan.ID, version, task, previous, fix,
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
	_, err := tx.Exec(ctx, `update workflow_task_slots set attempt = $3 where issue_key = $1 and task_key = $2`, w.Issue, slot.Key, id)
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

// LaunchAllowed reports whether the selected attempt can confirm a launch.
func (w *TaskWorkflow) LaunchAllowed(a *TaskAttempt) bool {
	if a == nil || !w.Open || !a.Current || a.Report != nil || w.InputsHeld(a.TaskKey, a.ID, a.Inputs) {
		return false
	}
	if slices.ContainsFunc(w.FailureRounds, func(r TaskFailureRound) bool {
		return slices.Contains(r.Members, a.ID) && !slices.Contains(r.Released, a.ID)
	}) {
		return true
	}
	slot := w.Slot(a.TaskKey)
	task := w.PlanTask(slot.ID)
	if task == nil || task.TaskKey() != slot.Key {
		return false
	}
	expected, ready := w.CurrentInputs(*task)
	return ready && sameAttemptInputs(expected, a.Inputs)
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

func (w *TaskWorkflow) taskLaunches(key string) []LaunchEnd {
	ends := []LaunchEnd{}
	for _, a := range w.Attempts {
		if a.TaskKey != key {
			continue
		}
		for _, l := range a.Launches {
			if !l.Retired {
				ends = append(ends, LaunchEnd{Attempt: a.ID, Number: l.Number})
			}
		}
	}
	return ends
}

func (w *TaskWorkflow) releaseOwner(slot *TaskSlot) *TaskAttempt {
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

// CloseTask freezes the exact attempt and tells the caller which launches to end.
func (w *TaskWorkflow) CloseTask(ctx context.Context, tx pgx.Tx, task, project string, person bool, input report.TaskCloseInput) (TaskRelease, bool, error) {
	slot, err := w.taskReleaseSlot(task, project, input.TeamRun, person)
	if err != nil {
		return TaskRelease{}, false, err
	}
	if slot.Attempt != input.Attempt {
		return TaskRelease{}, false, ErrTaskStale
	}
	result := TaskRelease{Task: slot.Key, ReleaseID: slot.ReleaseID, ClosedAt: slot.ClosedAt, Launches: w.taskLaunches(slot.Key)}
	if slot.Cancelled {
		return result, false, ErrTaskStale
	}
	if slot.ClosedAt != nil {
		return result, false, nil
	}
	if err := tx.QueryRow(ctx, `update workflow_task_slots
		set closed_at = clock_timestamp(), release_id = gen_random_uuid()
		where issue_key = $1 and task_key = $2 returning closed_at, release_id::text`, w.Issue, slot.Key).
		Scan(&result.ClosedAt, &result.ReleaseID); err != nil {
		return result, false, err
	}
	return result, true, TaskReadinessChanged(ctx, tx, w.Plan, []string{slot.ID})
}

// OpenTask clears custody only for the same release and exact launch-end proof.
func (w *TaskWorkflow) OpenTask(ctx context.Context, tx pgx.Tx, task, project string, person bool, input report.TaskOpenInput) (TaskRelease, bool, error) {
	slot, err := w.taskReleaseSlot(task, project, input.TeamRun, person)
	if err != nil {
		return TaskRelease{}, false, err
	}
	result := TaskRelease{Task: slot.Key, ReleaseID: slot.ReleaseID, Launches: []LaunchEnd{}}
	if slot.Cancelled || slot.ReleaseID != input.ReleaseID {
		return result, false, ErrTaskStale
	}
	if slot.ClosedAt == nil {
		return result, false, nil
	}
	actual := w.taskLaunches(slot.Key)
	if len(actual) != len(input.Ended) {
		return result, false, fmt.Errorf("%w: the end proof must name each confirmed launch of the closed task", ErrTaskStale)
	}
	for _, end := range actual {
		if !slices.Contains(input.Ended, end) {
			return result, false, fmt.Errorf("%w: a confirmed launch is missing from the end proof", ErrTaskStale)
		}
	}
	if _, err := tx.Exec(ctx, `update workflow_run_launches l set retired = true
		from workflow_task_attempts a where a.issue_key = $1 and a.task_key = $2 and l.issue_key = a.issue_key and l.run_id = a.id and not l.retired`, w.Issue, slot.Key); err != nil {
		return result, false, err
	}
	if _, err := tx.Exec(ctx, `update workflow_task_slots set closed_at = null, attempt = null where issue_key = $1 and task_key = $2`, w.Issue, slot.Key); err != nil {
		return result, false, err
	}
	for i := range w.FailureRounds {
		r := &w.FailureRounds[i]
		if slices.Contains(r.Members, slot.Attempt) && !slices.Contains(r.Released, slot.Attempt) {
			r.Released = append(r.Released, slot.Attempt)
			if err := w.saveFailureRound(ctx, tx, *r); err != nil {
				return result, false, err
			}
		}
	}
	slot.Attempt, slot.ClosedAt = "", nil
	if err := w.FinishFailureRounds(ctx, tx); err != nil {
		return result, false, err
	}
	return result, true, TaskReadinessChanged(ctx, tx, w.Plan, []string{slot.ID})
}

func (w *TaskWorkflow) taskReleaseSlot(task, project, team string, person bool) (*TaskSlot, error) {
	slot, definition := w.MatchTask(task)
	if slot == nil || definition == nil || slot.Key != definition.TaskKey() {
		return nil, ErrTaskMissing
	}
	owner := w.releaseOwner(slot)
	if owner == nil {
		return nil, ErrTaskStale
	}
	if person {
		project = owner.TeamProject
	}
	if !taskTeamMatches(owner.TeamRun, owner.TeamProject, team, project) {
		return nil, ErrTaskStale
	}
	return slot, nil
}

func readTaskLaunch(ctx context.Context, tx pgx.Tx, issue, attempt string, number int64) (RunLaunch, error) {
	var l RunLaunch
	err := tx.QueryRow(ctx, `select `+launchColumns+`, agent_key, placement from workflow_run_launches
		where issue_key = $1 and run_id = $2 and launch = $3`, issue, attempt, number).
		Scan(&l.Run, &l.Session, &l.BindingID, &l.Number, &l.Start, &l.Retired, &l.AgentKey, &l.Placement)
	return l, err
}

// RecordTaskLaunchExecution adds observations to the exact stored launch. An
// old team's proven daemon may add its late facts; it cannot change custody.
// project is the proven daemon project, or empty when the caller proves none.
func RecordTaskLaunchExecution(ctx context.Context, tx pgx.Tx, issue, attempt string, number int64, project string, value report.LaunchExecution) (string, bool, error) {
	var task, teamRun, teamProject, binding string
	var model *string
	var ended *time.Time
	err := tx.QueryRow(ctx, `select a.task_id, a.team_run::text, a.team_project, l.binding_id::text, l.execution_model, l.ended_at
		from workflow_task_attempts a
		join workflow_run_launches l on l.issue_key = a.issue_key and l.run_id = a.id
		where a.issue_key = $1 and a.id = $2 and l.launch = $3 and l.kind = 'task'`,
		issue, attempt, number).Scan(&task, &teamRun, &teamProject, &binding, &model, &ended)
	if err != nil {
		return "", false, err
	}
	if project == "" || teamProject != project {
		return "", false, ErrTaskExecutionAuthority
	}
	if !taskTeamMatches(teamRun, teamProject, value.TeamRun, project) || binding != value.BindingID {
		return "", false, ErrTaskStale
	}
	if value.ExecutionModel != nil && model != nil && *value.ExecutionModel != *model ||
		value.EndedAt != nil && ended != nil && !value.EndedAt.Equal(*ended) {
		return "", false, ErrTaskExecutionConflict
	}
	if (value.ExecutionModel == nil || model != nil) && (value.EndedAt == nil || ended != nil) {
		return task, false, nil
	}
	_, err = tx.Exec(ctx, `update workflow_run_launches
		set execution_model = coalesce(execution_model, $4), ended_at = coalesce(ended_at, $5)
		where issue_key = $1 and run_id = $2 and launch = $3 and kind = 'task'`,
		issue, attempt, number, value.ExecutionModel, value.EndedAt)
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

// ConfirmTaskLaunch records or exactly replays a launch while its attempt still has authority.
func (w *TaskWorkflow) ConfirmTaskLaunch(ctx context.Context, tx pgx.Tx, a *TaskAttempt, launch RunLaunch) error {
	if !w.LaunchAllowed(a) {
		return ErrTaskStale
	}
	latest := a.LatestLaunch()
	if latest == nil || launch.Number > latest.Number {
		want := int64(1)
		if latest != nil {
			want = latest.Number + 1
			if !latest.Retired {
				return ErrTaskStale
			}
		}
		if launch.Number < want {
			return ErrTaskStale
		}
		// A seal consumes its exact number. Every number before the requested one must be accounted for.
		var available bool
		err := tx.QueryRow(ctx, `select count(*) = $4::bigint - $3::bigint
				and not coalesce(bool_or(launch = $4), false)
			from workflow_run_launch_seals
			where issue_key = $1 and run_id = $2 and launch between $3 and $4`,
			w.Issue, a.ID, want, launch.Number).Scan(&available)
		if err != nil {
			return err
		}
		if !available {
			return ErrTaskStale
		}
		_, err = tx.Exec(ctx, `insert into workflow_run_launches
			(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, agent_key, placement)
			values ($1, $2::uuid, $3, $2::uuid::text, 'task', 0, 1, $4, $5, $6, $7)`,
			w.Issue, a.ID, launch.Number, launch.Session, launch.BindingID, launch.AgentKey, launch.Placement)
		return err
	}
	if launch.Number != latest.Number || latest.Retired {
		return ErrTaskStale
	}
	stored, err := readTaskLaunch(ctx, tx, w.Issue, a.ID, launch.Number)
	if err != nil {
		return err
	}
	if stored.BindingID != launch.BindingID || *stored.Placement != *launch.Placement ||
		stored.Session != "" && launch.Session != "" && stored.Session != launch.Session ||
		stored.AgentKey != "" && launch.AgentKey != "" && stored.AgentKey != launch.AgentKey {
		return ErrTaskStale
	}
	if stored.Session == "" && launch.Session != "" {
		_, err = tx.Exec(ctx, `update workflow_run_launches set session = $4, agent_key = $5
			where issue_key = $1 and run_id = $2 and launch = $3`, w.Issue, a.ID, launch.Number, launch.Session, launch.AgentKey)
	}
	return err
}

// TaskLaunchAgent uses the exact executing agent when supplied, otherwise the saved role assignment.
func TaskLaunchAgent(input report.Binding, task report.AttemptPlanTask) string {
	if input.AgentKey != "" {
		return input.AgentKey
	}
	return task.Agent
}
