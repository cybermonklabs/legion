package workflowstore

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReadTaskLaunch reads one saved launch of a task attempt.
func ReadTaskLaunch(ctx context.Context, tx pgx.Tx, issue, attempt string, number int64) (RunLaunch, error) {
	var l RunLaunch
	err := tx.QueryRow(ctx, `select `+launchColumns+`, agent_key, placement from workflow_run_launches
		where issue_key = $1 and run_id = $2 and launch = $3`, issue, attempt, number).
		Scan(&l.Run, &l.Session, &l.BindingID, &l.Number, &l.Start, &l.Retired, &l.EndResult, &l.ReadinessRevision,
			&l.DurableReports, &l.WorkerKey, &l.AgentKey, &l.Placement)
	return l, err
}

// TaskLaunchExecution is the saved team, binding and execution observations of one task launch.
type TaskLaunchExecution struct {
	Task, TeamRun, TeamProject, BindingID, Session string
	Model                                          *string
	EndedAt                                        *time.Time
	ScopeEnd                                       *report.TaskScopeEnd
	Retired                                        bool
}

// ReadTaskLaunchExecution reads the saved team, binding and execution observations of one task launch.
func ReadTaskLaunchExecution(ctx context.Context, tx pgx.Tx, issue, attempt string, number int64) (TaskLaunchExecution, error) {
	var launch TaskLaunchExecution
	err := tx.QueryRow(ctx, `select a.task_id, a.team_run::text, a.team_project, l.binding_id::text, l.session, l.execution_model, l.ended_at, l.scope_end, l.retired
		from workflow_task_attempts a
		join workflow_run_launches l on l.issue_key = a.issue_key and l.run_id = a.id
		where a.issue_key = $1 and a.id = $2 and l.launch = $3 and l.kind = 'task'`,
		issue, attempt, number).Scan(&launch.Task, &launch.TeamRun, &launch.TeamProject, &launch.BindingID, &launch.Session, &launch.Model, &launch.EndedAt, &launch.ScopeEnd, &launch.Retired)
	return launch, err
}

// RecordTaskLaunchExecution adds observations to the exact stored launch. An
// old team's proven daemon may add its late facts; it cannot change custody.
// project is the proven daemon project, or empty when the caller proves none.
// Scope evidence names the launch's session, or no session for a stopped
// generation; Dispatch keeps the launch's own session with it.
func RecordTaskLaunchExecution(ctx context.Context, tx pgx.Tx, issue, attempt string, number int64, project string, value report.LaunchExecution) (task string, changed, ended bool, err error) {
	launch, err := ReadTaskLaunchExecution(ctx, tx, issue, attempt, number)
	if err != nil {
		return "", false, false, err
	}
	if project == "" || launch.TeamProject != project {
		return "", false, false, ErrTaskExecutionAuthority
	}
	if !taskTeamMatches(launch.TeamRun, launch.TeamProject, value.TeamRun, project) || launch.BindingID != value.BindingID {
		return "", false, false, ErrTaskStale
	}
	if proof := value.ScopeEnd; proof != nil {
		if !proof.Valid() {
			return "", false, false, ErrTaskScopeInput
		}
		if proof.Session != launch.Session && (proof.Kind != report.TaskScopeStopped || proof.Session != "") {
			return "", false, false, ErrTaskStale
		}
		// Confirmation can commit before the executing daemon saves the session locally.
		// The exact binding still names the witnessed process; keep Dispatch's session with it.
		bound := *proof
		bound.At, bound.Session = bound.At.UTC().Truncate(time.Microsecond), launch.Session
		if launch.ScopeEnd != nil && (launch.ScopeEnd.Kind != bound.Kind || launch.ScopeEnd.Session != bound.Session ||
			launch.ScopeEnd.Generation != bound.Generation || !launch.ScopeEnd.At.Equal(bound.At)) {
			return "", false, false, ErrTaskScopeConflict
		}
		value.ScopeEnd = &bound
	}
	if value.ExecutionModel != nil && launch.Model != nil && *value.ExecutionModel != *launch.Model ||
		value.EndedAt != nil && launch.EndedAt != nil && !value.EndedAt.Equal(*launch.EndedAt) {
		return "", false, false, ErrTaskExecutionConflict
	}
	if (value.ExecutionModel == nil || launch.Model != nil) && (value.EndedAt == nil || launch.EndedAt != nil) &&
		(value.ScopeEnd == nil || launch.ScopeEnd != nil) {
		return launch.Task, false, false, nil
	}
	ended = !launch.Retired && launch.EndedAt == nil && launch.ScopeEnd == nil && (value.EndedAt != nil || value.ScopeEnd != nil)
	_, err = tx.Exec(ctx, `update workflow_run_launches
		set execution_model = coalesce(execution_model, $4),
		    ended_at = coalesce(ended_at, $5, ($6::jsonb->>'at')::timestamptz),
		    scope_end = coalesce(scope_end, $6::jsonb)
		where issue_key = $1 and run_id = $2 and launch = $3 and kind = 'task'`,
		issue, attempt, number, value.ExecutionModel, value.EndedAt, value.ScopeEnd)
	return launch.Task, err == nil, err == nil && ended, err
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

// ReviewComparisonSubject selects a review's frozen pull base and preceding report from the snapshot.
func (w *TaskWorkflow) ReviewComparisonSubject(a *TaskAttempt, placement *report.Placement) *report.ReviewComparison {
	if placement == nil || placement.PullRequest <= 0 || !w.isOrdinaryReview(a) {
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

func (w *TaskWorkflow) isOrdinaryReview(a *TaskAttempt) bool {
	_, production := w.ProductionSource(a)
	return !production && report.IsReviewTaskRole(a.Definition.Role, a.Definition.Type)
}

// ReviewComparisonForLaunch selects the report and checkout to use when preparing a new review.
func (w *TaskWorkflow) ReviewComparisonForLaunch(ctx context.Context, q store.Queryer, a *TaskAttempt, placement *report.Placement) (*report.ReviewComparison, *report.Receipt, error) {
	comparison := w.ReviewComparisonSubject(a, placement)
	prior := a.LatestLaunch()
	if !retiredReviewComponent(prior, placement) || !w.isOrdinaryReview(a) {
		return comparison, nil, nil
	}
	receipt, err := w.readPrecedingReview(ctx, q, a, prior, placement, nil)
	if comparison != nil {
		comparison.PreviousReceipt, comparison.Previous = "", ""
		if receipt != nil {
			comparison.PreviousReceipt, comparison.Previous = receipt.ID, receipt.Commit
		}
	}
	return comparison, receipt, err
}

func retiredReviewComponent(prior *AttemptLaunch, placement *report.Placement) bool {
	return prior != nil && prior.Retired && prior.EndResult == "" && prior.Session != "" &&
		prior.Placement != nil && prior.Placement.PullRequest == 0 && placement != nil && prior.Placement.Revision != placement.Revision
}

func (w *TaskWorkflow) readPrecedingReview(ctx context.Context, q store.Queryer, a *TaskAttempt, prior *AttemptLaunch,
	placement *report.Placement, comparison *report.ReviewComparison) (*report.Receipt, error) {
	var id string
	if comparison != nil {
		id = comparison.PreviousReceipt
	}
	var receipt report.Receipt
	var err error
	if retiredReviewComponent(prior, placement) {
		p := prior.Placement
		if !strings.EqualFold(p.Repository, placement.Repository) ||
			p.RepositoryID != 0 && p.RepositoryID != placement.RepositoryID ||
			len(p.Revision) != len(placement.Revision) || !commitid.Valid(p.Revision) || commitid.Zero(p.Revision) {
			return nil, nil
		}
		receipt, err = scanRunReport(q.QueryRow(ctx, runReportRows+`
			and r.launch = $3 and l.session = $4 and r.commit_id = $5
			and r.state = 'historical' and r.task_decision = 'waiting'
			and r.id = coalesce(nullif($6::text, '')::uuid, r.id)`,
			w.Issue, a.ID, prior.Number, prior.Session, p.Revision, id))
	} else if id != "" {
		receipt, err = ReadRunReport(ctx, q, w.Issue, a.Previous, id)
	} else {
		return nil, nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &receipt, nil
}

// LaunchTurn is where a launch number stands among the launches of a task attempt. A seal consumes its
// number, so a launch after sealed numbers stands where the first of them would have stood.
type LaunchTurn struct {
	Number int64
	// First is the attempt's first launch, confirmed already or not.
	First bool
	// Next is a launch that the attempt does not hold yet and that is its first, or comes right after its latest one once that one is retired.
	Next bool
}

// LaunchTurn reads where a launch number stands among the launches and the sealed numbers of an attempt.
func (w *TaskWorkflow) LaunchTurn(ctx context.Context, q store.Queryer, a *TaskAttempt, number int64) (LaunchTurn, error) {
	turn := LaunchTurn{Number: number}
	latest, want := a.LatestLaunch(), int64(1)
	if latest != nil {
		if number <= latest.Number {
			turn.First = number == a.Launches[0].Number
			return turn, nil
		}
		if !latest.Retired {
			return turn, nil
		}
		want = latest.Number + 1
	}
	err := q.QueryRow(ctx, `select count(*) = $4::bigint - $3::bigint
			and not coalesce(bool_or(launch = $4), false)
		from workflow_run_launch_seals
		where issue_key = $1 and run_id = $2 and launch between $3 and $4`,
		w.Issue, a.ID, want, number).Scan(&turn.Next)
	turn.First = turn.Next && latest == nil
	return turn, err
}

func (w *TaskWorkflow) ConfirmTaskLaunch(ctx context.Context, tx pgx.Tx, a *TaskAttempt, launch RunLaunch, turn LaunchTurn, evidence *report.ReviewComparison, supportsComparison bool) (report.Confirmation, error) {
	confirmation := report.Confirmation{Placement: launch.Placement}
	if launch.DurableReports {
		confirmation.ReportWriteRoute = report.DurableWriteRoute
	}
	latest := a.LatestLaunch()
	replayMerger := GeneratedMerger(a.TaskKey) && latest != nil && latest.Number == launch.Number &&
		!latest.Retired && latest.EndedAt == nil && latest.ScopeEndedAt == nil &&
		latest.Session != "" && latest.Session == launch.Session && w.LaunchHasBinding(a.ID, launch.Number, launch.BindingID)
	prepared := launch.Session != "" && w.PreparedOutsideRegistrationReady(a, launch.Number, launch.ReadinessRevision)
	if !w.launchAllowed(a, false, replayMerger) && !w.RetainedOutsideLaunchReady(a, launch.Number) && !prepared {
		return report.Confirmation{}, ErrTaskStale
	}
	if a.TaskKey == PlanningTaskKey && w.Plan != nil && (latest == nil || launch.Number != latest.Number) {
		return report.Confirmation{}, ErrTaskStale
	}
	if latest == nil || launch.Number > latest.Number {
		if !turn.Next {
			return report.Confirmation{}, ErrTaskStale
		}
		var pullBase *string
		comparison, preceding, err := w.ReviewComparisonForLaunch(ctx, tx, a, launch.Placement)
		if err != nil {
			return report.Confirmation{}, err
		}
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
		if preceding == nil {
			preceding, err = w.readPrecedingReview(ctx, tx, a, nil, launch.Placement, comparison)
			if err != nil {
				return report.Confirmation{}, err
			}
		}
		confirmation.PrecedingReview = preceding
		err = tx.QueryRow(ctx, `insert into workflow_run_launches
			(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, agent_key, placement, readiness_revision, review_base, review_comparison, durable_reports, worker_key_thumbprint)
			values ($1, $2::uuid, $3, $2::uuid::text, 'task', 0, 1, $4, $5, $6, $7, $8,
				case when exists (select from merge_window_repositories where repo = lower($7::jsonb->>'repository'))
					then nullif(coalesce($9::text, (select base_sha from merge_window_repositories where repo = lower($7::jsonb->>'repository'))), '')
					else coalesce(nullif($9::text, ''), nullif($12::text, '')) end, $10, $11, $13)
			returning coalesce(review_base, '')`,
			w.Issue, a.ID, launch.Number, launch.Session, launch.BindingID, launch.AgentKey, launch.Placement, launch.ReadinessRevision,
			pullBase, comparison, launch.DurableReports, launch.DefaultHead, launch.WorkerKey).Scan(&confirmation.ReviewBase)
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
	if launch.RequireWorkerKey && stored.Session != "" && stored.WorkerKey == nil {
		return report.Confirmation{}, ErrTaskStale
	}
	if stored.WorkerKey != nil && launch.WorkerKey != nil && *stored.WorkerKey != *launch.WorkerKey {
		return report.Confirmation{}, ErrTaskStale
	}
	if stored.Session == "" && launch.Session != "" {
		_, err = tx.Exec(ctx, `update workflow_run_launches set session = $4, agent_key = $5, worker_key_thumbprint = $6
			where issue_key = $1 and run_id = $2 and launch = $3`, w.Issue, a.ID, launch.Number, launch.Session, launch.AgentKey, launch.WorkerKey)
	}
	confirmation.ReviewBase, confirmation.ReviewComparison = latest.ReviewBase, latest.ReviewComparison
	if err != nil {
		return confirmation, err
	}
	if comparison := latest.ReviewComparison; comparison != nil && comparison.PreviousReceipt == "" {
		return confirmation, nil
	}
	if !w.isOrdinaryReview(a) {
		return confirmation, nil
	}
	var prior *AttemptLaunch
	if n := len(a.Launches); n > 1 {
		prior = &a.Launches[n-2]
	}
	confirmation.PrecedingReview, err = w.readPrecedingReview(ctx, tx, a, prior, launch.Placement, latest.ReviewComparison)
	return confirmation, err
}

func (w *TaskWorkflow) RecordTaskRoleType(ctx context.Context, tx pgx.Tx, attempt *TaskAttempt, launch int64, roleType string) error {
	recorded := w.byAttempt[attempt.ID].launchRoleTypes[launch]
	if roleType == "" || recorded == roleType {
		return nil
	}
	if recorded != "" {
		if len(attempt.Definition.Attests) != 0 &&
			(recorded == "review" && report.IsProducerTask("", roleType, nil) ||
				roleType == "review" && report.IsProducerTask("", recorded, nil)) {
			return nil
		}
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
