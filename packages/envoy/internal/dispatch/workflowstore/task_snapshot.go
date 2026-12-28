package workflowstore

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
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

type taskAttemptState struct {
	index    int
	decision report.TaskDecision
	round    string
	// The GitHub IDs the attempt's accepted report recorded, and whether Dispatch checked them
	// against its own observations when it accepted the report.
	pullRepositoryID int64
	pullRequestID    int64
	identityChecked  bool
}

type taskSlotState struct {
	index            int
	failedWhenClosed bool
	fixesDefect      string
}

// taskPullJoin is how a pull request that did not merge to its repository's default branch
// reached it: the merge of the pull request that joined it there, or that pull request while it is
// still unmerged.
type taskPullJoin struct {
	merge, pendingJoiner string
}

// taskPullIdentity is the GitHub identity of an attributed pull request row, and the time of its
// state: its merge for a merged row, else its newest event.
type taskPullIdentity struct {
	repositoryID  int64
	pullRequestID int64
	stateAt       *time.Time
}

type MergeInclusion struct {
	Repository      string `json:"repo"`
	Reported        string `json:"reported_sha"`
	Head            string `json:"head_sha"`
	Merge           string `json:"merge_sha"`
	AcceptedAttempt string `json:"accepted_attempt"`
	AcceptedReport  string `json:"accepted_report"`
	RepositoryID    int64  `json:"repository_id"`
	PullNumber      int    `json:"pull_number"`
	PullRequestID   int64  `json:"pull_request_id"`
}

func (inclusion MergeInclusion) CanCompare() bool {
	return inclusion.Merge != "" && inclusion.RepositoryID > 0 && inclusion.PullRequestID > 0
}

func (inclusion MergeInclusion) record(ctx context.Context, q refs.Execer, included bool) error {
	_, err := q.Exec(ctx, `
		insert into workflow_merge_inclusions
			(repo, reported_sha, head_sha, merge_sha, accepted_attempt, repository_id, pull_number, accepted_report, pull_request_id, included)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) on conflict do nothing
	`, inclusion.Repository, inclusion.Reported, inclusion.Head, inclusion.Merge, inclusion.AcceptedAttempt,
		inclusion.RepositoryID, inclusion.PullNumber, inclusion.AcceptedReport, inclusion.PullRequestID, included)
	return err
}

type taskCheckHead struct{ repository, head string }

type taskCIObservation struct {
	resultID, logURL, jobName *string
}

type taskCheckState struct {
	pullRequests []int
	ci           map[string]taskCIObservation
}

// TaskWorkflow couples the public snapshot to the stored facts needed to decide
// custody and report transitions. Only the snapshot is serialized by the route.
type TaskWorkflow struct {
	report.TaskWorkflow
	Plan            *Plan `json:"-"`
	byAttempt       map[string]taskAttemptState
	byTaskKey       map[string]taskSlotState
	bySlug          map[string]int
	checkState      map[taskCheckHead]taskCheckState
	carriedReceipts map[report.ResultPullRequest][]string
	pullJoins       map[report.ResultPullRequest]taskPullJoin
	pullIdentities  map[report.ResultPullRequest]taskPullIdentity
	mergeInclusions map[MergeInclusion]bool
}

func taskPullKey(p *TaskPull) report.ResultPullRequest {
	return report.ResultPullRequest{Repository: p.Repository, Number: p.Number}
}

func (w *TaskWorkflow) pullIdentity(p *TaskPull) taskPullIdentity {
	return w.pullIdentities[taskPullKey(p)]
}

// FixesDefect is the receipt of the defect report the slot's task fixes, as the newest plan
// version that held the task named it, or "" where it named none.
func (w *TaskWorkflow) FixesDefect(slot *TaskSlot) string {
	if slot == nil {
		return ""
	}
	return w.byTaskKey[slot.Key].fixesDefect
}

// DeliveryMerge is the merge that brought the pull request's work to its repository's default
// branch: its own merge when it is protected, else the merge of the pull request that joined it.
func (w *TaskWorkflow) DeliveryMerge(p *TaskPull) string {
	if p.Protected {
		return p.Merge
	}
	return w.pullJoins[report.ResultPullRequest{Repository: p.Repository, Number: p.Number}].merge
}

// PendingJoiner names the unmerged pull request (owner/repo#number) that would bring the pull
// request's merge to its repository's default branch, or "" where there is none.
func (w *TaskWorkflow) PendingJoiner(p *TaskPull) string {
	return w.pullJoins[report.ResultPullRequest{Repository: p.Repository, Number: p.Number}].pendingJoiner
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
	return readTaskWorkflow(ctx, q, issue, nil)
}

func ReadTaskWorkflowForClose(ctx context.Context, tx pgx.Tx, issue string, answers map[MergeInclusion]bool) (*TaskWorkflow, error) {
	if len(answers) == 0 {
		return ReadTaskWorkflow(ctx, tx, issue)
	}
	return readTaskWorkflow(ctx, tx, issue, func(w *TaskWorkflow) error {
		for i := range w.Tasks {
			slot := &w.Tasks[i]
			inclusion, _, _ := w.ReportMergeInclusion(w.TaskResultAttempt(slot))
			if included, ok := answers[inclusion]; ok && !slot.Cancelled && inclusion.CanCompare() {
				if err := inclusion.record(ctx, tx, included); err != nil {
					return fmt.Errorf("record whether %s was delivered by the protected merge %s: %w", inclusion.Reported, inclusion.Merge, err)
				}
			}
		}
		return nil
	})
}

func readTaskWorkflow(ctx context.Context, q store.Queryer, issue string, recordInclusions func(*TaskWorkflow) error) (*TaskWorkflow, error) {
	w := &TaskWorkflow{
		TaskWorkflow: report.TaskWorkflow{Issue: issue, Tasks: []TaskSlot{}, Attempts: []TaskAttempt{},
			FailureRounds: []TaskFailureRound{}, Checks: []TaskCheckSet{}, PullRequests: []TaskPull{},
			Defects: []TaskDefect{}, CIFailures: []TaskCIFailure{}},
		byAttempt: map[string]taskAttemptState{}, byTaskKey: map[string]taskSlotState{}, bySlug: map[string]int{},
	}
	if err := q.QueryRow(ctx, `select project_key, closed_at is null, last_seq from issues where key = $1`, issue).Scan(&w.Project, &w.Open, &w.Revision); err != nil {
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
	if w.Plan.TaskForm() {
		if err := w.readTaskAttempts(ctx, q); err != nil {
			return nil, err
		}
	} else {
		steps, err := IssueSteps(ctx, q, issue)
		if err != nil {
			return nil, err
		}
		for _, step := range steps {
			record := step.Record()
			w.addAttempt(TaskAttempt{ID: step.ID, Task: step.Task, Definition: report.AttemptPlanTask{ID: step.Task, Role: step.Role, Type: step.Type},
				StartedAt: step.StartedAt, Step: &record})
		}
	}
	if err := w.readEvidence(ctx, q); err != nil {
		return nil, err
	}
	if w.Plan.TaskForm() {
		if recordInclusions != nil {
			if err := recordInclusions(w); err != nil {
				return nil, err
			}
		}
		if err := w.readMergeInclusions(ctx, q); err != nil {
			return nil, err
		}
		w.derive()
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
		if attempt := w.releaseOwner(slot); attempt != nil {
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

func (w *TaskWorkflow) TaskResultAttempt(slot *TaskSlot) *TaskAttempt {
	if slot == nil {
		return nil
	}
	return w.Attempt(slot.Attempt)
}

// Slot finds the custody slot by its stable task key, not its current slug.
func (w *TaskWorkflow) Slot(key string) *TaskSlot {
	if state, ok := w.byTaskKey[key]; ok {
		return &w.Tasks[state.index]
	}
	return nil
}

func (w *TaskWorkflow) PlanTask(slug string) *PlanTask {
	if i, ok := w.bySlug[slug]; ok {
		return &w.Plan.Tasks[i]
	}
	return nil
}

func (w *TaskWorkflow) MatchTask(key string) (*TaskSlot, *PlanTask) {
	if slot := w.Slot(key); slot != nil {
		return slot, w.PlanTask(slot.ID)
	}
	if task := w.PlanTask(key); task != nil && task.BlockID == "" {
		return w.Slot(task.TaskKey()), task
	}
	return nil, nil
}

func (w *TaskWorkflow) readTaskAttempts(ctx context.Context, q store.Queryer) error {
	issue := w.Issue
	for i := range w.Plan.Tasks {
		w.bySlug[w.Plan.Tasks[i].ID] = i
	}
	if err := readTaskRows(ctx, q, issue, `
		select s.task_id, s.task_key, s.readiness_revision, coalesce(s.attempt::text, ''), coalesce(s.release_id::text, ''),
		       s.closed_at, s.cancelled, s.cancel_reason, coalesce(s.fixes_defect::text, ''), s.archive,
		       case when s.closed_at is not null and not s.cancelled then exists (
		           select 1 from workflow_task_failure_rounds r
		           where r.issue_key = s.issue_key and r.merged_into is null and s.attempt = any(r.failed)
		       ) else false end
		from workflow_task_slots s where s.issue_key = $1 order by s.task_id, s.task_key`, func(row pgx.Rows) error {
		var slot TaskSlot
		var failed bool
		var fixesDefect string
		if err := row.Scan(&slot.ID, &slot.Key, &slot.ReadinessRevision, &slot.Attempt, &slot.ReleaseID,
			&slot.ClosedAt, &slot.Cancelled, &slot.CancelReason, &fixesDefect, &slot.Archive, &failed); err != nil {
			return err
		}
		w.byTaskKey[slot.Key] = taskSlotState{index: len(w.Tasks), failedWhenClosed: failed, fixesDefect: fixesDefect}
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
		var round string
		if err := row.Scan(&a.ID, &a.Task, &a.TaskKey, &a.TeamRun, &a.TeamProject, &a.PlanID, &a.PlanVersion, &a.Definition, &a.Previous,
			&a.StartedAt, &a.FixCheck, &round, &a.Findings); err != nil {
			return err
		}
		if round != "" {
			w.byAttempt[a.ID] = taskAttemptState{round: round}
		}
		w.addAttempt(a)
		return nil
	}); err != nil {
		return err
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

func (w *TaskWorkflow) readEvidence(ctx context.Context, q store.Queryer) error {
	issue := w.Issue
	if err := readTaskRows(ctx, q, issue, `
		select run_id::text, launch, session, retired, agent_key, placement, execution_model, ended_at
		from workflow_run_launches where issue_key = $1 order by run_id, launch`, func(row pgx.Rows) error {
		var id string
		var launch AttemptLaunch
		if err := row.Scan(&id, &launch.Number, &launch.Session, &launch.Retired, &launch.Agent, &launch.Placement,
			&launch.ExecutionModel, &launch.EndedAt); err != nil {
			return err
		}
		if a := w.Attempt(id); a != nil {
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
		       coalesce(r.pull_repository_id, 0), coalesce(r.pull_request_id, 0), r.pull_identity_checked
		from workflow_run_reports r join workflow_run_launches l using (issue_key, run_id, launch)
		left join handoffs h on h.id = r.handoff_id
		where r.issue_key = $1 and r.state in ('accepted', 'applied') order by r.seq`, func(row pgx.Rows) error {
		r := report.Receipt{Issue: issue}
		var launch, serial int64
		var decision report.TaskDecision
		var repositoryID, pullID int64
		var identityChecked bool
		if err := row.Scan(&r.ID, &r.Run, &launch, &r.Session, &r.Summary, &r.Verdict, &r.Commit, &r.Body, &r.ReturnTo,
			&r.FailedTasks, &r.PullRequest, &r.Rating, &r.RatingReason, &r.HandoffID, &r.HandoffVersion, &r.Status, &r.Reason,
			&serial, &decision, &repositoryID, &pullID, &identityChecked); err != nil {
			return err
		}
		r.Launch = uint64(launch)
		if a := w.Attempt(r.Run); a != nil {
			a.Report, a.Decision, a.CheckSerial = &r, decision, serial
			w.rememberTaskDecision(a.ID, decision)
			state := w.byAttempt[a.ID]
			state.pullRepositoryID, state.pullRequestID, state.identityChecked = repositoryID, pullID, identityChecked
			w.byAttempt[a.ID] = state
		}
		return nil
	}); err != nil {
		return err
	}
	if err := w.readChecks(ctx, q); err != nil {
		return err
	}
	return readTaskRows(ctx, q, issue, `
		select h.repo, h.number, h.head_sha, coalesce(h.merge_commit_sha, ''), h.state, h.base_ref,
		       `+store.ProtectedPullRequestMerge+`,
		       coalesce(case when `+store.RepositoryDefaultBranch+` = h.base_ref and j.issue_key is distinct from h.issue_key
		                     then j.delivered_merge end, ''),
		       coalesce(case when `+store.RepositoryDefaultBranch+` = h.base_ref and j.state <> 'closed' and j.delivered_merge = ''
		                          and j.issue_key is distinct from h.issue_key then j.repo || '#' || j.number end, ''),
		       array(select c.receipt_id::text from workflow_task_carried_heads c
		             where c.issue_key = h.issue_key and c.repository = lower(h.repo) and c.pull_request = h.number
		               and c.base_ref = h.base_ref and c.head_sha = h.head_sha),
		       coalesce(h.pull_repository_id, 0), coalesce(h.pull_request_id, 0),
		       case when h.state = 'merged' then coalesce(h.merged_at, h.event_at) else h.event_at end
		from pull_request_heads h `+store.PullRequestDefaultBranchJoins+`
		`+store.PullRequestMergeTargetJoin+`
		where h.issue_key = $1 and h.attribution_complete order by h.repo, h.number`, func(row pgx.Rows) error {
		var p TaskPull
		var receipts []string
		var join taskPullJoin
		var identity taskPullIdentity
		if err := row.Scan(&p.Repository, &p.Number, &p.Head, &p.Merge, &p.State, &p.Base, &p.Protected,
			&join.merge, &join.pendingJoiner, &receipts, &identity.repositoryID, &identity.pullRequestID, &identity.stateAt); err != nil {
			return err
		}
		if identity != (taskPullIdentity{}) {
			if w.pullIdentities == nil {
				w.pullIdentities = make(map[report.ResultPullRequest]taskPullIdentity)
			}
			w.pullIdentities[taskPullKey(&p)] = identity
		}
		if len(receipts) != 0 {
			if w.carriedReceipts == nil {
				w.carriedReceipts = make(map[report.ResultPullRequest][]string)
			}
			w.carriedReceipts[report.ResultPullRequest{Repository: p.Repository, Number: p.Number}] = receipts
		}
		if join != (taskPullJoin{}) {
			if w.pullJoins == nil {
				w.pullJoins = make(map[report.ResultPullRequest]taskPullJoin)
			}
			w.pullJoins[report.ResultPullRequest{Repository: p.Repository, Number: p.Number}] = join
		}
		w.PullRequests = append(w.PullRequests, p)
		return nil
	})
}

func (w *TaskWorkflow) readMergeInclusions(ctx context.Context, q store.Queryer) error {
	var keys []MergeInclusion
	seen := make(map[MergeInclusion]bool)
	for i := range w.Attempts {
		a := &w.Attempts[i]
		key := w.mergeInclusionOf(a, w.DeliveryPull(a))
		if key.CanCompare() && !seen[key] {
			keys = append(keys, key)
			seen[key] = true
		}
	}
	if len(keys) == 0 {
		return nil
	}
	rows, err := q.Query(ctx, `
		select evidence.repo, evidence.reported_sha, evidence.head_sha, evidence.merge_sha, evidence.accepted_attempt::text,
		       evidence.repository_id, evidence.pull_number, evidence.accepted_report::text, evidence.pull_request_id, evidence.included
		from jsonb_to_recordset($1::jsonb) as wanted(repo text, reported_sha text, head_sha text, merge_sha text,
		                                           accepted_attempt uuid, repository_id bigint, pull_number bigint,
		                                           accepted_report uuid, pull_request_id bigint)
		join workflow_merge_inclusions evidence using (repo, reported_sha, head_sha, merge_sha, accepted_attempt,
		                                              repository_id, pull_number, accepted_report, pull_request_id)
	`, keys)
	if err != nil {
		return err
	}
	defer rows.Close()
	w.mergeInclusions = make(map[MergeInclusion]bool)
	for rows.Next() {
		var key MergeInclusion
		var included bool
		if err := rows.Scan(&key.Repository, &key.Reported, &key.Head, &key.Merge, &key.AcceptedAttempt,
			&key.RepositoryID, &key.PullNumber, &key.AcceptedReport, &key.PullRequestID, &included); err != nil {
			return err
		}
		w.mergeInclusions[key] = included
	}
	return rows.Err()
}

func (w *TaskWorkflow) mergeInclusionOf(attempt *TaskAttempt, pull *TaskPull) MergeInclusion {
	if pull == nil || attempt.Report.Commit == "" || pull.Head == "" || pull.Head == attempt.Report.Commit ||
		slices.Contains(w.carriedReceipts[taskPullKey(pull)], attempt.Report.ID) {
		return MergeInclusion{}
	}
	reported := ResultPullRequest(attempt)
	if reported == nil {
		return MergeInclusion{}
	}
	identity := w.pullIdentity(pull)
	return MergeInclusion{Repository: strings.ToLower(reported.Repository), Reported: attempt.Report.Commit,
		Head: pull.Head, Merge: w.DeliveryMerge(pull), AcceptedAttempt: attempt.ID, AcceptedReport: attempt.Report.ID,
		RepositoryID: identity.repositoryID, PullNumber: pull.Number, PullRequestID: identity.pullRequestID}
}

func (w *TaskWorkflow) ReportMergeInclusion(attempt *TaskAttempt) (key MergeInclusion, included, known bool) {
	if attempt == nil {
		return MergeInclusion{}, false, false
	}
	key = w.mergeInclusionOf(attempt, w.DeliveryPull(attempt))
	included, known = w.mergeInclusions[key]
	return key, included, known
}

func (w *TaskWorkflow) rememberTaskDecision(id string, decision report.TaskDecision) {
	state := w.byAttempt[id]
	state.decision = decision
	w.byAttempt[id] = state
}

func (w *TaskWorkflow) readChecks(ctx context.Context, q store.Queryer) error {
	return readTaskRows(ctx, q, w.Issue, `
		select s.repo, s.head_sha, coalesce(v.serial, 0), s.pull_requests,
		       coalesce(s.verification_serial <= v.verification_serial and v.basis_owed is null and v.parent_verification_owed is null, false),
		       ids.id, coalesce(c.state, 'unknown'), coalesce(c.reason, ''), coalesce(c.ci_case, ''), coalesce(c.event_seq, 0),
		       c.ci_result_id, c.ci_log_url, c.ci_job_name
		from check_state_sets s left join check_state_serials v using (issue_key)
		left join lateral unnest(s.checks) ids(id) on true
		left join check_states c on c.issue_key = s.issue_key and c.repo = s.repo and c.head_sha = s.head_sha and c.check_block_id = ids.id
		where s.issue_key = $1 order by s.repo, s.head_sha, ids.id`, func(row pgx.Rows) error {
		var repo, head string
		var serial int64
		var current bool
		var pullRequests []int
		var id *string
		var check TaskCheck
		var ci taskCIObservation
		if err := row.Scan(&repo, &head, &serial, &pullRequests, &current, &id, &check.State, &check.Reason,
			&check.CI, &check.Cursor, &ci.resultID, &ci.logURL, &ci.jobName); err != nil {
			return err
		}
		if len(w.Checks) == 0 || w.Checks[len(w.Checks)-1].Repository != repo || w.Checks[len(w.Checks)-1].Head != head {
			w.Checks = append(w.Checks, TaskCheckSet{Repository: repo, Head: head, Serial: serial,
				Current: current, Checks: []TaskCheck{}})
			if w.checkState == nil {
				w.checkState = make(map[taskCheckHead]taskCheckState)
			}
			w.checkState[taskCheckHead{repo, head}] = taskCheckState{pullRequests: pullRequests}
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

func (w *TaskWorkflow) testingReportDecision(placement *report.Placement, facts report.Facts) (report.TaskDecision, int64) {
	head := w.TestedHead(placement.Repository, placement.PullRequest, facts.Commit)
	return w.testingDecision(placement.Repository, head)
}

func (w *TaskWorkflow) testingDecision(repository, head string) (report.TaskDecision, int64) {
	set := w.checkSet(repository, head)
	if set == nil {
		return report.TaskWaiting, 0
	}
	if !set.Current || set.Serial == 0 {
		return report.TaskWaiting, set.Serial
	}
	waiting := false
	for _, check := range set.Checks {
		if check.CI != "" {
			continue
		}
		if check.State == model.PassStandsNo && check.Reason == model.PassSubjectReasonFail && check.Cursor > 0 {
			return report.TaskFail, set.Serial
		}
		waiting = waiting || check.Cursor == 0 || check.State != model.PassStandsYes
	}
	if waiting {
		return report.TaskWaiting, set.Serial
	}
	return report.TaskPass, set.Serial
}

func (w *TaskWorkflow) PullRequestsForClose() []TaskPull {
	type providerIdentity struct {
		repositoryID  int64
		pullRequestID int64
	}
	merged := make(map[providerIdentity]bool)
	for i := range w.PullRequests {
		pull := &w.PullRequests[i]
		if identity := w.pullIdentity(pull); pull.State == "merged" && identity.repositoryID > 0 && identity.pullRequestID > 0 {
			merged[providerIdentity{identity.repositoryID, identity.pullRequestID}] = true
		}
	}
	return slices.DeleteFunc(slices.Clone(w.PullRequests), func(pull TaskPull) bool {
		identity := w.pullIdentity(&pull)
		return pull.State == "open" && merged[providerIdentity{identity.repositoryID, identity.pullRequestID}]
	})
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

func (w *TaskWorkflow) ReportedPull(attempt *TaskAttempt) *TaskPull {
	pull := ResultPullRequest(attempt)
	if pull == nil {
		return nil
	}
	return w.Pull(pull.Repository, pull.Number)
}

func (w *TaskWorkflow) DeliveryPull(attempt *TaskAttempt) *TaskPull {
	if attempt == nil || attempt.Report == nil {
		return nil
	}
	state := w.byAttempt[attempt.ID]
	repositoryID, pullID := state.pullRepositoryID, state.pullRequestID
	if repositoryID <= 0 || pullID <= 0 {
		pull, _ := w.legacyNamedPull(attempt)
		if pull == nil {
			return nil
		}
		identity := w.pullIdentity(pull)
		repositoryID, pullID = identity.repositoryID, identity.pullRequestID
	} else if !state.identityChecked {
		if _, ambiguous := w.namedDeliveryPull(ResultPullRequest(attempt), true); ambiguous {
			return nil
		}
	}
	var match, delivered *TaskPull
	var firstMergedAt, lastClosedAt *time.Time
	var undatedClosure bool
	var mergedHead, mergeCommit string
	for i := range w.PullRequests {
		pull := &w.PullRequests[i]
		identity := w.pullIdentity(pull)
		if identity.repositoryID != repositoryID || identity.pullRequestID != pullID {
			continue
		}
		switch pull.State {
		case "closed":
			if identity.stateAt == nil {
				undatedClosure = true
			} else if lastClosedAt == nil || identity.stateAt.After(*lastClosedAt) {
				lastClosedAt = identity.stateAt
			}
		case "merged":
			if identity.stateAt != nil && (firstMergedAt == nil || identity.stateAt.Before(*firstMergedAt)) {
				firstMergedAt = identity.stateAt
			}
			if pull.Head != "" {
				if mergedHead != "" && mergedHead != pull.Head {
					return nil
				}
				mergedHead = pull.Head
			}
			if pull.Merge != "" {
				if mergeCommit != "" && mergeCommit != pull.Merge {
					return nil
				}
				mergeCommit = pull.Merge
			}
		}
		merge := w.DeliveryMerge(pull)
		if merge != "" {
			if delivered != nil && w.DeliveryMerge(delivered) != merge {
				return nil
			}
			if delivered == nil {
				delivered = pull
			}
		}
		match = pull
	}
	// A renamed pull can reopen after closing, but a later observation cannot undo a merge.
	if firstMergedAt != nil && lastClosedAt != nil && lastClosedAt.After(*firstMergedAt) {
		return nil
	}
	if delivered != nil {
		// Without both times, a closed observation cannot be placed before the merge.
		if undatedClosure || (lastClosedAt != nil && firstMergedAt == nil) {
			return nil
		}
		return delivered
	}
	return match
}

// AmbiguousLegacyPull returns the reported repository and number when multiple attributed pulls match a legacy receipt.
func (w *TaskWorkflow) AmbiguousLegacyPull(attempt *TaskAttempt) *report.ResultPullRequest {
	_, ambiguous := w.legacyNamedPull(attempt)
	return ambiguous
}

func (w *TaskWorkflow) legacyNamedPull(attempt *TaskAttempt) (*TaskPull, *report.ResultPullRequest) {
	if attempt == nil || attempt.Report == nil || attempt.Report.Commit == "" {
		return nil, nil
	}
	if state := w.byAttempt[attempt.ID]; state.identityChecked || state.pullRepositoryID != 0 || state.pullRequestID != 0 {
		return nil, nil
	}
	reported := ResultPullRequest(attempt)
	match, ambiguous := w.namedDeliveryPull(reported, false)
	if ambiguous {
		return nil, reported
	}
	if match == nil {
		return nil, nil
	}
	if identity := w.pullIdentity(match); identity.repositoryID <= 0 || identity.pullRequestID <= 0 {
		return nil, nil
	}
	return match, nil
}

func (w *TaskWorkflow) namedDeliveryPull(reported *report.ResultPullRequest, allowSameIdentity bool) (*TaskPull, bool) {
	if reported == nil {
		return nil, false
	}
	var match *TaskPull
	for i := range w.PullRequests {
		pull := &w.PullRequests[i]
		if pull.Number != reported.Number || !strings.EqualFold(pull.Repository, reported.Repository) {
			continue
		}
		if match != nil {
			first, other := w.pullIdentity(match), w.pullIdentity(pull)
			if !allowSameIdentity || first.repositoryID <= 0 || first.pullRequestID <= 0 ||
				first.repositoryID != other.repositoryID || first.pullRequestID != other.pullRequestID {
				return nil, true
			}
			continue
		}
		match = pull
	}
	return match, false
}

// ResultPullRequest returns the reported output, or the pull request bound to the launch that
// filed the report.
func ResultPullRequest(attempt *TaskAttempt) *report.ResultPullRequest {
	if attempt.Report == nil {
		return nil
	}
	if output := attempt.Report.PullRequest; output != nil {
		return output
	}
	for _, launch := range attempt.Launches {
		if uint64(launch.Number) == attempt.Report.Launch && launch.Placement != nil && launch.Placement.PullRequest > 0 {
			return &report.ResultPullRequest{Repository: launch.Placement.Repository, Number: launch.Placement.PullRequest}
		}
	}
	return nil
}

func (w *TaskWorkflow) InputsCurrent(a *TaskAttempt) bool {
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
	if selectedAttempt(slot, input) {
		return input.Report != nil && (input.Delivered || input.Decision == report.TaskPass && !w.byTaskKey[slot.Key].failedWhenClosed)
	}
	if slot == nil || slot.ClosedAt != nil || slot.Cancelled || input.Report == nil {
		return false
	}
	fix := w.Attempt(slot.Attempt)
	return fix != nil && fix.Previous == input.ID && fix.FixCheck != "" && fix.Report != nil &&
		fix.Decision == report.TaskPass && input.Report.Commit != "" && input.Report.Commit == fix.Report.Commit
}

func (w *TaskWorkflow) derive() {
	for i := range w.Attempts {
		a := &w.Attempts[i]
		slot := w.Slot(a.TaskKey)
		a.Current = selectedAttempt(slot, a) && slot.ClosedAt == nil
		if pull := w.DeliveryPull(a); pull != nil && w.DeliveryMerge(pull) != "" {
			carried := w.carriedReceipts[taskPullKey(pull)]
			a.Delivered = pull.Head == a.Report.Commit || slices.Contains(carried, a.Report.ID) || w.mergeInclusions[w.mergeInclusionOf(a, pull)]
		}
		if latest := a.LatestLaunch(); latest != nil && latest.Placement != nil &&
			a.Report != nil && PlanTask(a.Definition).Testing() && a.Decision != report.TaskFail {
			decision, _ := w.testingReportDecision(latest.Placement, a.Report.Facts)
			if decision != report.TaskPass {
				a.Decision = decision
			}
		}
	}
	for i := range w.Attempts {
		a := &w.Attempts[i]
		slot := w.Slot(a.TaskKey)
		a.PassStands = selectedAttempt(slot, a) && !w.byTaskKey[slot.Key].failedWhenClosed && a.Report != nil &&
			a.Decision == report.TaskPass && w.InputsCurrent(a)
		if !a.PassStands {
			continue
		}
		for _, edge := range a.Inputs {
			if source := w.Attempt(edge.Attempt); edge.Attests && w.IndependentOf(a, source) {
				a.Independent = append(a.Independent, source.TaskKey)
			}
		}
	}
	for i := range w.Tasks {
		slot := &w.Tasks[i]
		if a := w.Attempt(slot.Attempt); a != nil {
			slot.TeamRun = a.TeamRun
			slot.LaunchReady = w.LaunchAllowed(a)
		}
		if task := w.PlanTask(slot.ID); w.Open && task != nil && slot.ClosedAt == nil && !slot.Cancelled {
			slot.Ready = w.ReadyToTake(slot, *task)
		}
	}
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

func (task PlanTask) Testing() bool { return task.Role == "tester" || task.Type == "testing" }

func (task PlanTask) Checking() bool {
	return task.Testing() || task.Role == "reviewer" || task.Role == RoleAcceptance || task.Type == "reviewing" || len(task.Attests) > 0
}

func (task PlanTask) Joins() bool { return task.Role == "joiner" || task.Type == "joining" }

func (task PlanTask) ProducesWork() bool {
	return task.Role == "implementer" || task.Type == "implementation" || task.Joins()
}

func (w *TaskWorkflow) SeparatelyMerges(task PlanTask) bool {
	if task.Merges != nil {
		return *task.Merges
	}
	if !task.ProducesWork() {
		return false
	}
	return !slices.ContainsFunc(w.Plan.Tasks, func(other PlanTask) bool {
		return other.ProducesWork() && slices.Contains(taskNeeds(other), task.ID)
	})
}

func (w *TaskWorkflow) CurrentInputs(task PlanTask) ([]AttemptInput, bool) {
	inputs := make([]AttemptInput, 0, len(taskNeeds(task))+len(task.Attests))
	add := func(slug string, attests bool) bool {
		p := w.PlanTask(slug)
		if p == nil {
			return false
		}
		slot := w.Slot(p.TaskKey())
		if slot == nil {
			return false
		}
		a := w.Attempt(slot.Attempt)
		if a == nil || !a.PassStands && !a.Delivered {
			return false
		}
		if w.SeparatelyMerges(*p) && !task.Checking() && !task.Joins() && !a.Delivered {
			return false
		}
		if i := slices.IndexFunc(inputs, func(in AttemptInput) bool { return in.Attempt == a.ID }); i >= 0 {
			inputs[i].Attests = inputs[i].Attests || attests
		} else {
			inputs = append(inputs, AttemptInput{Attempt: a.ID, Attests: attests})
		}
		return true
	}
	for _, slug := range taskNeeds(task) {
		if !add(slug, false) {
			return nil, false
		}
	}
	for _, slug := range task.Attests {
		if !add(slug, true) {
			return nil, false
		}
	}
	return inputs, true
}

func (w *TaskWorkflow) ReadyToTake(slot *TaskSlot, task PlanTask) bool {
	inputs, ready := w.CurrentInputs(task)
	if !ready || w.InputsHeld(slot.Key, "", inputs) {
		return false
	}
	a := w.Attempt(slot.Attempt)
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
	if a.Report == nil {
		latest := a.LatestLaunch()
		return (latest == nil || latest.Retired) && !sameAttemptInputs(inputs, a.Inputs)
	}
	return !a.PassStands && !a.Delivered && a.Decision != report.TaskWaiting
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
