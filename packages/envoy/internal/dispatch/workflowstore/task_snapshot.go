package workflowstore

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cicase"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type TaskSlot struct {
<<<<<<< HEAD
	ID                     string                 `json:"id"`
	Key                    string                 `json:"key"`
	Role                   string                 `json:"role"`
	Serves                 *string                `json:"serves" nullable:"true"`
	MergeOccurrence        *string                `json:"merge_occurrence" nullable:"true"`
	ReadinessRevision      int64                  `json:"readiness_revision"`
	Attempt                string                 `json:"attempt,omitempty"`
	TeamRun                string                 `json:"team_run,omitempty"`
	ReleaseID              string                 `json:"release_id,omitempty"`
	ClosedAt               *time.Time             `json:"closed_at,omitempty"`
	CompletedWithoutCommit bool                   `json:"completed_without_commit,omitempty"`
	Cancelled              bool                   `json:"cancelled"`
	CancelReason           *string                `json:"cancel_reason"`
	Ready                  bool                   `json:"ready"`
	LaunchReady            bool                   `json:"launch_ready"`
	Child                  *TaskChild             `json:"child" nullable:"true"`
	Archive                *TaskArchive           `json:"archive,omitempty"`
	DependencyInputs       []TaskDependencyResult `json:"dependency_inputs,omitempty"`
	DelegatedResult        *TaskDependencyResult  `json:"delegated_result,omitempty"`
	resultAttempt          string
	failedWhileClosed      bool
	fixesDefect            string
}

type TaskChild struct {
	Issue  string `json:"issue"`
	Status string `json:"status"`
	Open   bool   `json:"open"`
||||||| merged common ancestors
	ID                string       `json:"id"`
	Key               string       `json:"key"`
	ReadinessRevision int64        `json:"readiness_revision"`
	Attempt           string       `json:"attempt,omitempty"`
	TeamRun           string       `json:"team_run,omitempty"`
	ReleaseID         string       `json:"release_id,omitempty"`
	ClosedAt          *time.Time   `json:"closed_at,omitempty"`
	Cancelled         bool         `json:"cancelled"`
	CancelReason      *string      `json:"cancel_reason"`
	Ready             bool         `json:"ready"`
	Archive           *TaskArchive `json:"archive,omitempty"`
	fixesDefect       string
=======
	ID                string       `json:"id"`
	Key               string       `json:"key"`
	ReadinessRevision int64        `json:"readiness_revision"`
	Attempt           string       `json:"attempt,omitempty"`
	TeamRun           string       `json:"team_run,omitempty"`
	ReleaseID         string       `json:"release_id,omitempty"`
	ClosedAt          *time.Time   `json:"closed_at,omitempty"`
	Cancelled         bool         `json:"cancelled"`
	CancelReason      *string      `json:"cancel_reason"`
	Ready             bool         `json:"ready"`
	LaunchReady       bool         `json:"launch_ready"`
	Role              string       `json:"role"`
	Serves            *string      `json:"serves"`
	MergeOccurrence   *string      `json:"merge_occurrence"`
	Child             *TaskChild   `json:"child"`
	Archive           *TaskArchive `json:"archive,omitempty"`
	failedWhileClosed bool
	fixesDefect       string
>>>>>>> d4c493a1
}

type TaskChild struct {
	Issue  string `json:"issue"`
	Status string `json:"status"`
	Open   bool   `json:"open"`
}

func (slot TaskSlot) FixesDefect() string { return slot.fixesDefect }

type TaskArchive struct {
	Task       string `json:"task" required:"true"`
	Repository string `json:"repository" required:"true"`
	Tag        string `json:"tag" required:"true"`
	Commit     string `json:"commit" required:"true"`
}

type AttemptInput struct {
	Attempt string `json:"attempt"`
	Attests bool   `json:"attests"`
}

type AttemptLaunch struct {
<<<<<<< HEAD
	Number            int64             `json:"number"`
	Session           string            `json:"session,omitempty"`
	Retired           bool              `json:"retired"`
	Agent             string            `json:"agent_key,omitempty"`
	Placement         *report.Placement `json:"placement,omitempty"`
	EndResult         string            `json:"result,omitempty" enum:"checkout_mismatch"`
	ReadinessRevision int64             `json:"readiness_revision,omitempty"`
	ExecutionModel    *string           `json:"execution_model" required:"true"`
	EndedAt           *time.Time        `json:"ended_at" required:"true"`
	RoleType          string            `json:"role_type,omitempty"`
	ReviewBase        string            `json:"-"`
||||||| merged common ancestors
	Number    int64             `json:"number"`
	Session   string            `json:"session,omitempty"`
	Retired   bool              `json:"retired"`
	Agent     string            `json:"agent_key,omitempty"`
	Placement *report.Placement `json:"placement,omitempty"`
=======
	Number         int64             `json:"number"`
	Session        string            `json:"session,omitempty"`
	Retired        bool              `json:"retired"`
	Agent          string            `json:"agent_key,omitempty"`
	Placement      *report.Placement `json:"placement,omitempty"`
	ExecutionModel *string           `json:"execution_model" required:"true"`
	EndedAt        *time.Time        `json:"ended_at" required:"true"`
>>>>>>> d4c493a1
}

type TaskAttempt struct {
<<<<<<< HEAD
	ID                    string                 `json:"id"`
	Task                  string                 `json:"task"`
	TaskKey               string                 `json:"task_key"`
	TeamRun               string                 `json:"team_run,omitempty"`
	TeamProject           string                 `json:"team_project,omitempty"`
	TeamIssue             string                 `json:"team_issue,omitempty"`
	Authority             TaskAuthority          `json:"-"`
	PlanID                string                 `json:"plan_id,omitempty"`
	PlanVersion           int                    `json:"plan_version,omitempty"`
	Definition            PlanTask               `json:"definition"`
	RoleType              string                 `json:"role_type,omitempty"`
	Previous              string                 `json:"previous_attempt,omitempty"`
	StartedAt             *time.Time             `json:"started_at,omitempty"`
	FixCheck              string                 `json:"fix_check,omitempty"`
	Inputs                []AttemptInput         `json:"inputs" nullable:"false"`
	Launches              []AttemptLaunch        `json:"launches" nullable:"false"`
	PreparedPlacement     *report.Placement      `json:"prepared_placement,omitempty"`
	LegacyReviewID        int64                  `json:"legacy_review_id,omitempty"`
	Report                *report.Receipt        `json:"report,omitempty"`
	Decision              string                 `json:"decision,omitempty"`
	CheckSerial           int64                  `json:"check_serial,omitempty"`
	Current               bool                   `json:"current"`
	PassStands            bool                   `json:"pass_stands"`
	Delivered             bool                   `json:"delivered"`
	Independent           []string               `json:"independent_for" nullable:"false"`
	Findings              []string               `json:"findings" nullable:"false"`
	ReviewChecks          []ReviewCheckReadiness `json:"review_checks,omitempty"`
	Step                  *model.StepRecord      `json:"step,omitempty"`
	storedDecision        string
	protectedTestEvidence *protectedTestEvidence
	failureRound          string
	launchRoleTypes       map[int64]string
}

func (a *TaskAttempt) LatestLaunch() *AttemptLaunch {
	if len(a.Launches) == 0 {
		return nil
	}
	return &a.Launches[len(a.Launches)-1]
}

type TaskFailureRound struct {
	ID       string   `json:"id"`
	Inputs   []string `json:"inputs" nullable:"false"`
	Members  []string `json:"members" nullable:"false"`
	Failed   []string `json:"failed" nullable:"false"`
	Reports  []string `json:"reports" nullable:"false"`
	Released []string `json:"released" nullable:"false"`
}

type TaskCheck struct {
	ID        string `json:"id"`
	State     string `json:"state"`
	Reason    string `json:"reason"`
	CI        string `json:"ci_case,omitempty"`
	Cursor    int64  `json:"event_cursor"`
	ciResult  *string
	ciLogURL  *string
	ciJobName *string
}

type TaskCheckSet struct {
	Repository   string      `json:"repository"`
	Head         string      `json:"head"`
	Serial       int64       `json:"serial"`
	Current      bool        `json:"current"`
	Checks       []TaskCheck `json:"checks" nullable:"false"`
	pullRequests []int
}

type TaskPull struct {
	Repository      string                  `json:"repository"`
	Number          int                     `json:"number"`
	Head            string                  `json:"head"`
	Merge           string                  `json:"merge,omitempty"`
	State           string                  `json:"state"`
	Base            string                  `json:"base"`
	Protected       bool                    `json:"protected"`
	HeadRepository  string                  `json:"head_repository,omitempty"`
	OriginalAuthor  string                  `json:"original_author,omitempty"`
	OriginalBranch  string                  `json:"original_branch,omitempty"`
	GitHubReadiness *report.GitHubReadiness `json:"github_readiness,omitempty"`
	carriedReceipts []string
	joinedReceipts  []string
	landedReceipts  []string
}

type TaskDefect struct {
	Attempt string `json:"attempt"`
	Receipt string `json:"receipt"`
}

type TaskCIFailure struct {
	Source     string  `json:"source"`
	Fix        string  `json:"fix"`
	Round      string  `json:"round"`
	Repository string  `json:"repository"`
	Head       string  `json:"head"`
	Check      string  `json:"check"`
	Serial     int64   `json:"serial"`
	LogURL     *string `json:"log_url"`
	JobName    *string `json:"job_name"`
}

type TaskWorkflow struct {
	Issue                  string             `json:"issue"`
	Project                string             `json:"project"`
	Revision               int64              `json:"revision"`
	Repository             *string            `json:"repository,omitempty"`
	Open                   bool               `json:"open"`
	Status                 string             `json:"-"`
	PlanCustody            *TaskSlot          `json:"plan_task"`
	Tasks                  []TaskSlot         `json:"tasks" nullable:"false"`
	Attempts               []TaskAttempt      `json:"attempts" nullable:"false"`
	FailureRounds          []TaskFailureRound `json:"failure_rounds" nullable:"false"`
	Checks                 []TaskCheckSet     `json:"checks" nullable:"false"`
	PullRequests           []TaskPull         `json:"pull_requests" nullable:"false"`
	positionalSteps        []StepRead
	Defects                []TaskDefect                  `json:"defects" nullable:"false"`
	CIFailures             []TaskCIFailure               `json:"ci_failures" nullable:"false"`
	Plan                   *Plan                         `json:"-"`
	OpeningGitHubReference *model.OpeningGitHubReference `json:"opening_github_reference,omitempty"`
	byAttempt              map[string]int
	byTaskKey              map[string]int
	bySlug                 map[string]int
	dependencies           map[string]resolvedTaskDependencies
	blockedBy              []string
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
	w := &TaskWorkflow{Issue: issue, Tasks: []TaskSlot{}, Attempts: []TaskAttempt{}, FailureRounds: []TaskFailureRound{},
		Checks: []TaskCheckSet{}, PullRequests: []TaskPull{}, Defects: []TaskDefect{}, CIFailures: []TaskCIFailure{},
		byAttempt: map[string]int{}, byTaskKey: map[string]int{}, bySlug: map[string]int{}}
	if err := q.QueryRow(ctx, `
		select i.project_key, i.closed_at is null, i.last_seq, i.status,
		       array(select l.target_key from issue_links l where l.issue_key = i.key and l.kind = 'blocked_by' order by l.target_key)
		from issues i where i.key = $1`, issue).Scan(&w.Project, &w.Open, &w.Revision, &w.Status, &w.blockedBy); err != nil {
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
			w.addAttempt(TaskAttempt{ID: step.ID, Task: step.Task, Definition: PlanTask{ID: step.Task, Role: step.Role, Type: step.Type},
				StartedAt: step.StartedAt, Step: &record})
		}
	}
	if err := w.readEvidence(ctx, q); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *TaskWorkflow) addAttempt(a TaskAttempt) {
	a.Inputs, a.Launches, a.Independent = []AttemptInput{}, []AttemptLaunch{}, []string{}
	if a.Findings == nil {
		a.Findings = []string{}
	}
	w.byAttempt[a.ID] = len(w.Attempts)
	w.Attempts = append(w.Attempts, a)
}

func (w *TaskWorkflow) Attempt(id string) *TaskAttempt {
	if i, ok := w.byAttempt[id]; ok {
		return &w.Attempts[i]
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
	return w.Attempt(slot.resultAttempt)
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

func (w *TaskWorkflow) Slot(key string) *TaskSlot {
	if key == PlanningTaskKey {
		return w.PlanCustody
	}
	if i, ok := w.byTaskKey[key]; ok {
		return &w.Tasks[i]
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
||||||| merged common ancestors
	ID             string            `json:"id"`
	Task           string            `json:"task"`
	TaskKey        string            `json:"task_key"`
	TeamRun        string            `json:"team_run,omitempty"`
	TeamProject    string            `json:"team_project,omitempty"`
	PlanID         string            `json:"plan_id,omitempty"`
	PlanVersion    int               `json:"plan_version,omitempty"`
	Definition     PlanTask          `json:"definition"`
	Previous       string            `json:"previous_attempt,omitempty"`
	StartedAt      *time.Time        `json:"started_at,omitempty"`
	FixCheck       string            `json:"fix_check,omitempty"`
	Inputs         []AttemptInput    `json:"inputs" nullable:"false"`
	Launches       []AttemptLaunch   `json:"launches" nullable:"false"`
	Report         *report.Receipt   `json:"report,omitempty"`
	Decision       string            `json:"decision,omitempty"`
	CheckSerial    int64             `json:"check_serial,omitempty"`
	Current        bool              `json:"current"`
	PassStands     bool              `json:"pass_stands"`
	Delivered      bool              `json:"delivered"`
	Independent    []string          `json:"independent_for" nullable:"false"`
	Findings       []string          `json:"findings" nullable:"false"`
	Step           *model.StepRecord `json:"step,omitempty"`
	storedDecision string
}

func (a *TaskAttempt) LatestLaunch() *AttemptLaunch {
	if len(a.Launches) == 0 {
		return nil
	}
	return &a.Launches[len(a.Launches)-1]
}

type TaskFailureRound struct {
	ID       string   `json:"id"`
	Inputs   []string `json:"inputs" nullable:"false"`
	Members  []string `json:"members" nullable:"false"`
	Failed   []string `json:"failed" nullable:"false"`
	Reports  []string `json:"reports" nullable:"false"`
	Released []string `json:"released" nullable:"false"`
}

type TaskCheck struct {
	ID     string `json:"id"`
	State  string `json:"state"`
	Reason string `json:"reason"`
	CI     string `json:"ci_case,omitempty"`
	Cursor int64  `json:"event_cursor"`
}

type TaskCheckSet struct {
	Repository   string      `json:"repository"`
	Head         string      `json:"head"`
	Serial       int64       `json:"serial"`
	Current      bool        `json:"current"`
	Checks       []TaskCheck `json:"checks" nullable:"false"`
	pullRequests []int
}

type TaskPull struct {
	Repository string `json:"repository"`
	Number     int    `json:"number"`
	Head       string `json:"head"`
	Merge      string `json:"merge,omitempty"`
	State      string `json:"state"`
	Base       string `json:"base"`
	Protected  bool   `json:"protected"`
}

type TaskDefect struct {
	Attempt string `json:"attempt"`
	Receipt string `json:"receipt"`
}

type TaskCIFailure struct {
	Source     string `json:"source"`
	Fix        string `json:"fix"`
	Round      string `json:"round"`
	Repository string `json:"repository"`
	Head       string `json:"head"`
	Check      string `json:"check"`
	Serial     int64  `json:"serial"`
}

type TaskWorkflow struct {
	Issue         string             `json:"issue"`
	Project       string             `json:"project"`
	Revision      int64              `json:"revision"`
	Repository    *string            `json:"repository,omitempty"`
	Open          bool               `json:"open"`
	Tasks         []TaskSlot         `json:"tasks" nullable:"false"`
	Attempts      []TaskAttempt      `json:"attempts" nullable:"false"`
	FailureRounds []TaskFailureRound `json:"failure_rounds" nullable:"false"`
	Checks        []TaskCheckSet     `json:"checks" nullable:"false"`
	PullRequests  []TaskPull         `json:"pull_requests" nullable:"false"`
	Defects       []TaskDefect       `json:"defects" nullable:"false"`
	CIFailures    []TaskCIFailure    `json:"ci_failures" nullable:"false"`
	Plan          *Plan              `json:"-"`
	byAttempt     map[string]int
	byTaskKey     map[string]int
	bySlug        map[string]int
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

func ReadTaskWorkflow(ctx context.Context, q store.Queryer, issue string) (*TaskWorkflow, error) {
	w := &TaskWorkflow{Issue: issue, Tasks: []TaskSlot{}, Attempts: []TaskAttempt{}, FailureRounds: []TaskFailureRound{},
		Checks: []TaskCheckSet{}, PullRequests: []TaskPull{}, Defects: []TaskDefect{}, CIFailures: []TaskCIFailure{},
		byAttempt: map[string]int{}, byTaskKey: map[string]int{}, bySlug: map[string]int{}}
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
			w.addAttempt(TaskAttempt{ID: step.ID, Task: step.Task, Definition: PlanTask{ID: step.Task, Role: step.Role, Type: step.Type},
				StartedAt: step.StartedAt, Step: &record})
		}
	}
	if err := w.readEvidence(ctx, q); err != nil {
		return nil, err
	}
	if w.Plan.TaskForm() {
		w.derive()
	}
	return w, nil
}

func (w *TaskWorkflow) addAttempt(a TaskAttempt) {
	a.Inputs, a.Launches, a.Independent = []AttemptInput{}, []AttemptLaunch{}, []string{}
	if a.Findings == nil {
		a.Findings = []string{}
	}
	w.byAttempt[a.ID] = len(w.Attempts)
	w.Attempts = append(w.Attempts, a)
}

func (w *TaskWorkflow) Attempt(id string) *TaskAttempt {
	if i, ok := w.byAttempt[id]; ok {
		return &w.Attempts[i]
	}
	return nil
}

func (w *TaskWorkflow) TaskResultAttempt(slot *TaskSlot) *TaskAttempt {
	if slot == nil {
		return nil
	}
	return w.Attempt(slot.Attempt)
}

func (w *TaskWorkflow) Slot(key string) *TaskSlot {
	if i, ok := w.byTaskKey[key]; ok {
		return &w.Tasks[i]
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
		select task_id, task_key, readiness_revision, coalesce(attempt::text, ''), coalesce(release_id::text, ''), closed_at, cancelled,
			cancel_reason, coalesce(fixes_defect::text, ''), archive
		from workflow_task_slots where issue_key = $1 order by task_id, task_key`, func(row pgx.Rows) error {
		var slot TaskSlot
		if err := row.Scan(&slot.ID, &slot.Key, &slot.ReadinessRevision, &slot.Attempt, &slot.ReleaseID, &slot.ClosedAt, &slot.Cancelled,
			&slot.CancelReason, &slot.fixesDefect, &slot.Archive); err != nil {
			return err
		}
		w.byTaskKey[slot.Key] = len(w.Tasks)
		w.Tasks = append(w.Tasks, slot)
		return nil
	}); err != nil {
		return err
	}
	if err := readTaskRows(ctx, q, issue, `
		select a.id::text, a.task_id, a.task_key, a.team_run::text, a.team_project, a.plan_id, a.plan_version, a.task,
		       coalesce(a.previous_attempt::text, ''), a.started_at, coalesce(a.fix_check, ''),
		       coalesce(round.reports::text[], '{}') || array(
		          select r.id::text from workflow_run_reports r
		          where r.issue_key = a.issue_key and r.run_id = a.previous_attempt and r.state = 'historical'
		          order by r.seq
		       )
		from workflow_task_attempts a left join workflow_task_failure_rounds round
		  on round.issue_key = a.issue_key and round.id = a.failure_round
		where a.issue_key = $1 order by a.started_at, a.id`, func(row pgx.Rows) error {
		var a TaskAttempt
		if err := row.Scan(&a.ID, &a.Task, &a.TaskKey, &a.TeamRun, &a.TeamProject, &a.PlanID, &a.PlanVersion, &a.Definition, &a.Previous, &a.StartedAt, &a.FixCheck, &a.Findings); err != nil {
			return err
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
		select f.source::text, f.fix::text, f.round::text, f.repo, f.head, f.check_id, f.serial
		from workflow_task_ci_failures f where f.issue_key = $1 order by f.serial, f.check_id`, func(row pgx.Rows) error {
		var failure TaskCIFailure
		if err := row.Scan(&failure.Source, &failure.Fix, &failure.Round, &failure.Repository, &failure.Head, &failure.Check, &failure.Serial); err != nil {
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
		select run_id::text, launch, session, retired, agent_key, placement
		from workflow_run_launches where issue_key = $1 order by run_id, launch`, func(row pgx.Rows) error {
		var id string
		var launch AttemptLaunch
		if err := row.Scan(&id, &launch.Number, &launch.Session, &launch.Retired, &launch.Agent, &launch.Placement); err != nil {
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
		       coalesce(h.body, ''), r.return_to, r.failed_tasks, r.result_pull_request, coalesce(h.id::text, ''),
		       coalesce(h.version, 0), r.state, r.reason, coalesce(r.check_serial, 0), coalesce(r.task_decision, '')
		from workflow_run_reports r join workflow_run_launches l using (issue_key, run_id, launch)
		left join handoffs h on h.id = r.handoff_id
		where r.issue_key = $1 and r.state in ('accepted', 'applied') order by r.seq`, func(row pgx.Rows) error {
		r := report.Receipt{Issue: issue}
		var launch, serial int64
		var decision string
		if err := row.Scan(&r.ID, &r.Run, &launch, &r.Session, &r.Summary, &r.Verdict, &r.Commit, &r.Body, &r.ReturnTo,
			&r.FailedTasks, &r.PullRequest, &r.HandoffID, &r.HandoffVersion, &r.Status, &r.Reason, &serial, &decision); err != nil {
			return err
		}
		r.Launch = uint64(launch)
		if a := w.Attempt(r.Run); a != nil {
			a.Report, a.Decision, a.CheckSerial = &r, decision, serial
			a.storedDecision = decision
		}
		return nil
	}); err != nil {
		return err
	}
	if err := w.readChecks(ctx, q); err != nil {
		return err
	}
	return readTaskRows(ctx, q, issue, `
		select p.repo, p.number, p.head_sha, coalesce(p.merge_commit_sha, ''), p.state, p.base_ref,
		       coalesce(r.default_branch = p.base_ref, false) and p.state = 'merged' and p.merge_commit_sha <> ''
		from pull_request_heads p left join merge_window_repositories r on r.repo = lower(p.repo)
		where p.issue_key = $1 and p.attribution_complete order by p.repo, p.number`, func(row pgx.Rows) error {
		var p TaskPull
		if err := row.Scan(&p.Repository, &p.Number, &p.Head, &p.Merge, &p.State, &p.Base, &p.Protected); err != nil {
			return err
		}
		w.PullRequests = append(w.PullRequests, p)
		return nil
	})
}

func (w *TaskWorkflow) readChecks(ctx context.Context, q store.Queryer) error {
	return readTaskRows(ctx, q, w.Issue, `
		select s.repo, s.head_sha, coalesce(v.serial, 0), s.pull_requests,
		       coalesce(s.verification_serial <= v.verification_serial and v.basis_owed is null and v.parent_verification_owed is null, false),
		       ids.id, coalesce(c.state, 'unknown'), coalesce(c.reason, ''), coalesce(c.ci_case, ''), coalesce(c.event_seq, 0)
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
		if err := row.Scan(&repo, &head, &serial, &pullRequests, &current, &id, &check.State, &check.Reason, &check.CI, &check.Cursor); err != nil {
			return err
		}
		if len(w.Checks) == 0 || w.Checks[len(w.Checks)-1].Repository != repo || w.Checks[len(w.Checks)-1].Head != head {
			w.Checks = append(w.Checks, TaskCheckSet{Repository: repo, Head: head, Serial: serial,
				Current: current, Checks: []TaskCheck{}, pullRequests: pullRequests})
		}
		if id != nil {
			check.ID = *id
			set := &w.Checks[len(w.Checks)-1]
			set.Checks = append(set.Checks, check)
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

func (w *TaskWorkflow) TestingDecision(repository, head string) (string, int64) {
	set := w.checkSet(repository, head)
	if set == nil {
		return "waiting", 0
	}
	if !set.Current || set.Serial == 0 {
		return "waiting", set.Serial
	}
	waiting := false
	for _, check := range set.Checks {
		if check.CI != "" {
			continue
		}
		if check.State == model.PassStandsNo && check.Reason == model.PassSubjectReasonFail && check.Cursor > 0 {
			return "fail", set.Serial
		}
		waiting = waiting || check.Cursor == 0 || check.State != model.PassStandsYes
	}
	if waiting {
		return "waiting", set.Serial
	}
	return "pass", set.Serial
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
	pull := attempt.ResultPullRequest()
	if pull == nil {
		return nil
	}
	return w.Pull(pull.Repository, pull.Number)
}

func (attempt *TaskAttempt) ResultPullRequest() *report.ResultPullRequest {
	if attempt.Report == nil {
		return nil
	}
	if output := attempt.Report.PullRequest; output != nil {
		return output
	}
	if launch := attempt.LatestLaunch(); launch != nil && launch.Placement != nil && launch.Placement.PullRequest > 0 {
		return &report.ResultPullRequest{Repository: launch.Placement.Repository, Number: launch.Placement.PullRequest}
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

func (w *TaskWorkflow) inputStillStands(input *TaskAttempt) bool {
	if input.Current {
		return true
	}
	slot := w.Slot(input.TaskKey)
	if slot == nil || slot.ClosedAt != nil || slot.Cancelled || input.Report == nil {
		return false
	}
	fix := w.Attempt(slot.Attempt)
	return fix != nil && fix.Previous == input.ID && fix.FixCheck != "" && fix.Report != nil &&
		fix.Decision == "pass" && input.Report.Commit != "" && input.Report.Commit == fix.Report.Commit
}

func (w *TaskWorkflow) derive() {
	for i := range w.Attempts {
		a := &w.Attempts[i]
		slot := w.Slot(a.TaskKey)
		a.Current = slot != nil && slot.Attempt == a.ID && slot.ClosedAt == nil && !slot.Cancelled
		pull := w.ReportedPull(a)
		a.Delivered = pull != nil && pull.Protected && pull.Head == a.Report.Commit
		if latest := a.LatestLaunch(); latest != nil && latest.Placement != nil {
			if a.Report != nil && a.Definition.Testing() && a.Decision != "fail" {
				placement := latest.Placement
				head := w.TestedHead(placement.Repository, placement.PullRequest, a.Report.Commit)
				decision, _ := w.TestingDecision(placement.Repository, head)
				if decision != "pass" {
					a.Decision = decision
				}
			}
		}
	}
	for i := range w.Attempts {
		a := &w.Attempts[i]
		a.PassStands = a.Current && a.Report != nil && a.Decision == "pass" && w.InputsCurrent(a)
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
	for i := range w.Attempts {
		a := &w.Attempts[i]
		if a.TaskKey == contribution.TaskKey && a.Definition.ProducesWork() && a.Report != nil {
			if source := a.LatestLaunch(); source == nil || source.Agent == "" || source.Agent == launch.Agent || source.Session == launch.Session {
				return false
			}
		}
	}
	return true
}

func (task PlanTask) Testing() bool { return task.Role == "tester" || task.Type == "testing" }

func (task PlanTask) Checking() bool {
	return task.Testing() || task.Role == "reviewer" || task.Role == "acceptance" || task.Type == "reviewing" || len(task.Attests) > 0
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
		return true
	}
	if a.Report == nil {
		latest := a.LatestLaunch()
		return (latest == nil || latest.Retired) && !sameAttemptInputs(inputs, a.Inputs)
	}
	return !a.PassStands && !a.Delivered && a.Decision != "waiting"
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
||||||||| cd97440ff9a
=========
package workflowstore

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type TaskSlot struct {
	ID                string       `json:"id"`
	Key               string       `json:"key"`
	ReadinessRevision int64        `json:"readiness_revision"`
	Attempt           string       `json:"attempt,omitempty"`
	TeamRun           string       `json:"team_run,omitempty"`
	ReleaseID         string       `json:"release_id,omitempty"`
	ClosedAt          *time.Time   `json:"closed_at,omitempty"`
	Cancelled         bool         `json:"cancelled"`
	Ready             bool         `json:"ready"`
	LaunchReady       bool         `json:"launch_ready"`
	Role              string       `json:"role"`
	Serves            *string      `json:"serves"`
	MergeOccurrence   *string      `json:"merge_occurrence"`
	Child             *TaskChild   `json:"child"`
	Archive           *TaskArchive `json:"archive,omitempty"`
	failedWhileClosed bool
}

type TaskChild struct {
	Issue  string `json:"issue"`
	Status string `json:"status"`
	Open   bool   `json:"open"`
}

type TaskArchive struct {
	Task       string `json:"task" required:"true"`
	Repository string `json:"repository" required:"true"`
	Tag        string `json:"tag" required:"true"`
	Commit     string `json:"commit" required:"true"`
}

type AttemptInput struct {
	Attempt string `json:"attempt"`
	Attests bool   `json:"attests"`
}

type AttemptLaunch struct {
	Number         int64             `json:"number"`
	Session        string            `json:"session,omitempty"`
	Retired        bool              `json:"retired"`
	Agent          string            `json:"agent_key,omitempty"`
	Placement      *report.Placement `json:"placement,omitempty"`
	ExecutionModel *string           `json:"execution_model" required:"true"`
	EndedAt        *time.Time        `json:"ended_at" required:"true"`
}

type TaskAttempt struct {
	ID             string            `json:"id"`
	Task           string            `json:"task"`
	TaskKey        string            `json:"task_key"`
	TeamRun        string            `json:"team_run,omitempty"`
	TeamProject    string            `json:"team_project,omitempty"`
	PlanID         string            `json:"plan_id,omitempty"`
	PlanVersion    int               `json:"plan_version,omitempty"`
	Definition     PlanTask          `json:"definition"`
	Previous       string            `json:"previous_attempt,omitempty"`
	StartedAt      *time.Time        `json:"started_at,omitempty"`
	FixCheck       string            `json:"fix_check,omitempty"`
	Inputs         []AttemptInput    `json:"inputs" nullable:"false"`
	Launches       []AttemptLaunch   `json:"launches" nullable:"false"`
	Report         *report.Receipt   `json:"report,omitempty"`
	Decision       string            `json:"decision,omitempty"`
	CheckSerial    int64             `json:"check_serial,omitempty"`
	Current        bool              `json:"current"`
	PassStands     bool              `json:"pass_stands"`
	Delivered      bool              `json:"delivered"`
	Independent    []string          `json:"independent_for" nullable:"false"`
	Findings       []string          `json:"findings" nullable:"false"`
	Step           *model.StepRecord `json:"step,omitempty"`
	storedDecision string
	failureRound   string
}

func (a *TaskAttempt) LatestLaunch() *AttemptLaunch {
	if len(a.Launches) == 0 {
		return nil
	}
	return &a.Launches[len(a.Launches)-1]
}

type TaskFailureRound struct {
	ID       string   `json:"id"`
	Inputs   []string `json:"inputs" nullable:"false"`
	Members  []string `json:"members" nullable:"false"`
	Failed   []string `json:"failed" nullable:"false"`
	Reports  []string `json:"reports" nullable:"false"`
	Released []string `json:"released" nullable:"false"`
}

type TaskCheck struct {
	ID        string `json:"id"`
	State     string `json:"state"`
	Reason    string `json:"reason"`
	CI        string `json:"ci_case,omitempty"`
	Cursor    int64  `json:"event_cursor"`
	ciResult  *string
	ciLogURL  *string
	ciJobName *string
}

type TaskCheckSet struct {
	Repository   string      `json:"repository"`
	Head         string      `json:"head"`
	Serial       int64       `json:"serial"`
	Current      bool        `json:"current"`
	Checks       []TaskCheck `json:"checks" nullable:"false"`
	pullRequests []int
}

type TaskPull struct {
	Repository      string `json:"repository"`
	Number          int    `json:"number"`
	Head            string `json:"head"`
	Merge           string `json:"merge,omitempty"`
	State           string `json:"state"`
	Base            string `json:"base"`
	Protected       bool   `json:"protected"`
	carriedReceipts []string
}

type TaskDefect struct {
	Attempt string `json:"attempt"`
	Receipt string `json:"receipt"`
}

type TaskCIFailure struct {
	Source     string  `json:"source"`
	Fix        string  `json:"fix"`
	Round      string  `json:"round"`
	Repository string  `json:"repository"`
	Head       string  `json:"head"`
	Check      string  `json:"check"`
	Serial     int64   `json:"serial"`
	LogURL     *string `json:"log_url"`
	JobName    *string `json:"job_name"`
}

type TaskWorkflow struct {
	Issue         string             `json:"issue"`
	Project       string             `json:"project"`
	Revision      int64              `json:"revision"`
	Repository    *string            `json:"repository,omitempty"`
	Open          bool               `json:"open"`
	Tasks         []TaskSlot         `json:"tasks" nullable:"false"`
	Attempts      []TaskAttempt      `json:"attempts" nullable:"false"`
	FailureRounds []TaskFailureRound `json:"failure_rounds" nullable:"false"`
	Checks        []TaskCheckSet     `json:"checks" nullable:"false"`
	PullRequests  []TaskPull         `json:"pull_requests" nullable:"false"`
	Defects       []TaskDefect       `json:"defects" nullable:"false"`
	CIFailures    []TaskCIFailure    `json:"ci_failures" nullable:"false"`
	Plan          *Plan              `json:"-"`
	byAttempt     map[string]int
	byTaskKey     map[string]int
	bySlug        map[string]int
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

func ReadTaskWorkflow(ctx context.Context, q store.Queryer, issue string) (*TaskWorkflow, error) {
	w := &TaskWorkflow{Issue: issue, Tasks: []TaskSlot{}, Attempts: []TaskAttempt{}, FailureRounds: []TaskFailureRound{},
		Checks: []TaskCheckSet{}, PullRequests: []TaskPull{}, Defects: []TaskDefect{}, CIFailures: []TaskCIFailure{},
		byAttempt: map[string]int{}, byTaskKey: map[string]int{}, bySlug: map[string]int{}}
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
			w.addAttempt(TaskAttempt{ID: step.ID, Task: step.Task, Definition: PlanTask{ID: step.Task, Role: step.Role, Type: step.Type},
				StartedAt: step.StartedAt, Step: &record})
		}
	}
	if err := w.readEvidence(ctx, q); err != nil {
		return nil, err
	}
	if w.Plan.TaskForm() {
		w.derive()
	}
	return w, nil
}

func (w *TaskWorkflow) addAttempt(a TaskAttempt) {
	a.Inputs, a.Launches, a.Independent = []AttemptInput{}, []AttemptLaunch{}, []string{}
	if a.Findings == nil {
		a.Findings = []string{}
	}
	w.byAttempt[a.ID] = len(w.Attempts)
	w.Attempts = append(w.Attempts, a)
}

func (w *TaskWorkflow) Attempt(id string) *TaskAttempt {
	if i, ok := w.byAttempt[id]; ok {
		return &w.Attempts[i]
	}
	return nil
}

func (w *TaskWorkflow) Slot(key string) *TaskSlot {
	if i, ok := w.byTaskKey[key]; ok {
		return &w.Tasks[i]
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
		select s.task_id, s.task_key, s.readiness_revision, coalesce(s.attempt::text, ''), coalesce(s.release_id::text, ''), s.closed_at, s.cancelled, s.archive,
		       case when s.closed_at is not null and not s.cancelled then exists (
=======
	ID             string            `json:"id"`
	Task           string            `json:"task"`
	TaskKey        string            `json:"task_key"`
	TeamRun        string            `json:"team_run,omitempty"`
	TeamProject    string            `json:"team_project,omitempty"`
	PlanID         string            `json:"plan_id,omitempty"`
	PlanVersion    int               `json:"plan_version,omitempty"`
	Definition     PlanTask          `json:"definition"`
	Previous       string            `json:"previous_attempt,omitempty"`
	StartedAt      *time.Time        `json:"started_at,omitempty"`
	FixCheck       string            `json:"fix_check,omitempty"`
	Inputs         []AttemptInput    `json:"inputs" nullable:"false"`
	Launches       []AttemptLaunch   `json:"launches" nullable:"false"`
	Report         *report.Receipt   `json:"report,omitempty"`
	Decision       string            `json:"decision,omitempty"`
	CheckSerial    int64             `json:"check_serial,omitempty"`
	Current        bool              `json:"current"`
	PassStands     bool              `json:"pass_stands"`
	Delivered      bool              `json:"delivered"`
	Independent    []string          `json:"independent_for" nullable:"false"`
	Findings       []string          `json:"findings" nullable:"false"`
	Step           *model.StepRecord `json:"step,omitempty"`
	storedDecision string
	failureRound   string
}

func (a *TaskAttempt) LatestLaunch() *AttemptLaunch {
	if len(a.Launches) == 0 {
		return nil
	}
	return &a.Launches[len(a.Launches)-1]
}

type TaskFailureRound struct {
	ID       string   `json:"id"`
	Inputs   []string `json:"inputs" nullable:"false"`
	Members  []string `json:"members" nullable:"false"`
	Failed   []string `json:"failed" nullable:"false"`
	Reports  []string `json:"reports" nullable:"false"`
	Released []string `json:"released" nullable:"false"`
}

type TaskCheck struct {
	ID        string `json:"id"`
	State     string `json:"state"`
	Reason    string `json:"reason"`
	CI        string `json:"ci_case,omitempty"`
	Cursor    int64  `json:"event_cursor"`
	ciResult  *string
	ciLogURL  *string
	ciJobName *string
}

type TaskCheckSet struct {
	Repository   string      `json:"repository"`
	Head         string      `json:"head"`
	Serial       int64       `json:"serial"`
	Current      bool        `json:"current"`
	Checks       []TaskCheck `json:"checks" nullable:"false"`
	pullRequests []int
}

type TaskPull struct {
	Repository string `json:"repository"`
	Number     int    `json:"number"`
	Head       string `json:"head"`
	Merge      string `json:"merge,omitempty"`
	State      string `json:"state"`
	Base       string `json:"base"`
	Protected  bool   `json:"protected"`

	carriedReceipts []string
	joinedMerge     string
	pendingJoiner   string
}

func (p TaskPull) DeliveryMerge() string {
	if p.Protected {
		return p.Merge
	}
	return p.joinedMerge
}

func (p TaskPull) PendingJoiner() string {
	return p.pendingJoiner
}

type TaskDefect struct {
	Attempt string `json:"attempt"`
	Receipt string `json:"receipt"`
}

type TaskCIFailure struct {
	Source     string  `json:"source"`
	Fix        string  `json:"fix"`
	Round      string  `json:"round"`
	Repository string  `json:"repository"`
	Head       string  `json:"head"`
	Check      string  `json:"check"`
	Serial     int64   `json:"serial"`
	LogURL     *string `json:"log_url"`
	JobName    *string `json:"job_name"`
}

type TaskWorkflow struct {
	Issue         string             `json:"issue"`
	Project       string             `json:"project"`
	Revision      int64              `json:"revision"`
	Repository    *string            `json:"repository,omitempty"`
	Open          bool               `json:"open"`
	Tasks         []TaskSlot         `json:"tasks" nullable:"false"`
	Attempts      []TaskAttempt      `json:"attempts" nullable:"false"`
	FailureRounds []TaskFailureRound `json:"failure_rounds" nullable:"false"`
	Checks        []TaskCheckSet     `json:"checks" nullable:"false"`
	PullRequests  []TaskPull         `json:"pull_requests" nullable:"false"`
	Defects       []TaskDefect       `json:"defects" nullable:"false"`
	CIFailures    []TaskCIFailure    `json:"ci_failures" nullable:"false"`
	Plan          *Plan              `json:"-"`
	byAttempt     map[string]int
	byTaskKey     map[string]int
	bySlug        map[string]int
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

func ReadTaskWorkflow(ctx context.Context, q store.Queryer, issue string) (*TaskWorkflow, error) {
	w := &TaskWorkflow{Issue: issue, Tasks: []TaskSlot{}, Attempts: []TaskAttempt{}, FailureRounds: []TaskFailureRound{},
		Checks: []TaskCheckSet{}, PullRequests: []TaskPull{}, Defects: []TaskDefect{}, CIFailures: []TaskCIFailure{},
		byAttempt: map[string]int{}, byTaskKey: map[string]int{}, bySlug: map[string]int{}}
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
			w.addAttempt(TaskAttempt{ID: step.ID, Task: step.Task, Definition: PlanTask{ID: step.Task, Role: step.Role, Type: step.Type},
				StartedAt: step.StartedAt, Step: &record})
		}
	}
	if err := w.readEvidence(ctx, q); err != nil {
		return nil, err
	}
	if w.Plan.TaskForm() {
		w.derive()
	}
	return w, nil
}

func (w *TaskWorkflow) addAttempt(a TaskAttempt) {
	a.Inputs, a.Launches, a.Independent = []AttemptInput{}, []AttemptLaunch{}, []string{}
	if a.Findings == nil {
		a.Findings = []string{}
	}
	w.byAttempt[a.ID] = len(w.Attempts)
	w.Attempts = append(w.Attempts, a)
}

func (w *TaskWorkflow) Attempt(id string) *TaskAttempt {
	if i, ok := w.byAttempt[id]; ok {
		return &w.Attempts[i]
	}
	return nil
}

func (w *TaskWorkflow) TaskResultAttempt(slot *TaskSlot) *TaskAttempt {
	if slot == nil {
		return nil
	}
	return w.Attempt(slot.Attempt)
}

func (w *TaskWorkflow) Slot(key string) *TaskSlot {
	if i, ok := w.byTaskKey[key]; ok {
		return &w.Tasks[i]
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
>>>>>>> d4c493a1
		           select 1 from workflow_task_failure_rounds r
		           where r.issue_key = s.issue_key and r.merged_into is null and coalesce(s.attempt, s.result_attempt) = any(r.failed)
		       ) else false end,
		       carried.task_key is not null and s.closed_at is not null and s.attempt is null
		            and s.result_attempt is null and s.release_id is null and not s.cancelled
		from workflow_task_slots s left join carried on carried.task_key = s.task_key
		where s.issue_key = $1 order by s.task_id, s.task_key`, func(row pgx.Rows) error {
		var slot TaskSlot
<<<<<<< HEAD
		if err := row.Scan(&slot.ID, &slot.Key, &slot.ReadinessRevision, &slot.Attempt, &slot.resultAttempt, &slot.ReleaseID,
			&slot.ClosedAt, &slot.Cancelled, &slot.CancelReason, &slot.fixesDefect, &slot.Archive, &slot.failedWhileClosed,
			&slot.CompletedWithoutCommit); err != nil {
||||||| merged common ancestors
		if err := row.Scan(&slot.ID, &slot.Key, &slot.ReadinessRevision, &slot.Attempt, &slot.ReleaseID,
			&slot.ClosedAt, &slot.Cancelled, &slot.Archive, &slot.failedWhileClosed); err != nil {
=======
		if err := row.Scan(&slot.ID, &slot.Key, &slot.ReadinessRevision, &slot.Attempt, &slot.ReleaseID,
			&slot.ClosedAt, &slot.Cancelled, &slot.CancelReason, &slot.fixesDefect, &slot.Archive, &slot.failedWhileClosed); err != nil {
>>>>>>> d4c493a1
			return err
		}
		if slot.Key == PlanningTaskKey {
			slot.Role = w.PlanCustody.Role
			w.PlanCustody = &slot
			return nil
		}
		w.byTaskKey[slot.Key] = len(w.Tasks)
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
		if err := row.Scan(&a.ID, &a.Task, &a.TaskKey, &a.TeamRun, &a.TeamProject, &a.PlanID, &a.PlanVersion, &stored, &a.Previous,
			&a.StartedAt, &a.FixCheck, &a.failureRound, &a.Findings); err != nil {
			return err
		}
		a.Definition, a.Authority, a.TeamIssue = stored.PlanTask, stored.TaskAuthority, stored.TeamIssue
		a.launchRoleTypes = stored.LaunchRoleTypes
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
		       coalesce(end_result, ''), coalesce(readiness_revision, 0), execution_model, ended_at, coalesce(review_base, '')
		from workflow_run_launches where issue_key = $1 order by run_id, launch`, func(row pgx.Rows) error {
		var id string
		var launch AttemptLaunch
		if err := row.Scan(&id, &launch.Number, &launch.Session, &launch.Retired, &launch.Agent, &launch.Placement,
			&launch.EndResult, &launch.ReadinessRevision, &launch.ExecutionModel, &launch.EndedAt, &launch.ReviewBase); err != nil {
			return err
		}
		if a := w.Attempt(id); a != nil {
			launch.RoleType = a.launchRoleTypes[launch.Number]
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
		var decision string
		var protectedTest *protectedTestEvidence
		if err := row.Scan(&r.ID, &r.Run, &launch, &r.Session, &r.Summary, &r.Verdict, &r.Commit, &r.Body, &r.ReturnTo,
			&r.FailedTasks, &r.PullRequest, &r.Rating, &r.RatingReason, &r.HandoffID, &r.HandoffVersion, &r.Status, &r.Reason,
			&serial, &decision, &protectedTest); err != nil {
			return err
		}
		r.Launch = uint64(launch)
		if a := w.Attempt(r.Run); a != nil {
			a.Report, a.Decision, a.CheckSerial = &r, decision, serial
			a.storedDecision = decision
			a.protectedTestEvidence = protectedTest
		}
		return nil
	}); err != nil {
		return err
	}
	if err := w.readChecks(ctx, q); err != nil {
		return err
	}
<<<<<<< HEAD
	return w.readTaskPulls(ctx, q)
||||||| merged common ancestors
	return readTaskRows(ctx, q, issue, `
		select p.repo, p.number, p.head_sha, coalesce(p.merge_commit_sha, ''), p.state, p.base_ref,
		       coalesce(r.default_branch = p.base_ref, false) and p.state = 'merged' and p.merge_commit_sha <> '',
		       array(select c.receipt_id::text from workflow_task_carried_heads c
		             where c.issue_key = p.issue_key and c.repository = lower(p.repo) and c.pull_request = p.number
		               and c.base_ref = p.base_ref and c.head_sha = p.head_sha)
		from pull_request_heads p left join merge_window_repositories r on r.repo = lower(p.repo)
		where p.issue_key = $1 and p.attribution_complete order by p.repo, p.number`, func(row pgx.Rows) error {
		var p TaskPull
		if err := row.Scan(&p.Repository, &p.Number, &p.Head, &p.Merge, &p.State, &p.Base, &p.Protected, &p.carriedReceipts); err != nil {
			return err
		}
		w.PullRequests = append(w.PullRequests, p)
		return nil
	})
=======
	return readTaskRows(ctx, q, issue, `
		select h.repo, h.number, h.head_sha, coalesce(h.merge_commit_sha, ''), h.state, h.base_ref,
		       `+store.ProtectedPullRequestMerge+`,
		       coalesce(case when `+store.RepositoryDefaultBranch+` = h.base_ref and j.issue_key is distinct from h.issue_key
		                     then j.delivered_merge end, ''),
		       coalesce(case when `+store.RepositoryDefaultBranch+` = h.base_ref and j.state <> 'closed' and j.delivered_merge = ''
		                          and j.issue_key is distinct from h.issue_key then j.repo || '#' || j.number end, ''),
		       array(select c.receipt_id::text from workflow_task_carried_heads c
		             where c.issue_key = h.issue_key and c.repository = lower(h.repo) and c.pull_request = h.number
		               and c.base_ref = h.base_ref and c.head_sha = h.head_sha)
		from pull_request_heads h `+store.PullRequestDefaultBranchJoins+`
		`+store.PullRequestMergeTargetJoin+`
		where h.issue_key = $1 and h.attribution_complete order by h.repo, h.number`, func(row pgx.Rows) error {
		var p TaskPull
		if err := row.Scan(&p.Repository, &p.Number, &p.Head, &p.Merge, &p.State, &p.Base, &p.Protected,
			&p.joinedMerge, &p.pendingJoiner, &p.carriedReceipts); err != nil {
			return err
		}
		w.PullRequests = append(w.PullRequests, p)
		return nil
	})
>>>>>>> d4c493a1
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
		if err := row.Scan(&repo, &head, &serial, &pullRequests, &current, &id, &check.State, &check.Reason,
			&check.CI, &check.Cursor, &check.ciResult, &check.ciLogURL, &check.ciJobName); err != nil {
			return err
		}
		if len(w.Checks) == 0 || w.Checks[len(w.Checks)-1].Repository != repo || w.Checks[len(w.Checks)-1].Head != head {
			w.Checks = append(w.Checks, TaskCheckSet{Repository: repo, Head: head, Serial: serial,
				Current: current, Checks: []TaskCheck{}, pullRequests: pullRequests})
		}
		if id != nil {
			check.ID = *id
			set := &w.Checks[len(w.Checks)-1]
			set.Checks = append(set.Checks, check)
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

func (w *TaskWorkflow) TestingDecision(placement *report.Placement, commit string, historical bool) (string, int64) {
	set := w.checkSet(placement.Repository, TestedHead(placement, commit))
	if set == nil {
		return "waiting", 0
	}
	if !set.Current || set.Serial == 0 || placement.PullRequest > 0 && !slices.Contains(set.pullRequests, placement.PullRequest) {
		return "waiting", set.Serial
	}
	waiting, failed := false, false
	for _, check := range set.Checks {
		switch {
		case check.Cursor == 0 || check.CI != "" && !cicase.Ended(check.CI):
			waiting = true
		case check.State == model.PassStandsNo && check.Reason == model.PassSubjectReasonFail:
			failed = true
		case check.State != model.PassStandsYes:
			waiting = true
		}
	}
	if failed && !(historical && waiting) {
		return "fail", set.Serial
	}
	if waiting {
		return "waiting", set.Serial
	}
	return "pass", set.Serial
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
	pull := attempt.ResultPullRequest()
	if pull == nil {
		return nil
	}
	return w.Pull(pull.Repository, pull.Number)
}

func (attempt *TaskAttempt) ResultPullRequest() *report.ResultPullRequest {
	if attempt.Report == nil {
		return nil
	}
	if output := attempt.Report.PullRequest; output != nil {
		return output
	}
	if launch := attempt.LatestLaunch(); launch != nil && launch.Placement != nil && launch.Placement.PullRequest > 0 {
		return &report.ResultPullRequest{Repository: launch.Placement.Repository, Number: launch.Placement.PullRequest}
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

func (slot *TaskSlot) selects(attempt *TaskAttempt) bool {
	return slot != nil && slot.Attempt == attempt.ID && !slot.Cancelled
}

func (w *TaskWorkflow) inputStillStands(input *TaskAttempt) bool {
	slot := w.Slot(input.TaskKey)
	fix := w.TaskResultAttempt(slot)
	if fix == nil || input.Report == nil {
		return false
	}
	if fix == input {
		return input.Delivered || input.Decision == "pass" && !slot.failedWhileClosed
	}
	if slot.ClosedAt != nil {
		return false
	}
	return fix.Previous == input.ID && fix.FixCheck != "" && fix.Report != nil &&
		fix.Decision == "pass" && input.Report.Commit != "" && input.Report.Commit == fix.Report.Commit
}

func (w *TaskWorkflow) deriveAttempts() {
	for i := range w.Attempts {
		a := &w.Attempts[i]
		slot := w.Slot(a.TaskKey)
		a.Current = slot.selects(a) && slot.ClosedAt == nil
		pull := w.ReportedPull(a)
<<<<<<< HEAD
		_, generated := generatedTaskOf(a.TaskKey)
		a.Delivered = !generated && a.Definition.ProducesWork() && pull != nil && pull.Protected &&
			pull.holdsReport(a.Report) && !pull.JoinedDeliveryOwed(a.Report)
	}
	for i := range w.Attempts {
		a := &w.Attempts[i]
		latest := a.LatestLaunch()
		if a.protectedTestEvidence != nil &&
			(a.Report == nil || latest == nil || latest.Placement == nil || uint64(latest.Number) != a.Report.Launch) {
			a.Decision = "waiting"
			continue
		}
		if a.Report == nil || !a.Definition.Testing() || a.storedDecision != "pass" {
			continue
		}
		if a.CheckSerial > 0 && !w.testingInputsMatchPlan(a) {
			a.Decision = "waiting"
			continue
		}
		if w.testingDecisionFinal(a) {
			continue
		}
		if latest != nil && latest.Placement != nil && uint64(latest.Number) == a.Report.Launch {
			decision, serial := w.TestingDecision(latest.Placement, a.Report.Commit, false)
			if w.protectedTestPassStands(a) {
				a.Decision = "pass"
			} else if decision != "pass" || serial < a.CheckSerial {
				a.Decision = "waiting"
||||||| merged common ancestors
		a.Delivered = pull != nil && pull.Protected && (pull.Head == a.Report.Commit || slices.Contains(pull.carriedReceipts, a.Report.ID))
		if latest := a.LatestLaunch(); latest != nil && latest.Placement != nil {
			if a.Report != nil && a.Definition.Testing() && a.Decision != "fail" {
				placement := latest.Placement
				head := w.TestedHead(placement.Repository, placement.PullRequest, a.Report.Commit)
				decision, _ := w.TestingDecision(placement.Repository, head)
				if decision != "pass" {
					a.Decision = decision
				}
=======
		a.Delivered = pull != nil && pull.DeliveryMerge() != "" && (pull.Head == a.Report.Commit || slices.Contains(pull.carriedReceipts, a.Report.ID))
		if latest := a.LatestLaunch(); latest != nil && latest.Placement != nil {
			if a.Report != nil && a.Definition.Testing() && a.Decision != "fail" {
				placement := latest.Placement
				head := w.TestedHead(placement.Repository, placement.PullRequest, a.Report.Commit)
				decision, _ := w.TestingDecision(placement.Repository, head)
				if decision != "pass" {
					a.Decision = decision
				}
>>>>>>> d4c493a1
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
	if w.TaskResultAttempt(slot) != a || slot.failedWhileClosed || a.Report == nil || a.Decision != "pass" {
		return false
	}
	if delivery, production := w.ProductionMerge(a); production {
		return delivery != nil && delivery.Merge == a.Report.Commit
	}
	return w.InputsCurrent(a) && !w.missingMergeCheckHead(a)
}

func reviewsExistingPull(task PlanTask) bool {
	return task.Role == "reviewer" || task.Role == "acceptance"
}

func (w *TaskWorkflow) checkedPullDeliveryBasis(a *TaskAttempt) []*TaskAttempt {
	if !reviewsExistingPull(a.Definition) || !a.PassStands || a.Report.Commit == "" {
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
		pull.Head != a.Report.Commit || pull.JoinedDeliveryOwed(a.Report) ||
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
			ref := check.ResultPullRequest()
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
			if input.Definition.ProducesWork() {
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
			slot.Role = task.Role
			slot.Ready = w.Open && slot.ClosedAt == nil && !slot.Cancelled && w.ReadyToTake(slot, *task)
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
		if a.TaskKey == contribution.TaskKey && a.Definition.ProducesWork() && a.Report != nil {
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
	return task.Testing() || task.Role == "reviewer" || task.Role == "acceptance" || task.Type == "reviewing" || len(task.Attests) > 0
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
