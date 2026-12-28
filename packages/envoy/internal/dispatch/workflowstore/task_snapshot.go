package workflowstore

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type (
	TaskSlot         = report.TaskSlot
	TaskChild        = report.TaskChild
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
	launchRoleTypes       map[int64]string
}

// taskSlotState holds a slot's stored facts that the snapshot does not serialize.
// The plan's custody slot is not in Tasks, so its index is -1; Slot answers it directly.
type taskSlotState struct {
	index            int
	failedWhenClosed bool
	resultAttempt    string
	fixesDefect      string
}

type taskCheckHead struct{ repository, head string }

type taskCIObservation struct {
	resultID, logURL, jobName *string
}

type taskCheckState struct {
	pullRequests       []int
	ci                 map[string]taskCIObservation
	checkArtifact      string
	pullChecks         *PublishedPullChecks
	scopePending       bool
	scopeStampMismatch bool
}

// PublishedPullChecks records which published states belong to each pull.
// The event cursor binds the projection to the containing check state set.
type PublishedPullChecks struct {
	EventSeq            int64            `json:"event_seq"`
	VerificationVersion int              `json:"verification_version"`
	Pulls               []PullCheckScope `json:"pulls"`
}

type PullCheckScope struct {
	Repository string   `json:"repository"`
	Number     int      `json:"number"`
	Branch     string   `json:"branch"`
	Checks     []string `json:"checks"`
}

type taskPullID struct {
	repository string
	number     int
}

// taskPullState holds a pull request's delivery facts that the snapshot does not serialize.
type taskPullState struct {
	applicabilityBranch, applicabilityRepository    string
	carriedReceipts, joinedReceipts, landedReceipts []string
	joinedMerge, pendingJoiner                      string
}

// TaskWorkflow couples the public snapshot to the stored facts needed to decide
// custody and report transitions. Only the snapshot is serialized by the route.
type TaskWorkflow struct {
	report.TaskWorkflow
	Status               string `json:"-"`
	Plan                 *Plan  `json:"-"`
	byAttempt            map[string]taskAttemptState
	byTaskKey            map[string]taskSlotState
	bySlug               map[string]int
	checkState           map[taskCheckHead]taskCheckState
	pullState            map[taskPullID]taskPullState
	positionalSteps      []StepRead
	dependencies         map[string]resolvedTaskDependencies
	blockedBy            []string
	verificationArtifact string
	verificationVersion  int
}

// FixesDefect names the delivered defect that the slot's task was added to fix.
func (w *TaskWorkflow) FixesDefect(slot *TaskSlot) string {
	return w.byTaskKey[slot.Key].fixesDefect
}

// DeliveryMerge is the merge commit that delivers this pull request into its repository's default
// branch: its own merge where it is protected, otherwise the merge of the pull request it merged
// through.
func (w *TaskWorkflow) DeliveryMerge(pull *TaskPull) string {
	if pull.Protected {
		return pull.Merge
	}
	return w.pullFacts(pull).joinedMerge
}

// PendingJoiner names the open pull request this one merged through, while that one has no
// delivering merge of its own.
func (w *TaskWorkflow) PendingJoiner(pull *TaskPull) string {
	return w.pullFacts(pull).pendingJoiner
}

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
	w, err := readTaskWorkflowFacts(ctx, q, issue)
	if err != nil {
		return nil, err
	}
	if w.Plan.TaskForm() {
		if err := w.ResolveDependencies(ctx, q); err != nil {
			return nil, err
		}
		if w.dependencies == nil {
			w.dependencies = make(map[string]resolvedTaskDependencies)
		}
		w.derive()
		if err := w.readSelectedDeliveryReadiness(ctx, q); err != nil {
			return nil, err
		}
	}
	if held := w.Attempt(w.PlanCustody.Attempt); held != nil {
		held.Current = w.PlanCustody.ClosedAt == nil && !w.PlanCustody.Cancelled
		w.PlanCustody.TeamRun = held.TeamRun
		w.PlanCustody.LaunchReady = w.LaunchAllowed(held)
	}
	w.PlanCustody.Ready = w.Open && w.PlanCustody.ClosedAt == nil && !w.PlanCustody.Cancelled && w.PlanCustody.Attempt == ""
	return w, nil
}

func readTaskWorkflowFacts(ctx context.Context, q store.Queryer, issue string) (*TaskWorkflow, error) {
	w := &TaskWorkflow{
		TaskWorkflow: report.TaskWorkflow{Issue: issue, Tasks: []TaskSlot{}, Attempts: []TaskAttempt{},
			FailureRounds: []TaskFailureRound{}, Checks: []TaskCheckSet{}, PullRequests: []TaskPull{},
			Defects: []TaskDefect{}, CIFailures: []TaskCIFailure{}},
		byAttempt: map[string]taskAttemptState{}, byTaskKey: map[string]taskSlotState{}, bySlug: map[string]int{},
	}
	if err := q.QueryRow(ctx, `
		select i.project_key, i.closed_at is null, i.last_seq, i.status,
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
		where i.key = $1`, issue).Scan(&w.Project, &w.Open, &w.Revision, &w.Status, &w.blockedBy,
		&w.verificationArtifact, &w.verificationVersion); err != nil {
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
	w.OpeningGitHubReference, err = ReadOpeningGitHubReference(ctx, q, issue, w.Repository)
	if err != nil {
		return nil, err
	}
	if err := w.readTaskAttempts(ctx, q); err != nil {
		return nil, err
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

// ReadTaskRoles fills the snapshot's displayed roles, including cancelled tasks
// that never had an attempt. Only the selected slot may use the current plan role.
func (w *TaskWorkflow) ReadTaskRoles(ctx context.Context, q store.Queryer) error {
	var missing map[string]*TaskSlot
	for i := range w.Tasks {
		slot := &w.Tasks[i]
		if task := w.PlanTask(slot.ID); task != nil && task.TaskKey() == slot.Key {
			slot.Role = task.Role
		} else {
			if missing == nil {
				missing = make(map[string]*TaskSlot)
			}
			missing[slot.Key] = slot
		}
	}
	if len(missing) == 0 {
		return nil
	}
	plans, err := IssuesPlans(ctx, q, []string{w.Issue})
	if err != nil {
		return err
	}
	for _, version := range slices.Backward(plans[w.Issue].Versions) {
		for _, task := range version.Plan.Tasks {
			key := task.TaskKey()
			if slot := missing[key]; slot != nil && task.Role != "" {
				slot.Role = task.Role
				delete(missing, key)
			}
		}
		if len(missing) == 0 {
			break
		}
	}
	for _, slot := range missing {
		if attempt := w.ReleaseOwner(slot); attempt != nil {
			slot.Role = attempt.Definition.Role
		}
	}
	return nil
}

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

func (w *TaskWorkflow) FilterTaskTeamIdentity(visible func(string) bool) {
	for i := range w.Attempts {
		attempt := &w.Attempts[i]
		if attempt.TeamProject != "" && attempt.TeamProject != w.Project && !visible(attempt.TeamProject) {
			attempt.TeamProject, attempt.TeamIssue, attempt.TeamRun = "", "", ""
			if slot := w.Slot(attempt.TaskKey); slot != nil && slot.Attempt == attempt.ID {
				slot.TeamRun = ""
			}
		}
	}
}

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
	if w.Plan.TaskForm() {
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
		if err := row.Scan(&slot.ID, &slot.Key, &slot.ReadinessRevision, &slot.Attempt, &state.resultAttempt, &slot.ReleaseID,
			&slot.ClosedAt, &slot.Cancelled, &slot.CancelReason, &state.fixesDefect, &slot.Archive, &state.failedWhenClosed,
			&slot.CompletedWithoutCommit); err != nil {
			return err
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
		       coalesce(round.reports::text[], '{}') || array(
		          select r.id::text from workflow_run_reports r
		          where r.issue_key = a.issue_key and r.run_id = a.previous_attempt and r.state = 'historical'
		          order by r.seq
		       )
		from workflow_task_attempts a left join workflow_task_failure_rounds round
		  on round.issue_key = a.issue_key and round.id = a.failure_round
		where a.issue_key = $1 order by a.started_at, a.id`, func(row pgx.Rows) error {
		var a TaskAttempt
		var stored storedTaskDefinition
		var round string
		if err := row.Scan(&a.ID, &a.Task, &a.TaskKey, &a.TeamRun, &a.TeamProject, &a.PlanID, &a.PlanVersion, &stored, &a.Previous,
			&a.StartedAt, &a.FixCheck, &round, &a.Findings); err != nil {
			return err
		}
		a.Definition, a.Authority, a.TeamIssue = report.AttemptPlanTask(stored.PlanTask), stored.TaskAuthority, stored.TeamIssue
		w.byAttempt[a.ID] = taskAttemptState{round: round, launchRoleTypes: stored.LaunchRoleTypes}
		w.addAttempt(a)
		return nil
	}); err != nil {
		return err
	}
	if w.Plan.TaskForm() {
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
		select f.source::text, f.fix::text, f.round::text, f.repo, f.head, f.check_id, f.serial, f.log_url, f.job_name
		from workflow_task_ci_failures f where f.issue_key = $1 order by f.serial, f.check_id`, func(row pgx.Rows) error {
		var failure TaskCIFailure
		if err := row.Scan(&failure.Source, &failure.Fix, &failure.Round, &failure.Repository, &failure.Head,
			&failure.Check, &failure.Serial, &failure.LogURL, &failure.JobName); err != nil {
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
		       coalesce(end_result, ''), coalesce(readiness_revision, 0), execution_model, ended_at,
		       coalesce(review_base, ''), review_comparison, durable_reports
		from workflow_run_launches where issue_key = $1 order by run_id, launch`, func(row pgx.Rows) error {
		var id string
		var launch AttemptLaunch
		var durableReports bool
		if err := row.Scan(&id, &launch.Number, &launch.Session, &launch.Retired, &launch.Agent, &launch.Placement,
			&launch.EndResult, &launch.ReadinessRevision, &launch.ExecutionModel, &launch.EndedAt,
			&launch.ReviewBase, &launch.ReviewComparison, &durableReports); err != nil {
			return err
		}
		if durableReports {
			launch.ReportWriteRoute = report.DurableWriteRoute
		}
		if a := w.Attempt(id); a != nil {
			launch.RoleType = w.byAttempt[a.ID].launchRoleTypes[launch.Number]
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
		       coalesce(h.version, 0), r.state, r.reason, coalesce(r.check_serial, 0), coalesce(r.task_decision, ''),
		       r.protected_test_evidence
		from workflow_run_reports r join workflow_run_launches l using (issue_key, run_id, launch)
		left join handoffs h on h.id = r.handoff_id
		where r.issue_key = $1 and r.state in ('accepted', 'applied') order by r.seq`, func(row pgx.Rows) error {
		r := report.Receipt{Issue: issue}
		var launch, serial int64
		var decision report.TaskDecision
		var protectedTest *protectedTestEvidence
		if err := row.Scan(&r.ID, &r.Run, &launch, &r.Session, &r.Summary, &r.Verdict, &r.Commit, &r.Body, &r.ReturnTo,
			&r.FailedTasks, &r.PullRequest, &r.Rating, &r.RatingReason, &r.HandoffID, &r.HandoffVersion, &r.Status, &r.Reason,
			&serial, &decision, &protectedTest); err != nil {
			return err
		}
		r.Launch = uint64(launch)
		if a := w.Attempt(r.Run); a != nil {
			a.Report, a.Decision, a.CheckSerial = &r, decision, serial
			state := w.byAttempt[a.ID]
			state.decision, state.protectedTestEvidence = decision, protectedTest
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

func (w *TaskWorkflow) rememberTaskDecision(id string, decision report.TaskDecision) {
	state := w.byAttempt[id]
	state.decision = decision
	w.byAttempt[id] = state
}

func (w *TaskWorkflow) readChecks(ctx context.Context, q store.Queryer) error {
	return readTaskRows(ctx, q, w.Issue, `
		select s.repo, s.head_sha, coalesce(v.serial, 0), s.pull_requests, s.pull_checks, s.event_seq, coalesce(s.check_artifact_id::text, ''),
		       exists (select from check_state_pull_scope_owed o where o.issue_key = s.issue_key),
		       coalesce(s.verification_serial <= v.verification_serial and v.basis_owed is null and v.parent_verification_owed is null, false),
		       ids.id, coalesce(c.state, 'unknown'), coalesce(c.reason, ''), coalesce(c.ci_case, ''), coalesce(c.event_seq, 0),
		       c.ci_result_id, c.ci_log_url, c.ci_job_name
		from check_state_sets s left join check_state_serials v using (issue_key)
		left join lateral unnest(s.checks) ids(id) on true
		left join check_states c on c.issue_key = s.issue_key and c.repo = s.repo and c.head_sha = s.head_sha and c.check_block_id = ids.id
		where s.issue_key = $1 order by s.repo, s.head_sha, ids.id`, func(row pgx.Rows) error {
		var repo, head, artifact string
		var serial int64
		var current, scopePending bool
		var pullRequests []int
		var scope *PublishedPullChecks
		var scopeSeq int64
		var id *string
		var check TaskCheck
		var ci taskCIObservation
		if err := row.Scan(&repo, &head, &serial, &pullRequests, &scope, &scopeSeq, &artifact, &scopePending, &current, &id, &check.State, &check.Reason,
			&check.CI, &check.Cursor, &ci.resultID, &ci.logURL, &ci.jobName); err != nil {
			return err
		}
		if len(w.Checks) == 0 || w.Checks[len(w.Checks)-1].Repository != repo || w.Checks[len(w.Checks)-1].Head != head {
			w.Checks = append(w.Checks, TaskCheckSet{Repository: repo, Head: head, Serial: serial,
				Current: current, Checks: []TaskCheck{}})
			if w.checkState == nil {
				w.checkState = make(map[taskCheckHead]taskCheckState)
			}
			w.checkState[taskCheckHead{repo, head}] = taskCheckState{pullRequests: pullRequests, checkArtifact: artifact, pullChecks: scope,
				scopePending: scopePending, scopeStampMismatch: scope != nil && (scopeSeq == 0 || scope.EventSeq != scopeSeq)}
		}
		if id != nil {
			check.ID = *id
			set := &w.Checks[len(w.Checks)-1]
			set.Checks = append(set.Checks, check)
			if ci.resultID != nil || ci.logURL != nil || ci.jobName != nil {
				key := taskCheckHead{repo, head}
				facts := w.checkState[key]
				if facts.ci == nil {
					facts.ci = make(map[string]taskCIObservation)
				}
				facts.ci[check.ID] = ci
				w.checkState[key] = facts
			}
		}
		return nil
	})
}

func (w *TaskWorkflow) checkSet(repository, head string) *TaskCheckSet {
	for i := range w.Checks {
		set := &w.Checks[i]
		if strings.EqualFold(set.Repository, repository) && set.Head == head {
			return set
		}
	}
	return nil
}

// checkFacts answers a check set's stored facts that the snapshot does not serialize.
func (w *TaskWorkflow) checkFacts(set *TaskCheckSet) taskCheckState {
	if set == nil {
		return taskCheckState{}
	}
	return w.checkState[taskCheckHead{set.Repository, set.Head}]
}

// PullChecksAllowMerge reads the publisher's current applicability, then its
// existing verdicts. A present scope with no checks is a known empty scope.
func (w *TaskWorkflow) PullChecksAllowMerge(pull *TaskPull) bool {
	if w.verificationArtifact == "" {
		return true
	}
	set := w.checkSet(w.pullCheckRepository(pull), pull.Head)
	ids, known := w.scopedPullChecks(set, w.checkFacts(set), pull)
	if !known {
		return false
	}
	for _, id := range ids {
		if !slices.ContainsFunc(set.Checks, func(check TaskCheck) bool {
			return check.ID == id && check.Cursor != 0 && check.State == model.PassStandsYes
		}) {
			return false
		}
	}
	return true
}

func (w *TaskWorkflow) pullCheckRepository(pull *TaskPull) string {
	return cmp.Or(w.pullFacts(pull).applicabilityRepository, pull.Repository)
}

func scopeCurrent(set *TaskCheckSet, facts taskCheckState) bool {
	return set != nil && set.Current && !facts.scopePending && !facts.scopeStampMismatch
}

func (w *TaskWorkflow) scopedPullChecks(set *TaskCheckSet, facts taskCheckState, pull *TaskPull) ([]string, bool) {
	if !scopeCurrent(set, facts) || facts.pullChecks == nil || pull == nil {
		return nil, false
	}
	applicability := w.pullFacts(pull)
	if w.verificationArtifact != "" && (facts.checkArtifact != w.verificationArtifact ||
		facts.pullChecks.VerificationVersion != w.verificationVersion) {
		return nil, false
	}
	var scope *PullCheckScope
	for i := range facts.pullChecks.Pulls {
		candidate := &facts.pullChecks.Pulls[i]
		if candidate.Number != pull.Number || !strings.EqualFold(candidate.Repository, pull.Repository) ||
			candidate.Branch != applicability.applicabilityBranch {
			continue
		}
		if scope != nil {
			return nil, false
		}
		scope = candidate
	}
	if scope == nil || scope.Checks == nil {
		return nil, false
	}
	return scope.Checks, true
}

// Older publishers retain the head union. It can name a task's evidence only
// when it names one pull; a scoped or pending shared head cannot borrow it.
func (w *TaskWorkflow) taskPullChecks(set *TaskCheckSet, facts taskCheckState, pull *TaskPull, number int) ([]string, bool) {
	if !scopeCurrent(set, facts) || !slices.Contains(facts.pullRequests, number) {
		return nil, false
	}
	if facts.pullChecks == nil || facts.pullChecks.Pulls == nil {
		return nil, w.verificationArtifact == "" && len(facts.pullRequests) == 1
	}
	return w.scopedPullChecks(set, facts, pull)
}

// A revision-only launch can name a pull through the work it was taken to
// attest. Only its recorded inputs at that revision can supply pull authority.
func (w *TaskWorkflow) visitTestingCheckTargets(a *TaskAttempt, placement *report.Placement, head string, visit func(string, *TaskPull, int)) bool {
	if head == "" {
		return false
	}
	repo := placement.Repository
	if number := placement.PullRequest; number > 0 {
		pull := w.Pull(repo, number)
		if pull != nil {
			repo = w.pullCheckRepository(pull)
		}
		visit(repo, pull, number)
		return true
	}
	hasProducer, matched, known := false, false, true
	for _, edge := range a.Inputs {
		if !edge.Attests {
			continue
		}
		input := w.Attempt(edge.Attempt)
		if input == nil {
			known = false
			continue
		}
		if !PlanTask(input.Definition).ProducesWork() {
			continue
		}
		hasProducer = true
		if input.Report == nil {
			known = false
			continue
		}
		if input.Report.Commit != head {
			continue
		}
		pull := w.ReportedPull(input)
		if pull == nil || !strings.EqualFold(repo, pull.Repository) && !strings.EqualFold(repo, w.pullCheckRepository(pull)) {
			known = false
			continue
		}
		matched = true
		visit(w.pullCheckRepository(pull), pull, pull.Number)
	}
	if !hasProducer && known {
		visit(repo, nil, 0)
		return true
	}
	return matched && known
}

// TestingDecision judges a tester's launch from the checks published at its tested head.
// A historical report with checks still pending waits rather than fails.
func (w *TaskWorkflow) TestingDecision(a *TaskAttempt, placement *report.Placement, commit string, historical bool) (report.TaskDecision, int64) {
	head := TestedHead(placement, commit)
	var serial int64
	waiting, failed, scopeKnown := false, false, true
	bound := w.visitTestingCheckTargets(a, placement, head, func(repo string, pull *TaskPull, number int) {
		set := w.checkSet(repo, head)
		if set != nil {
			serial = max(serial, set.Serial)
		}
		facts := w.checkFacts(set)
		if !scopeCurrent(set, facts) || set.Serial == 0 {
			scopeKnown = false
			return
		}
		var ids []string
		if number > 0 {
			var known bool
			ids, known = w.taskPullChecks(set, facts, pull, number)
			if !known {
				scopeKnown = false
				return
			}
		}
		pending, failure := testingCheckVerdicts(set, ids)
		waiting, failed = waiting || pending, failed || failure
	})
	if !bound || !scopeKnown {
		return report.TaskWaiting, serial
	}
	if failed && !(historical && waiting) {
		return report.TaskFail, serial
	}
	if waiting {
		return report.TaskWaiting, serial
	}
	return report.TaskPass, serial
}

func testingCheckVerdicts(set *TaskCheckSet, ids []string) (waiting, failed bool) {
	matched := 0
	for _, check := range set.Checks {
		if ids != nil && !slices.Contains(ids, check.ID) {
			continue
		}
		matched++
		switch {
		case check.CI != "":
			// CI drives repair and delivery, not the tester's verdict.
			continue
		case check.Cursor == 0:
			waiting = true
		case check.State == model.PassStandsNo && check.Reason == model.PassSubjectReasonFail:
			failed = true
		case check.State != model.PassStandsYes:
			waiting = true
		}
	}
	return waiting || ids != nil && matched != len(ids), failed
}

func (w *TaskWorkflow) Pull(repo string, number int) *TaskPull {
	for i := range w.PullRequests {
		p := &w.PullRequests[i]
		if strings.EqualFold(p.Repository, repo) && p.Number == number {
			return p
		}
	}
	return nil
}

// pullFacts answers a pull request's stored delivery facts that the snapshot does not serialize.
func (w *TaskWorkflow) pullFacts(pull *TaskPull) taskPullState {
	if pull == nil {
		return taskPullState{}
	}
	return w.pullState[taskPullID{pull.Repository, pull.Number}]
}

func (w *TaskWorkflow) addPull(pull TaskPull, facts taskPullState) {
	if w.pullState == nil {
		w.pullState = make(map[taskPullID]taskPullState)
	}
	w.pullState[taskPullID{pull.Repository, pull.Number}] = facts
	w.PullRequests = append(w.PullRequests, pull)
}

func (w *TaskWorkflow) ReportedPull(attempt *TaskAttempt) *TaskPull {
	pull := ResultPullRequest(attempt)
	if pull == nil {
		return nil
	}
	return w.Pull(pull.Repository, pull.Number)
}

// ResultPullRequest returns the reported output, or the launch's bound pull request.
func ResultPullRequest(attempt *TaskAttempt) *report.ResultPullRequest {
	if attempt.Report == nil {
		return nil
	}
	if output := attempt.Report.PullRequest; output != nil {
		return output
	}
	for _, launch := range slices.Backward(attempt.Launches) {
		if uint64(launch.Number) == attempt.Report.Launch && launch.Placement != nil && launch.Placement.PullRequest > 0 {
			return &report.ResultPullRequest{Repository: launch.Placement.Repository, Number: launch.Placement.PullRequest}
		}
	}
	return nil
}

func (w *TaskWorkflow) InputsCurrent(a *TaskAttempt) bool {
	if w.dependencies != nil && w.Plan.TaskByKey(a.TaskKey) != nil && !w.DependencyBasisCurrent(a) {
		return false
	}
	for _, edge := range a.Inputs {
		input := w.Attempt(edge.Attempt)
		if input == nil || !w.inputStillStands(input) || !w.InputsCurrent(input) {
			return false
		}
	}
	return true
}

func selectedAttempt(slot *TaskSlot, attempt *TaskAttempt) bool {
	return slot != nil && slot.Attempt == attempt.ID && !slot.Cancelled
}

func (w *TaskWorkflow) inputStillStands(input *TaskAttempt) bool {
	slot := w.Slot(input.TaskKey)
	fix := w.TaskResultAttempt(slot)
	if fix == nil || input.Report == nil {
		return false
	}
	if fix == input {
		return input.Delivered || input.Decision == report.TaskPass && !w.byTaskKey[slot.Key].failedWhenClosed
	}
	if slot.ClosedAt != nil {
		return false
	}
	return fix.Previous == input.ID && fix.FixCheck != "" && fix.Report != nil &&
		fix.Decision == report.TaskPass && input.Report.Commit != "" && input.Report.Commit == fix.Report.Commit
}

// holdJoinedDeliveries keeps a joined delivery undelivered until its merged pull request holds the
// report of each joined input: the gate's joined carry before the merge, or the post-merge proof
// (UnheldJoinedInputs), shows that the joined head or the protected merge commit holds that input's
// passed commit. A joined delivery delivers its inputs' work too, and unknown evidence is not
// delivery (R51). Each set of inputs is read before any delivery changes, so the order of the
// attempts changes nothing.
func (w *TaskWorkflow) holdJoinedDeliveries() {
	joined := make(map[*TaskAttempt]map[string]*TaskAttempt)
	for i := range w.Attempts {
		if a := &w.Attempts[i]; a.Delivered {
			joined[a] = w.MergeContributors(a)
		}
	}
	for a, contributors := range joined {
		pull := w.ReportedPull(a)
		for _, input := range contributors {
			if input != a && !w.pullHoldsReport(pull, input.Report) {
				a.Delivered = false
				break
			}
		}
	}
}

// JoinedInputProof is one joined input whose passed commit a post-merge read must find inside the
// protected merge commit: its receipt, that commit, and the review base its launch read the commit
// from.
type JoinedInputProof struct {
	Receipt, Commit, Base string
}

// UnheldJoinedInputs returns, sorted by receipt, the joined inputs of source that its protected
// merged pull request does not hold yet. A post-merge read of each against the protected merge
// commit, the tree that landed, lets the pull request hold them (R51: a verified merge can deliver
// another task's work). It returns nil when no post-merge proof applies: pull is not source's
// protected merge at the head source reported, source is delivered already, or the gate's joined
// carry owns that head (HasJoinedApproval, also when the gate withdrew it). It also returns nil
// when an input has no standing pass, or no launch review base to read from: that input stays
// unknown, so the delivery stays held.
func (w *TaskWorkflow) UnheldJoinedInputs(source *TaskAttempt, pull *TaskPull) []JoinedInputProof {
	if source == nil || source.Delivered || source.Report == nil || pull == nil || !pull.Protected ||
		w.DeliveryMerge(pull) == "" || pull.Head != source.Report.Commit || w.HasJoinedApproval(pull, source.Report.ID) {
		return nil
	}
	var proofs []JoinedInputProof
	for _, input := range w.MergeContributors(source) {
		if input == source || w.pullHoldsReport(pull, input.Report) {
			continue
		}
		launch := reportLaunch(input, pull.Repository)
		if !input.PassStands || launch == nil || !commitid.Valid(launch.ReviewBase) || !commitid.Valid(input.Report.Commit) {
			return nil
		}
		proofs = append(proofs, JoinedInputProof{Receipt: input.Report.ID, Commit: input.Report.Commit, Base: launch.ReviewBase})
	}
	slices.SortFunc(proofs, func(a, b JoinedInputProof) int { return strings.Compare(a.Receipt, b.Receipt) })
	return proofs
}

func (w *TaskWorkflow) deriveAttempts() {
	for i := range w.Attempts {
		a := &w.Attempts[i]
		slot := w.Slot(a.TaskKey)
		a.Current = selectedAttempt(slot, a) && slot.ClosedAt == nil
		pull := w.ReportedPull(a)
		_, generated := generatedTaskOf(a.TaskKey)
		a.Delivered = !generated && PlanTask(a.Definition).ProducesWork() && pull != nil && w.DeliveryMerge(pull) != "" &&
			w.pullHoldsReport(pull, a.Report) && !w.JoinedDeliveryOwed(pull, a.Report)
	}
	w.holdJoinedDeliveries()
	for i := range w.Attempts {
		a := &w.Attempts[i]
		latest := a.LatestLaunch()
		state := w.byAttempt[a.ID]
		if state.protectedTestEvidence != nil &&
			(a.Report == nil || latest == nil || latest.Placement == nil || uint64(latest.Number) != a.Report.Launch) {
			a.Decision = report.TaskWaiting
			continue
		}
		if a.Report == nil || !PlanTask(a.Definition).Testing() || state.decision != report.TaskPass {
			continue
		}
		if a.CheckSerial > 0 && !w.testingInputsMatchPlan(a) {
			a.Decision = report.TaskWaiting
			continue
		}
		if w.testingDecisionFinal(a) {
			continue
		}
		if latest != nil && latest.Placement != nil && uint64(latest.Number) == a.Report.Launch {
			decision, serial := w.TestingDecision(a, latest.Placement, a.Report.Commit, false)
			if decision == report.TaskPass && serial >= a.CheckSerial {
				continue
			}
			if w.protectedTestPassStands(a) {
				a.Decision = report.TaskPass
			} else {
				a.Decision = report.TaskWaiting
			}
		}
	}
	for i := range w.Attempts {
		a := &w.Attempts[i]
		a.Independent = a.Independent[:0]
		a.PassStands = w.attemptPassStands(a)
		if !a.PassStands {
			continue
		}
		for _, edge := range a.Inputs {
			if source := w.Attempt(edge.Attempt); edge.Attests && w.IndependentOf(a, source) {
				a.Independent = append(a.Independent, source.TaskKey)
			}
		}
	}
}

func (w *TaskWorkflow) attemptPassStands(a *TaskAttempt) bool {
	slot := w.Slot(a.TaskKey)
	if w.TaskResultAttempt(slot) != a || w.byTaskKey[slot.Key].failedWhenClosed || a.Report == nil || a.Decision != report.TaskPass {
		return false
	}
	if _, merge, production := w.ProductionMerge(a); production {
		return merge != "" && merge == a.Report.Commit
	}
	return w.InputsCurrent(a) && !w.missingMergeCheckHead(a)
}

func reviewsExistingPull(task PlanTask) bool {
	return task.Role == "reviewer" || task.Role == "acceptance"
}

func (w *TaskWorkflow) checkedPullDeliveryBasis(a *TaskAttempt) []*TaskAttempt {
	if !reviewsExistingPull(PlanTask(a.Definition)) || !a.PassStands || a.Report.Commit == "" {
		return nil
	}
	task := w.Plan.TaskByKey(a.TaskKey)
	if task == nil || task.ChildIssue != "" || !reviewsExistingPull(*task) ||
		task.Merges == nil || !*task.Merges || task.PullRequest <= 0 {
		return nil
	}
	pull := w.ReportedPull(a)
	if pull == nil || !pull.Protected || pull.State != "merged" || pull.Merge == "" ||
		pull.Number != task.PullRequest || !w.taskBindsRepository(*task, pull.Repository) ||
		pull.Head != a.Report.Commit || w.JoinedDeliveryOwed(pull, a.Report) ||
		!w.checkStandsAtPull(a, *task, pull, true) {
		return nil
	}
	contributions, plannedChecks := mergePlanTasks(w.Plan, *task)
	if slices.ContainsFunc(contributions, PlanTask.ProducesWork) {
		return nil
	}
	basis := []*TaskAttempt{a}
	for _, other := range w.Plan.Tasks {
		if other.TaskKey() == task.TaskKey() {
			continue
		}
		slot := w.Slot(other.TaskKey())
		if slot != nil && slot.Cancelled {
			continue
		}
		check := w.TaskResultAttempt(slot)
		bound := other.PullRequest == pull.Number && w.taskBindsRepository(other, pull.Repository)
		if check != nil {
			ref := ResultPullRequest(check)
			bound = bound || ref != nil && ref.Number == pull.Number && strings.EqualFold(ref.Repository, pull.Repository)
		}
		if bound && w.SeparatelyMerges(other) {
			return nil
		}
		required := slices.ContainsFunc(plannedChecks, func(planned PlanTask) bool {
			return planned.TaskKey() == other.TaskKey()
		})
		acceptance := other.Role == "acceptance" &&
			(bound || w.Plan.Group == "owner-alone" || w.acceptanceNeedsCheckedTask(other, task.TaskKey()))
		if !required && !acceptance {
			continue
		}
		if !w.checkStandsAtPull(check, other, pull, false) {
			return nil
		}
		basis = append(basis, check)
	}
	return basis
}

func (w *TaskWorkflow) acceptanceNeedsCheckedTask(task PlanTask, key string) bool {
	seen := make(map[string]bool)
	var needs func(PlanTask) bool
	needs = func(task PlanTask) bool {
		if seen[task.TaskKey()] {
			return false
		}
		seen[task.TaskKey()] = true
		found := false
		w.visitLocalTaskInputs(task, func(input *PlanTask, _ bool) bool {
			found = input.TaskKey() == key || input.Checking() && needs(*input)
			return !found
		})
		return found
	}
	return needs(task)
}

func (w *TaskWorkflow) taskBindsRepository(task PlanTask, repo string) bool {
	repository := task.Repository
	if repository == "" && w.Repository != nil {
		repository = *w.Repository
	}
	return strings.EqualFold(repository, repo)
}

func (w *TaskWorkflow) checkStandsAtPull(a *TaskAttempt, task PlanTask, pull *TaskPull, bound bool) bool {
	if a == nil || !a.PassStands || a.Report.Verdict == "fail" || a.Report.Commit != pull.Head ||
		!w.localDeliveryBasisMatches(a, task) {
		return false
	}
	launch := a.LatestLaunch()
	if launch == nil || launch.EndResult == report.CheckoutMismatch || launch.Placement == nil ||
		!a.Report.ForLaunch(w.Issue, a.ID, uint64(launch.Number), launch.Session) {
		return false
	}
	placement := launch.Placement
	return strings.EqualFold(placement.Repository, pull.Repository) && placement.Revision == pull.Head &&
		(placement.PullRequest == pull.Number || !bound && placement.PullRequest == 0)
}

func (w *TaskWorkflow) localDeliveryBasisMatches(attempt *TaskAttempt, task PlanTask) bool {
	checked := make(map[string]bool)
	var matches func(*TaskAttempt, PlanTask) bool
	matches = func(attempt *TaskAttempt, task PlanTask) bool {
		if checked[attempt.ID] {
			return true
		}
		checked[attempt.ID] = true
		definition := attempt.Definition
		if definition.Role != task.Role || definition.Agent != task.Agent || definition.Type != task.Type ||
			!w.localInputsMatchPlan(attempt, task) {
			return false
		}
		for _, edge := range attempt.Inputs {
			input := w.Attempt(edge.Attempt)
			selected := w.Plan.TaskByKey(input.TaskKey)
			if selected == nil {
				return false
			}
			if PlanTask(input.Definition).ProducesWork() {
				if !w.SeparatelyMerges(*selected) {
					return false
				}
				if input.Delivered {
					continue
				}
			}
			if !matches(input, *selected) {
				return false
			}
		}
		return true
	}
	return matches(attempt, task)
}

func (w *TaskWorkflow) derive() {
	w.deriveAttempts()
	if w.dependencies != nil {
		for i := range w.Attempts {
			a := &w.Attempts[i]
			a.Delivered = a.Delivered || len(w.checkedPullDeliveryBasis(a)) > 0
		}
		for i := range w.Attempts {
			a := &w.Attempts[i]
			if task, generated := generatedTaskOf(a.TaskKey); generated && task.role == generatedProduction {
				a.PassStands = w.attemptPassStands(a)
			}
		}
	}
	unfinished := w.currentChangeUnfinished()
	for i := range w.Tasks {
		slot := &w.Tasks[i]
		if w.deriveGeneratedTaskSlot(slot) {
			continue
		}
		if a := w.Attempt(slot.Attempt); a != nil {
			slot.TeamRun = a.TeamRun
			slot.LaunchReady = w.LaunchAllowed(a)
		}
		if dependency, ok := w.dependencies[slot.Key]; ok {
			slot.DependencyInputs = slices.Clone(dependency.inputs)
			if dependency.delegated != nil {
				result := *dependency.delegated
				slot.DelegatedResult = &result
			}
		}
		if task := w.PlanTask(slot.ID); task != nil {
			// Only the selected slot may use the current plan role (ReadTaskRoles).
			if task.TaskKey() == slot.Key {
				slot.Role = task.Role
			}
			slot.Ready = w.Open && slot.ClosedAt == nil && !slot.Cancelled && w.ReadyToTake(slot, *task) &&
				(w.FixesDefect(slot) == "" || !unfinished)
		}
	}
}

// currentChangeUnfinished reports whether a task of the current change is unfinished (R22: the next
// change does not start while any current task is unfinished, including a waiting task). The next
// change is the tasks that fix a defect recorded after delivery; every other selected task is current.
// A current task is finished once it is cancelled or closed, its pass stands, or its work is delivered.
func (w *TaskWorkflow) currentChangeUnfinished() bool {
	for i := range w.Tasks {
		slot := &w.Tasks[i]
		if slot.Cancelled || slot.ClosedAt != nil || w.FixesDefect(slot) != "" {
			continue
		}
		if _, generated := generatedTaskOf(slot.Key); generated {
			continue
		}
		task := w.PlanTask(slot.ID)
		if task == nil || task.TaskKey() != slot.Key || task.Role == "retro" {
			continue
		}
		if a := w.TaskResultAttempt(slot); a == nil || !a.PassStands && !a.Delivered {
			return true
		}
	}
	return false
}

func (w *TaskWorkflow) IndependentOf(check, contribution *TaskAttempt) bool {
	if contribution == nil || check.Report == nil {
		return false
	}
	launch := check.LatestLaunch()
	if launch == nil || launch.Agent == "" {
		return false
	}
	agent := canonicalTaskAgent(launch.Agent)
	for i := range w.Attempts {
		a := &w.Attempts[i]
		if a.TaskKey == contribution.TaskKey && PlanTask(a.Definition).ProducesWork() && a.Report != nil {
			if source := a.LatestLaunch(); source == nil || source.Agent == "" ||
				canonicalTaskAgent(source.Agent) == agent || source.Session == launch.Session {
				return false
			}
		}
	}
	return true
}

func canonicalTaskAgent(agent string) string {
	if agent == "owner" {
		return "architect"
	}
	return agent
}

func (task PlanTask) Testing() bool {
	duty, generated := generatedTaskOf(task.TaskKey())
	return !(generated && duty.role == generatedProduction) && (task.Role == "tester" || task.Type == "testing")
}

func (task PlanTask) Checking() bool {
	return task.Testing() || task.Role == "reviewer" || task.Role == RoleAcceptance || task.Type == "reviewing" || len(task.Attests) > 0
}

func (task PlanTask) Joins() bool { return task.Role == "joiner" || task.Type == "joining" }

func (task PlanTask) ProducesWork() bool {
	return task.Role == "implementer" || task.Type == "implementation" || task.Joins()
}

func (w *TaskWorkflow) SeparatelyMerges(task PlanTask) bool {
	return w.Plan.SeparatelyMerges(task)
}

func (w *TaskWorkflow) CurrentInputs(task PlanTask) ([]AttemptInput, bool) {
	if _, ready := w.DependencyInputs(task); !ready {
		return nil, false
	}
	inputs := make([]AttemptInput, 0, len(taskNeeds(task))+len(task.Attests))
	add := func(p *PlanTask, attests bool) bool {
		if p.ChildIssue != "" {
			return w.dependencies[p.TaskKey()].delegated != nil
		}
		slot := w.Slot(p.TaskKey())
		if w.completedWithoutCommitSatisfies(task, *p, slot, attests) {
			return true
		}
		a := w.TaskResultAttempt(slot)
		if a == nil || !a.PassStands && !a.Delivered {
			return false
		}
		if !w.reviewReadyForSuccessor(a) {
			return false
		}
		if w.needsTaskDelivery(task, *p) && !a.Delivered {
			return false
		}
		if i := slices.IndexFunc(inputs, func(in AttemptInput) bool { return in.Attempt == a.ID }); i >= 0 {
			inputs[i].Attests = inputs[i].Attests || attests
		} else {
			inputs = append(inputs, AttemptInput{Attempt: a.ID, Attests: attests})
		}
		return true
	}
	if !w.visitLocalTaskInputs(task, add) {
		return nil, false
	}
	return inputs, true
}

func (w *TaskWorkflow) completedWithoutCommitSatisfies(task, input PlanTask, slot *TaskSlot, attests bool) bool {
	return slot != nil && slot.CompletedWithoutCommit && !attests && !w.needsTaskDelivery(task, input)
}

func (w *TaskWorkflow) visitLocalTaskInputs(task PlanTask, visit func(*PlanTask, bool) bool) bool {
	add := func(input *PlanTask, attests bool) bool {
		return input != nil && visit(input, attests)
	}
	for _, slug := range taskNeeds(task) {
		if !IsQualifiedNeed(slug) && !add(w.PlanTask(slug), false) {
			return false
		}
	}
	for _, need := range task.QualifiedNeeds {
		if need.Issue == w.Issue && need.TaskKey != "" && !add(w.Plan.TaskByKey(need.TaskKey), false) {
			return false
		}
	}
	for _, slug := range task.Attests {
		if !add(w.PlanTask(slug), true) {
			return false
		}
	}
	return true
}

func (w *TaskWorkflow) ReadyToTake(slot *TaskSlot, task PlanTask) bool {
	inputs, ready := w.CurrentInputs(task)
	return ready && w.readyForTaskInputs(slot, inputs)
}

func (w *TaskWorkflow) InputsHeld(key, attempt string, inputs []AttemptInput) bool {
	for _, round := range w.FailureRounds {
		shares := slices.ContainsFunc(inputs, func(in AttemptInput) bool { return in.Attests && slices.Contains(round.Inputs, in.Attempt) })
		if !shares || slices.Contains(round.Members, attempt) && !slices.Contains(round.Released, attempt) {
			continue
		}
		if slices.ContainsFunc(round.Released, func(id string) bool {
			old := w.Attempt(id)
			return old != nil && old.TaskKey == key
		}) {
			continue
		}
		return true
	}
	return false
}
