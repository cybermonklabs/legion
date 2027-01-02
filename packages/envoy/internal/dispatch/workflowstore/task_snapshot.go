package workflowstore

import (
	"cmp"
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type (
	TaskSlot         = report.TaskSlot
	TaskArchive      = report.TaskArchive
	AttemptInput     = report.AttemptInput
	AttemptLaunch    = report.AttemptLaunch
	TaskAttempt      = report.TaskAttempt
	TaskFailureRound = report.TaskFailureRound
	TaskCheck        = report.TaskCheck
	TaskCheckSet     = report.TaskCheckSet
	TaskPull         = report.TaskPull
	TaskDefect       = report.TaskDefect
	TaskCIFailure    = report.TaskCIFailure
)

// taskAttemptState holds an attempt's stored facts that the snapshot does not serialize.
type taskAttemptState struct {
	index                 int
	decision              report.TaskDecision
	round                 string
	protectedTestEvidence *protectedTestEvidence
	testedFailure         *testedTaskFailure
	// The GitHub IDs the attempt's accepted report recorded, and whether Dispatch checked them
	// against its own observations when it accepted the report.
	pullRepositoryID int64
	pullRequestID    int64
	identityChecked  bool
	custodyPrevious  *string
	custodyReleased  bool
	launchBindings   map[int64]string
	launchRoleTypes  map[int64]string
	revokedByFold    bool
	imported         bool
}

// taskSlotState holds a slot's stored facts that the snapshot does not serialize.
// The plan's custody slot is not in Tasks, so its index is -1; Slot answers it directly.
type taskSlotState struct {
	index            int
	failedWhenClosed bool
	resultAttempt    string
	fixesDefect      string
}

//carry:part task_published_checks.go

//carry:part task_deliveries.go

//carry:part task_pulls.go

// TaskWorkflow couples the public snapshot to the stored facts needed to decide
// custody and report transitions. Only the snapshot is serialized by the route.
type TaskWorkflow struct {
	report.TaskWorkflow
	Status                string `json:"-"`
	Plan                  *Plan  `json:"-"`
	byAttempt             map[string]taskAttemptState
	byTaskKey             map[string]taskSlotState
	bySlug                map[string]int
	checkState            map[taskCheckHead]taskCheckState
	pullState             map[taskPullID]taskPullState
	positionalSteps       []StepRead
	otherPullObservations []TaskPull
	namedPullObservations []TaskPull
	openingInIssueRepo    bool
	closeOpenPulls        []TaskPull
	dependencies          map[string]resolvedTaskDependencies
	blockedBy             []string
	verificationArtifact  string
	verificationVersion   int
	cancelledClose        bool
	nextChangeHeld        bool
	nextChangeEarly       map[string]bool
	mergeInclusions       map[MergeInclusion]bool
	assumedInclusions     map[MergeInclusion]bool

	forwardMergeManualResults bool
}

// FixesDefect is the receipt of the defect report the slot's task fixes, as the newest plan
// version that held the task named it, or "" where it named none.
func (w *TaskWorkflow) FixesDefect(slot *TaskSlot) string {
	if slot == nil {
		return ""
	}
	return w.byTaskKey[slot.Key].fixesDefect
}

//carry:part task_deliveries.go

func readTaskRows(ctx context.Context, q store.Queryer, issue, statement string, scan func(pgx.Rows) error) error {
	rows, err := q.Query(ctx, statement, issue)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// ReadTaskWorkflow reads the attempt graph and derives its standings from stored evidence.
func ReadTaskWorkflow(ctx context.Context, q store.Queryer, issue string) (*TaskWorkflow, error) {
	return readTaskWorkflow(ctx, q, issue, nil)
}

func ReadTaskWorkflowForClose(ctx context.Context, tx pgx.Tx, issue string, answers map[MergeInclusion]bool) (*TaskWorkflow, error) {
	return readTaskWorkflowForClose(ctx, tx, issue, answers, func(_ *TaskWorkflow, inclusion MergeInclusion, included bool) error {
		if err := inclusion.record(ctx, tx, included); err != nil {
			return fmt.Errorf("record whether %s was delivered by the protected merge %s: %w", inclusion.Reported, inclusion.Merge, err)
		}
		return nil
	})
}

// ReadTaskWorkflowAsClosing reads issue's workflow as ReadTaskWorkflowForClose reads it for a close
// that holds answers, but writes nothing, so q can be read-only: it takes each answer that the close
// would record, where the store holds none for that merge, as if the store held it.
func ReadTaskWorkflowAsClosing(ctx context.Context, q store.Queryer, issue string, answers map[MergeInclusion]bool) (*TaskWorkflow, error) {
	return readTaskWorkflowForClose(ctx, q, issue, answers, func(w *TaskWorkflow, inclusion MergeInclusion, included bool) error {
		if w.assumedInclusions == nil {
			w.assumedInclusions = map[MergeInclusion]bool{}
		}
		w.assumedInclusions[inclusion] = included
		return nil
	})
}

func readTaskWorkflowForClose(ctx context.Context, q store.Queryer, issue string, answers map[MergeInclusion]bool,
	take func(*TaskWorkflow, MergeInclusion, bool) error,
) (*TaskWorkflow, error) {
	var takeInclusions func(*TaskWorkflow) error
	if len(answers) != 0 {
		takeInclusions = func(w *TaskWorkflow) error {
			for i := range w.Tasks {
				slot := &w.Tasks[i]
				inclusion, _, _ := w.ReportMergeInclusion(w.TaskResultAttempt(slot))
				if included, ok := answers[inclusion]; ok && !slot.Cancelled && inclusion.CanCompare() {
					if err := take(w, inclusion, included); err != nil {
						return err
					}
				}
			}
			return nil
		}
	}
	w, err := readTaskWorkflow(ctx, q, issue, takeInclusions)
	if err != nil {
		return nil, err
	}
	if err := w.readOpenPullsForClose(ctx, q); err != nil {
		return nil, err
	}
	return w, nil
}

func readTaskWorkflow(ctx context.Context, q store.Queryer, issue string, recordInclusions func(*TaskWorkflow) error) (*TaskWorkflow, error) {
	w, err := readTaskWorkflowFacts(ctx, q, issue)
	if err != nil {
		return nil, err
	}
	if w.Plan.TaskForm() {
		if recordInclusions != nil {
			if err := recordInclusions(w); err != nil {
				return nil, err
			}
		}
		if err := w.deriveSelectedTaskStanding(ctx, q); err != nil {
			return nil, err
		}
		if err := w.readSelectedDeliveryReadiness(ctx, q); err != nil {
			return nil, err
		}
		w.applyNextChangeHold()
	}
	if held := w.Attempt(w.PlanCustody.Attempt); held != nil {
		held.Current = w.PlanCustody.ClosedAt == nil && !w.PlanCustody.Cancelled
		w.deriveHeldTaskSlot(w.PlanCustody, held)
	}
	w.PlanCustody.Ready = w.Open && w.PlanCustody.ClosedAt == nil && !w.PlanCustody.Cancelled && w.PlanCustody.Attempt == ""
	return w, nil
}

func (w *TaskWorkflow) deriveSelectedTaskStanding(ctx context.Context, q store.Queryer) error {
	if err := w.readMergeInclusions(ctx, q); err != nil {
		return err
	}
	for inclusion, included := range w.assumedInclusions {
		if _, stored := w.mergeInclusions[inclusion]; !stored {
			if w.mergeInclusions == nil {
				w.mergeInclusions = map[MergeInclusion]bool{}
			}
			w.mergeInclusions[inclusion] = included
		}
	}
	if err := w.ResolveDependencies(ctx, q); err != nil {
		return err
	}
	if w.dependencies == nil {
		w.dependencies = make(map[string]resolvedTaskDependencies)
	}
	w.derive()
	return nil
}

func readTaskWorkflowFacts(ctx context.Context, q store.Queryer, issue string) (*TaskWorkflow, error) {
	w := &TaskWorkflow{
		TaskWorkflow: report.TaskWorkflow{Issue: issue, Tasks: []TaskSlot{}, Attempts: []TaskAttempt{},
			FailureRounds: []TaskFailureRound{}, Checks: []TaskCheckSet{}, PullRequests: []TaskPull{},
			Defects: []TaskDefect{}, CIFailures: []TaskCIFailure{}},
		byAttempt: map[string]taskAttemptState{}, byTaskKey: map[string]taskSlotState{}, bySlug: map[string]int{},
		forwardMergeManualResults: forwardMergeManualResultsOf(ctx),
	}
	if err := q.QueryRow(ctx, `
		select i.project_key, i.closed_at is null, i.last_seq, i.status,
		       case when i.closed_at is null then false else coalesce((
		           select (e.payload->>'closed_at')::timestamptz = i.closed_at
		                  and e.payload->'close'->>'disposition' = $2
		           from events e where e.issue_key = i.key and e.type = 'issue.closed'
		           order by e.seq desc limit 1), false) end,
		       array(select l.target_key from issue_links l where l.issue_key = i.key and l.kind = 'blocked_by' order by l.target_key),
		       coalesce(v.id, ''), coalesce(v.version, 0)
		from issues i
		join projects p on p.key = i.project_key
		left join lateral (
			select a.id::text as id, `+inboxsql.VerificationInputVersion+` as version
			from artifacts a
			left join lateral (`+inboxsql.VerificationApprovalSQL+`) approved on true
			where a.issue_key = i.key and `+inboxsql.AliasedVerificationRole+` limit 1
		) v on true
		where i.key = $1`, issue, model.IssueCloseCancelled).Scan(&w.Project, &w.Open, &w.Revision, &w.Status, &w.cancelledClose,
		&w.blockedBy, &w.verificationArtifact, &w.verificationVersion); err != nil {
		return nil, err
	}
	var err error
	w.Plan, err = NewestPlan(ctx, q, issue)
	if err != nil {
		return nil, err
	}
	w.Repository, err = refs.IssueRepository(ctx, q, issue)
	if err != nil {
		return nil, err
	}
	w.OpeningGitHubReference, w.openingInIssueRepo, err = readOpeningGitHubReference(ctx, q, issue, w.Repository)
	if err != nil {
		return nil, err
	}
	if err := w.readTaskAttempts(ctx, q); err != nil {
		return nil, err
	}
	for i := range w.Attempts {
		a := &w.Attempts[i]
		if a.TeamIssue == "" || a.TeamIssue == w.Issue {
			continue
		}
		a.CustodyPrevious = new("")
		if prior := w.outsideCustodyPredecessor(a); prior != nil {
			a.CustodyPrevious = &prior.ID
		}
	}
	if !w.Plan.TaskForm() {
		steps, err := IssueSteps(ctx, q, issue)
		if err != nil {
			return nil, err
		}
		w.positionalSteps = steps
		for _, step := range steps {
			record := step.Record()
			w.addAttempt(TaskAttempt{ID: step.ID, Task: step.Task, Definition: report.AttemptPlanTask{ID: step.Task, Role: step.Role, Type: step.Type},
				StartedAt: step.StartedAt, Step: &record})
		}
	}
	if err := w.readEvidence(ctx, q); err != nil {
		return nil, err
	}
	return w, nil
}

func IssueHasTaskAttempts(ctx context.Context, q store.Queryer, issue string) (bool, error) {
	var held bool
	err := q.QueryRow(ctx, `select exists (select from workflow_task_attempts where issue_key = $1)`, issue).Scan(&held)
	return held, err
}

//carry:part native_steps.go

//carry:part task_snapshot_views.go

func (w *TaskWorkflow) addAttempt(a TaskAttempt) {
	a.Inputs, a.Launches, a.Independent = []AttemptInput{}, []AttemptLaunch{}, []string{}
	if a.Findings == nil {
		a.Findings = []string{}
	}
	state := w.byAttempt[a.ID]
	state.index = len(w.Attempts)
	w.byAttempt[a.ID] = state
	w.Attempts = append(w.Attempts, a)
}

// Attempt finds an exact saved attempt, including one that no longer holds its task.
func (w *TaskWorkflow) Attempt(id string) *TaskAttempt {
	if state, ok := w.byAttempt[id]; ok {
		return &w.Attempts[state.index]
	}
	return nil
}

// TaskResultAttempt follows the selected result once its team has released custody.
func (w *TaskWorkflow) TaskResultAttempt(slot *TaskSlot) *TaskAttempt {
	if slot == nil || slot.Cancelled {
		return nil
	}
	if slot.Attempt != "" {
		return w.Attempt(slot.Attempt)
	}
	return w.Attempt(w.byTaskKey[slot.Key].resultAttempt)
}

func (w *TaskWorkflow) setSlotResultAttempt(slot *TaskSlot, attempt string) {
	state, ok := w.byTaskKey[slot.Key]
	if !ok && slot.Key == PlanningTaskKey {
		state.index = -1
	}
	state.resultAttempt = attempt
	w.byTaskKey[slot.Key] = state
}

//carry:part task_snapshot_views.go

// Slot finds the custody slot by its stable task key, not its current slug.
func (w *TaskWorkflow) Slot(key string) *TaskSlot {
	if key == PlanningTaskKey {
		return w.PlanCustody
	}
	if state, ok := w.byTaskKey[key]; ok {
		return &w.Tasks[state.index]
	}
	return nil
}

func (w *TaskWorkflow) PlanTask(slug string) *PlanTask {
	if slug == PlanningTaskKey {
		return &PlanTask{ID: PlanningTaskKey, BlockID: PlanningTaskKey, Role: "planner"}
	}
	if i, ok := w.bySlug[slug]; ok {
		return &w.Plan.Tasks[i]
	}
	return w.generatedPlanTask(slug)
}

func (w *TaskWorkflow) MatchTask(key string) (*TaskSlot, *PlanTask) {
	if slot := w.Slot(key); slot != nil {
		return slot, w.PlanTask(slot.ID)
	}
	if task := w.Plan.TaskByKey(key); task != nil && task.BlockID == key {
		return w.Slot(task.TaskKey()), task
	}
	if task := w.PlanTask(key); task != nil && task.BlockID == "" {
		return w.Slot(task.TaskKey()), task
	}
	return nil, nil
}

func (w *TaskWorkflow) readTaskAttempts(ctx context.Context, q store.Queryer) error {
	issue := w.Issue
	w.PlanCustody = &TaskSlot{ID: PlanningTaskKey, Key: PlanningTaskKey, Role: "planner", ReadinessRevision: 1}
	taskForm := w.Plan.TaskForm()
	if taskForm {
		for i := range w.Plan.Tasks {
			w.bySlug[w.Plan.Tasks[i].ID] = i
		}
	}
	if err := readTaskRows(ctx, q, issue, `
		with carried as (
		    select coalesce(nullif(task->>'block_id', ''), 'default/' || (task->>'id')) as task_key
		    from workflow_task_imports i cross join lateral jsonb_array_elements(
		        case when jsonb_typeof(i.contents#>'{plan,tasks}') = 'array'
		            then i.contents#>'{plan,tasks}' else '[]'::jsonb end
		    ) as plan(task)
		    where i.issue_key = $1 and (i.contents->'completed_without_commit') ? (task->>'id')
		)
		select s.task_id, s.task_key, s.readiness_revision, coalesce(s.attempt::text, ''), coalesce(s.result_attempt::text, ''),
		       coalesce(s.release_id::text, ''), s.closed_at, s.cancelled, s.cancel_reason, coalesce(s.fixes_defect::text, ''), s.archive,
		       s.cancellation_plan_id::text, s.cancellation_plan_version,
		       case when not s.cancelled and (s.closed_at is not null or s.result_attempt is not null) then exists (
		           select 1 from workflow_task_failure_rounds r
		           where r.issue_key = s.issue_key and r.merged_into is null and coalesce(s.attempt, s.result_attempt) = any(r.failed)
		       ) else false end,
		       carried.task_key is not null and s.closed_at is not null and s.attempt is null
		            and s.result_attempt is null and s.release_id is null and not s.cancelled
		from workflow_task_slots s left join carried on carried.task_key = s.task_key
		where s.issue_key = $1 order by s.task_id, s.task_key`, func(row pgx.Rows) error {
		var slot TaskSlot
		var state taskSlotState
		var cancelPlan *string
		var cancelVersion *int64
		if err := row.Scan(&slot.ID, &slot.Key, &slot.ReadinessRevision, &slot.Attempt, &state.resultAttempt, &slot.ReleaseID,
			&slot.ClosedAt, &slot.Cancelled, &slot.CancelReason, &state.fixesDefect, &slot.Archive, &cancelPlan, &cancelVersion,
			&state.failedWhenClosed, &slot.CompletedWithoutCommit); err != nil {
			return err
		}
		if cancelPlan != nil && cancelVersion != nil {
			slot.Cancellation = &report.TaskCancellation{PlanID: *cancelPlan, Version: *cancelVersion}
		}
		if slot.Key == PlanningTaskKey {
			slot.Role = w.PlanCustody.Role
			w.PlanCustody = &slot
			state.index = -1
			w.byTaskKey[slot.Key] = state
			return nil
		}
		state.index = len(w.Tasks)
		w.byTaskKey[slot.Key] = state
		w.Tasks = append(w.Tasks, slot)
		return nil
	}); err != nil {
		return err
	}
	if err := readTaskRows(ctx, q, issue, `
		select a.id::text, a.task_id, a.task_key, a.team_run::text, a.team_project, a.plan_id, a.plan_version, a.task,
		       coalesce(a.previous_attempt::text, ''), a.started_at, coalesce(a.fix_check, ''), coalesce(a.failure_round::text, ''),
		       case when a.task ? 'return_findings'
		            then array(select jsonb_array_elements_text(a.task->'return_findings'))
		            else coalesce(round.reports::text[], '{}') end || array(
		          select r.id::text from workflow_run_reports r
		          where r.issue_key = a.issue_key and r.run_id = a.previous_attempt and r.state = 'historical'
		          order by r.seq
		       ), exists (
		          select 1 from workflow_task_failure_rounds released
		          where released.issue_key = a.issue_key and a.id = any(released.released)
		       ), exists (
		          select 1 from workflow_task_imports i
		          cross join lateral jsonb_array_elements(nullif(i.contents->'attempts', 'null'::jsonb)) imported(attempt)
		          where i.issue_key = a.issue_key and imported.attempt->>'id' = a.id::text
		       ) or exists (
		          select 1 from workflow_task_import_continuations c
		          where c.issue_key = a.issue_key and c.run_id = a.id
		       )
		from workflow_task_attempts a left join workflow_task_failure_rounds round
		  on round.issue_key = a.issue_key and round.id = a.failure_round
		where a.issue_key = $1 order by a.started_at, a.id`, func(row pgx.Rows) error {
		var a TaskAttempt
		var stored storedTaskDefinition
		var round string
		var custodyReleased, imported bool
		if err := row.Scan(&a.ID, &a.Task, &a.TaskKey, &a.TeamRun, &a.TeamProject, &a.PlanID, &a.PlanVersion, &stored, &a.Previous,
			&a.StartedAt, &a.FixCheck, &round, &a.Findings, &custodyReleased, &imported); err != nil {
			return err
		}
		a.FailureRound = round
		a.Definition, a.Authority, a.TeamIssue = report.AttemptPlanTask(stored.PlanTask), stored.TaskAuthority, stored.TeamIssue
		w.byAttempt[a.ID] = taskAttemptState{round: round, testedFailure: stored.TestedFailure, launchRoleTypes: stored.LaunchRoleTypes,
			custodyPrevious: stored.CustodyPrevious, custodyReleased: custodyReleased, revokedByFold: stored.RevokedByFold,
			imported: imported && taskForm}
		w.addAttempt(a)
		return nil
	}); err != nil {
		return err
	}
	if taskForm {
		if err := w.readPreparedTaskPlacements(ctx, q); err != nil {
			return err
		}
		if err := w.readImportedLegacyReviewIDs(ctx, q); err != nil {
			return err
		}
	}
	if err := readTaskRows(ctx, q, issue, `
		select attempt::text, input_attempt::text, attests from workflow_task_attempt_inputs
		where issue_key = $1 order by attempt, input_attempt`, func(row pgx.Rows) error {
		var id string
		var input AttemptInput
		if err := row.Scan(&id, &input.Attempt, &input.Attests); err != nil {
			return err
		}
		a := w.Attempt(id)
		a.Inputs = append(a.Inputs, input)
		return nil
	}); err != nil {
		return err
	}
	if err := readTaskRows(ctx, q, issue, `
		select id::text, inputs::text[], members::text[], failed::text[], reports::text[], released::text[]
		from workflow_task_failure_rounds where issue_key = $1 and finished_at is null order by id`, func(row pgx.Rows) error {
		var round TaskFailureRound
		if err := row.Scan(&round.ID, &round.Inputs, &round.Members, &round.Failed, &round.Reports, &round.Released); err != nil {
			return err
		}
		w.FailureRounds = append(w.FailureRounds, round)
		return nil
	}); err != nil {
		return err
	}
	if err := readTaskRows(ctx, q, issue, `
		select source::text, fix, round::text, repo, head, check_id,
		       serial, log_url, job_name, coalesce(event_cursor, 0), coalesce(ci_result_id, '')
		from (
			select source, fix::text, round, repo, head, check_id, serial, log_url, job_name, event_cursor, ci_result_id
			from workflow_task_ci_failures where issue_key = $1
			union all
			select p.source, '', p.round, p.repo, p.head, p.check_id, p.serial, p.log_url, p.job_name, p.event_cursor, p.ci_result_id
			from workflow_task_pending_ci_failures p where p.issue_key = $1 and not exists (
				select from workflow_task_ci_failures a where a.issue_key = $1 and a.source = p.source
				and lower(a.repo) = lower(p.repo) and a.head = p.head and a.check_id = p.check_id
			)
		) failures order by serial, check_id`, func(row pgx.Rows) error {
		var failure TaskCIFailure
		if err := row.Scan(&failure.Source, &failure.Fix, &failure.Round, &failure.Repository, &failure.Head,
			&failure.Check, &failure.Serial, &failure.LogURL, &failure.JobName, &failure.EventCursor, &failure.ResultID); err != nil {
			return err
		}
		w.CIFailures = append(w.CIFailures, failure)
		return nil
	}); err != nil {
		return err
	}
	return readTaskRows(ctx, q, issue, `select attempt::text, receipt::text from workflow_task_defects where issue_key = $1 order by attempt, receipt`, func(row pgx.Rows) error {
		var d TaskDefect
		if err := row.Scan(&d.Attempt, &d.Receipt); err != nil {
			return err
		}
		w.Defects = append(w.Defects, d)
		return nil
	})
}

func (w *TaskWorkflow) readPreparedTaskPlacements(ctx context.Context, q store.Queryer) error {
	version := 0
	if w.Plan.Document != nil {
		version = w.Plan.Document.Version
	}
	rows, err := q.Query(ctx, `
		select a.id::text, imported.attempt->'prepared_placement'
		from workflow_task_imports i
		cross join lateral jsonb_path_query(i.contents, '$.attempts[*] ? (@.prepared_placement.type() == "object")') imported(attempt)
		join workflow_task_attempts a on a.issue_key = i.issue_key and a.id = (imported.attempt->>'id')::uuid
		join workflow_task_slots s on s.issue_key = a.issue_key and s.task_key = a.task_key
			and s.task_id = a.task_id and s.attempt = a.id and s.closed_at is null and not s.cancelled
		where i.issue_key = $1 and i.plan_id::text = $2 and (i.contents#>>'{plan,generation}')::bigint = $3
			and a.plan_id = $2 and a.plan_version = $4 and a.task_id = imported.attempt->>'task'
			and a.team_run::text = imported.attempt->>'team_run' and imported.attempt->>'current' = 'true'`,
		w.Issue, w.Plan.ID, w.Plan.Generation, version)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var placement report.Placement
		if err := rows.Scan(&id, &placement); err != nil {
			return err
		}
		attempt := w.Attempt(id)
		task := w.PlanTask(attempt.Task)
		if task != nil && task.TaskKey() == attempt.TaskKey && w.preparedPlacementMatches(*task, &placement) {
			attempt.PreparedPlacement = &placement
		}
	}
	return rows.Err()
}

func (w *TaskWorkflow) readImportedLegacyReviewIDs(ctx context.Context, q store.Queryer) error {
	return readTaskRows(ctx, q, w.Issue, `
		select a.id::text, (imported.attempt->>'legacy_review_id')::bigint
		from workflow_task_imports i
		cross join lateral jsonb_path_query(i.contents, '$.attempts[*] ? (@.legacy_review_id.type() == "number")') imported(attempt)
		join workflow_task_attempts a on a.issue_key = i.issue_key and a.id = (imported.attempt->>'id')::uuid
		  and a.plan_id = i.plan_id::text and a.task_id = imported.attempt->>'task'
		  and a.team_run::text = imported.attempt->>'team_run'
		where i.issue_key = $1`, func(row pgx.Rows) error {
		var id string
		var review int64
		if err := row.Scan(&id, &review); err != nil {
			return err
		}
		w.Attempt(id).LegacyReviewID = review
		return nil
	})
}

func (w *TaskWorkflow) readEvidence(ctx context.Context, q store.Queryer) error {
	issue := w.Issue
	if err := readTaskRows(ctx, q, issue, `
		select run_id::text, launch, session, retired, agent_key, placement,
		       coalesce(end_result, ''), coalesce(readiness_revision, 0), execution_model, ended_at, (scope_end->>'at')::timestamptz,
		       coalesce(review_base, ''), coalesce(binding_id::text, ''), review_comparison, durable_reports, worker_key_thumbprint is not null
		from workflow_run_launches where issue_key = $1 order by run_id, launch`, func(row pgx.Rows) error {
		var id, binding string
		var launch AttemptLaunch
		var durableReports bool
		if err := row.Scan(&id, &launch.Number, &launch.Session, &launch.Retired, &launch.Agent, &launch.Placement,
			&launch.EndResult, &launch.ReadinessRevision, &launch.ExecutionModel, &launch.EndedAt, &launch.ScopeEndedAt,
			&launch.ReviewBase, &binding, &launch.ReviewComparison, &durableReports, &launch.WorkerKeyBound); err != nil {
			return err
		}
		if durableReports {
			launch.ReportWriteRoute = report.DurableWriteRoute
		}
		if a := w.Attempt(id); a != nil {
			state := w.byAttempt[a.ID]
			if state.launchBindings == nil {
				state.launchBindings = make(map[int64]string)
			}
			state.launchBindings[launch.Number] = binding
			w.byAttempt[a.ID] = state
			launch.RoleType = state.launchRoleTypes[launch.Number]
			a.RoleType = launch.RoleType
			a.Launches = append(a.Launches, launch)
		}
		return nil
	}); err != nil {
		return err
	}
	if err := readTaskRows(ctx, q, issue, `
		select r.id::text, r.run_id::text, r.launch, l.session, r.summary, r.verdict, r.commit_id,
		       coalesce(h.body, ''), r.return_to, r.failed_tasks, r.result_pull_request, r.rating, r.rating_reason,
		       coalesce(h.id::text, ''),
		       coalesce(h.version, 0), r.state, r.reason, coalesce(r.notice, ''), coalesce(r.check_serial, 0), coalesce(r.task_decision, ''),
		       coalesce(r.tested_commit, ''), r.checks_not_passed, r.protected_test_evidence,
		       coalesce(r.pull_repository_id, 0), coalesce(r.pull_request_id, 0), r.pull_identity_checked, r.received_at
		from workflow_run_reports r join workflow_run_launches l using (issue_key, run_id, launch)
		left join handoffs h on h.id = r.handoff_id
		where r.issue_key = $1 and r.state in ('accepted', 'applied') order by r.seq`, func(row pgx.Rows) error {
		r := report.Receipt{Issue: issue}
		var launch, serial int64
		var decision report.TaskDecision
		var tested string
		var notPassed []string
		var protectedTest *protectedTestEvidence
		var repositoryID, pullID int64
		var identityChecked bool
		if err := row.Scan(&r.ID, &r.Run, &launch, &r.Session, &r.Summary, &r.Verdict, &r.Commit, &r.Body, &r.ReturnTo,
			&r.FailedTasks, &r.PullRequest, &r.Rating, &r.RatingReason, &r.HandoffID, &r.HandoffVersion, &r.Status, &r.Reason, &r.Notice,
			&serial, &decision, &tested, &notPassed, &protectedTest, &repositoryID, &pullID, &identityChecked, &r.ReceivedAt); err != nil {
			return err
		}
		r.Launch = uint64(launch)
		if a := w.Attempt(r.Run); a != nil {
			a.Report, a.Decision, a.CheckSerial = &r, decision, serial
			a.TestedCommit, a.ChecksNotPassed = tested, notPassed
			state := w.byAttempt[a.ID]
			a.RoleType = cmp.Or(state.launchRoleTypes[launch], a.Definition.Type)
			state.decision, state.protectedTestEvidence = decision, protectedTest
			state.pullRepositoryID, state.pullRequestID = repositoryID, pullID
			state.identityChecked = identityChecked
			w.byAttempt[a.ID] = state
		}
		return nil
	}); err != nil {
		return err
	}
	if err := w.readChecks(ctx, q); err != nil {
		return err
	}
	return w.readTaskPulls(ctx, q)
}

//carry:part task_deliveries.go

func (w *TaskWorkflow) rememberTaskDecision(id string, decision report.TaskDecision) {
	state := w.byAttempt[id]
	state.decision = decision
	w.byAttempt[id] = state
}

//carry:part task_published_checks.go

//carry:part task_pulls.go

//carry:part task_published_checks.go

//carry:part task_pulls.go

//carry:part task_standing.go

//carry:part task_deliveries.go

//carry:part task_standing.go

//carry:part task_deliveries.go

//carry:part task_standing.go

//carry:part task_deliveries.go

//carry:part task_standing.go
