package workflowstore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strings"
	"time"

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
	basisOwed          bool
}

// PublishedPullChecks records the check scopes at one repository and revision.
// The event cursor binds the projection to the containing check state set.
type PublishedPullChecks struct {
	EventSeq            int64                `json:"event_seq"`
	VerificationVersion int                  `json:"verification_version"`
	Pulls               []PullCheckScope     `json:"pulls"`
	RevisionChecks      []RevisionCheckScope `json:"revision_checks"`
}

// RevisionCheckScope records an ordinary check at the standalone revision.
type RevisionCheckScope struct {
	Check   string   `json:"check"`
	State   string   `json:"state"`
	Reason  string   `json:"reason"`
	Results []string `json:"results"`
}

type PullCheckScope struct {
	Repository string   `json:"repository"`
	Number     int      `json:"number"`
	Branch     string   `json:"branch"`
	Checks     []string `json:"checks"`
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
	return inclusion.Merge != "" && inclusion.RepositoryID > 0 && inclusion.PullRequestID > 0 &&
		commitid.Valid(inclusion.Head) && !commitid.Zero(inclusion.Head) &&
		commitid.Valid(inclusion.Reported) && !commitid.Zero(inclusion.Reported)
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

type taskPullID struct {
	repository string
	number     int
}

// taskPullState holds a pull request's delivery facts that the snapshot does not serialize.
type taskPullState struct {
	applicabilityBranch, applicabilityRepository    string
	carriedReceipts, joinedReceipts, landedReceipts []string
	keptReceipts, provedReceipts                    []string
	joinedMerge, pendingJoiner                      string
	repositoryID, pullRequestID                     int64
	stateAt                                         *time.Time
	unownedJoin                                     bool
	currentConflict                                 bool
	namedObservationOnly                            bool
	reviewCheckPolicy                               *taskPullWindowReadiness
	// latest marks the latest observation under its lowercased name, the one Pull returns.
	latest bool
}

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

// DeliveryMerge is the merge commit that delivers this pull request into its repository's default
// branch: its own merge where it is protected, otherwise the merge of the pull request it merged
// through.
func (w *TaskWorkflow) DeliveryMerge(pull *TaskPull) string {
	if pull.Protected {
		return pull.Merge
	}
	return w.pullFacts(pull).joinedMerge
}

// AttemptDeliveryMerge returns the merge commit that delivered a delivered attempt's work into its
// repository's default branch, or "" when the workflow knows none. A review that merged an existing
// pull request without naming its identity uses the checked pull it reviewed.
func (w *TaskWorkflow) AttemptDeliveryMerge(attempt *TaskAttempt) string {
	if attempt == nil || !attempt.Delivered {
		return ""
	}
	if pull := w.DeliveryPull(attempt); pull != nil {
		return w.DeliveryMerge(pull)
	}
	if len(w.checkedPullDeliveryBasis(attempt)) != 0 {
		return w.ReportedPull(attempt).Merge
	}
	return ""
}

// TaskCloseMerge returns the selected task's delivering merge for verified close.
// An attributed join uses the terminal issue's finalization as judged by DeliveryReady.
func (w *TaskWorkflow) TaskCloseMerge(slot *TaskSlot) string {
	attempt := w.TaskResultAttempt(slot)
	pull := w.DeliveryPull(attempt)
	if pull == nil {
		return w.AttemptDeliveryMerge(attempt)
	}
	if pull.Protected || w.pullFacts(pull).unownedJoin {
		if attempt.Delivered {
			return w.DeliveryMerge(pull)
		}
	} else if slot.DeliveryReady != nil && *slot.DeliveryReady {
		return w.DeliveryMerge(pull)
	}
	return ""
}

// ExpectedTaskCloseMerge returns the merge that TaskCloseMerge can return once the workflow records which merges
// include the reports of its tasks. A verified close can record that itself, after it read the issue's checks.
func (w *TaskWorkflow) ExpectedTaskCloseMerge(slot *TaskSlot) string {
	attempt := w.TaskResultAttempt(slot)
	if attempt == nil {
		return ""
	}
	if pull := w.DeliveryPull(attempt); pull != nil {
		return w.DeliveryMerge(pull)
	}
	if pull := w.ReportedPull(attempt); pull != nil && pull.Protected && pull.State == "merged" {
		return pull.Merge
	}
	return ""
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
	return readTaskWorkflow(ctx, q, issue, nil)
}

func ReadTaskWorkflowForClose(ctx context.Context, tx pgx.Tx, issue string, answers map[MergeInclusion]bool) (*TaskWorkflow, error) {
	var recordInclusions func(*TaskWorkflow) error
	if len(answers) != 0 {
		recordInclusions = func(w *TaskWorkflow) error {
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
		}
	}
	w, err := readTaskWorkflow(ctx, tx, issue, recordInclusions)
	if err != nil {
		return nil, err
	}
	if err := w.readOpenPullsForClose(ctx, tx); err != nil {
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
		if err := w.readMergeInclusions(ctx, q); err != nil {
			return nil, err
		}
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
		w.applyNextChangeHold()
	}
	if held := w.Attempt(w.PlanCustody.Attempt); held != nil {
		held.Current = w.PlanCustody.ClosedAt == nil && !w.PlanCustody.Cancelled
		w.deriveHeldTaskSlot(w.PlanCustody, held)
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

// IssueNativeSteps reads the native attempt records used by the mounted Steps
// routes. The positional reader remains the source of historical positional rows.
func IssueNativeSteps(ctx context.Context, q store.Queryer, issue string, plans []MadePlan, visible func(string) bool) ([]model.StepRecord, error) {
	held, err := IssueHasTaskAttempts(ctx, q, issue)
	if err != nil || !held {
		return nil, err
	}
	w, err := readTaskWorkflowFacts(ctx, q, issue)
	if err != nil {
		return nil, err
	}
	if err := w.ProjectNativeSteps(ctx, q, plans, visible); err != nil {
		return nil, err
	}
	steps := make([]model.StepRecord, 0, len(w.Attempts))
	for _, attempt := range w.Attempts {
		if attempt.PlanID != "" && attempt.Step != nil {
			steps = append(steps, *attempt.Step)
		}
	}
	return steps, nil
}

// ProjectNativeSteps adds Step records for views of native attempts. It uses
// each attempt's own plan and the event that accepted its exact report.
func (w *TaskWorkflow) ProjectNativeSteps(ctx context.Context, q store.Queryer, plans []MadePlan, visible func(string) bool) error {
	expose := func(attempt *TaskAttempt) bool {
		return attempt.Step == nil && attempt.PlanID != "" && len(attempt.Launches) != 0 &&
			(attempt.TeamProject == "" || attempt.TeamProject == w.Project || visible(attempt.TeamProject))
	}
	if !slices.ContainsFunc(w.Attempts, func(attempt TaskAttempt) bool { return expose(&attempt) }) {
		return nil
	}
	if plans == nil {
		held, err := IssuesPlans(ctx, q, []string{w.Issue})
		if err != nil {
			return err
		}
		plans = held[w.Issue].Versions
	}
	var receipts []string
	runs := make(map[string]string)
	for i := range w.Attempts {
		a := &w.Attempts[i]
		if expose(a) && a.Report != nil {
			receipts = append(receipts, a.Report.ID)
			runs[a.Report.ID] = a.ID
		}
	}
	accepted := make(map[string]time.Time, len(receipts))
	if len(receipts) != 0 {
		rows, err := q.Query(ctx, `
			select payload->>'receipt', payload->>'run', min(created_at)
			from events
			where issue_key = $1 and type = '`+report.Event+`' and payload->>'receipt' = any($2::text[])
			group by payload->>'receipt', payload->>'run'`, w.Issue, receipts)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var receipt string
			var run *string
			var at time.Time
			if err := rows.Scan(&receipt, &run, &at); err != nil {
				return err
			}
			if run != nil && *run == runs[receipt] {
				accepted[receipt] = at
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
	}
	w.projectNativeSteps(plans, accepted, expose)
	return nil
}

type nativeStepOrdinal struct {
	generation int64
	task, kind string
}

func nativeStepPlacement(taskKey string) (kind string, place int) {
	if duty, generated := generatedTaskOf(taskKey); generated {
		switch duty.role {
		case generatedMerger:
			return StepKindMerge, 0
		case generatedRetro:
			return StepKindRetro, 0
		}
	}
	return StepKindStep, 1
}

func (w *TaskWorkflow) projectNativeSteps(plans []MadePlan, accepted map[string]time.Time, expose func(*TaskAttempt) bool) {
	type planVersion struct {
		id      string
		version int
	}
	byID := make(map[string]Plan)
	byVersion := make(map[planVersion]*report.StepPlanDocument)
	for _, made := range plans {
		p := made.Plan
		byID[p.ID] = p
		if d := p.Document; d != nil {
			byVersion[planVersion{p.ID, d.Version}] = &report.StepPlanDocument{ArtifactID: d.ArtifactID, Version: d.Version}
		}
	}
	ordinals := make(map[nativeStepOrdinal]int)
	for i := range w.Attempts {
		a := &w.Attempts[i]
		if !expose(a) {
			continue
		}
		plan, known := byID[a.PlanID]
		if !known || plan.Generation <= 0 {
			continue
		}
		launch := a.LatestLaunch()
		if a.Report != nil {
			at := slices.IndexFunc(a.Launches, func(l AttemptLaunch) bool {
				return uint64(l.Number) == a.Report.Launch && l.Session == a.Report.Session
			})
			if at < 0 {
				continue
			}
			launch = &a.Launches[at]
		}
		if launch == nil || launch.Session == "" {
			continue
		}
		kind, place := nativeStepPlacement(a.TaskKey)
		key := nativeStepOrdinal{plan.Generation, a.Task, kind}
		ordinals[key]++
		step := model.StepRecord{
			ID: a.ID, Issue: w.Issue, Task: a.Task, Step: place, Kind: kind,
			Role: a.Definition.Role, Type: cmp.Or(launch.RoleType, a.Definition.Type),
			Agent: launch.Agent, Session: launch.Session, SetModel: a.Definition.Model,
			Attempt: ordinals[key], StartedAt: a.StartedAt, EndedAt: launch.EndedAt,
			Generation: plan.Generation, PlanDocument: byVersion[planVersion{a.PlanID, a.PlanVersion}],
			FixCheck: textOrNull(a.FixCheck),
		}
		if m := launch.ExecutionModel; m != nil {
			step.Model = *m
		}
		if placement := launch.Placement; placement != nil {
			step.StartCommit = textOrNull(placement.Revision)
			if placement.PullRequest > 0 {
				step.Repo, step.PullRequest = textOrNull(placement.Repository), new(placement.PullRequest)
			}
		}
		if r := a.Report; r != nil {
			if at, known := accepted[r.ID]; known {
				step.EndedAt = &at
			}
			step.Report, step.EndCommit = textOrNull(r.Summary), textOrNull(r.Commit)
			step.Rating, step.RatingReason = r.Rating, r.RatingReason
			if pull := r.PullRequest; pull != nil {
				step.Repo, step.PullRequest = textOrNull(pull.Repository), new(pull.Number)
			}
			switch w.byAttempt[a.ID].decision {
			case report.TaskPass:
				step.Result = "passed"
			case report.TaskFail:
				step.Result = "failed"
			}
		} else if launch.Retired {
			step.Result = "stopped"
		}
		a.Step = &step
	}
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

// KeepStepsByWriter keeps of the historical runs those whose maker is visible, and numbers them anew. It is for an answer
// alone: a decision needs every run.
func (w *TaskWorkflow) KeepStepsByWriter(visible func(model.Actor) bool) {
	if len(w.positionalSteps) == 0 {
		return
	}
	var left []Step
	for _, step := range w.positionalSteps {
		if visible(step.MadeBy) {
			left = append(left, step.Step)
		}
	}
	records := make(map[string]model.StepRecord, len(left))
	for _, step := range withAttempts(left) {
		records[step.ID] = step.Record()
	}
	kept := make([]TaskAttempt, 0, len(w.Attempts))
	for _, attempt := range w.Attempts {
		if attempt.Step != nil && attempt.PlanID == "" {
			record, shown := records[attempt.ID]
			if !shown {
				continue
			}
			attempt.Step = &record
		}
		state := w.byAttempt[attempt.ID]
		state.index = len(kept)
		w.byAttempt[attempt.ID] = state
		kept = append(kept, attempt)
	}
	w.Attempts = kept
	maps.DeleteFunc(w.byAttempt, func(id string, state taskAttemptState) bool {
		return state.index >= len(kept) || kept[state.index].ID != id
	})
}

func (w *TaskWorkflow) FilterTaskTeamIdentity(visible func(string) bool) {
	for i := range w.Attempts {
		attempt := &w.Attempts[i]
		if attempt.TeamProject != "" && attempt.TeamProject != w.Project && !visible(attempt.TeamProject) {
			attempt.TeamProject, attempt.TeamIssue, attempt.TeamRun = "", "", ""
			attempt.CustodyPrevious = nil
			if slot := w.Slot(attempt.TaskKey); slot != nil && slot.Attempt == attempt.ID {
				slot.TeamRun = ""
			}
		}
	}
}

func (w *TaskWorkflow) ExposeOutsideLaunchBindings(ownsProject func(string) bool) {
	for i := range w.Attempts {
		attempt := &w.Attempts[i]
		if attempt.TeamProject == "" || attempt.TeamIssue == "" || attempt.TeamIssue == w.Issue || !ownsProject(attempt.TeamProject) {
			continue
		}
		for j := range attempt.Launches {
			launch := &attempt.Launches[j]
			launch.BindingID = w.launchBinding(attempt.ID, launch.Number)
		}
	}
}

// launchBinding is the binding saved with an attempt's launch. The snapshot serves it only
// through ExposeOutsideLaunchBindings.
func (w *TaskWorkflow) launchBinding(attempt string, number int64) string {
	return w.byAttempt[attempt].launchBindings[number]
}

// LaunchHasBinding compares an input with the saved binding without exposing it on the snapshot.
func (w *TaskWorkflow) LaunchHasBinding(attempt string, number int64, binding string) bool {
	return binding != "" && w.launchBinding(attempt, number) == binding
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
		       case when a.task ? 'return_findings'
		            then array(select jsonb_array_elements_text(a.task->'return_findings'))
		            else coalesce(round.reports::text[], '{}') end || array(
		          select r.id::text from workflow_run_reports r
		          where r.issue_key = a.issue_key and r.run_id = a.previous_attempt and r.state = 'historical'
		          order by r.seq
		       ), exists (
		          select 1 from workflow_task_failure_rounds released
		          where released.issue_key = a.issue_key and a.id = any(released.released)
		       )
		from workflow_task_attempts a left join workflow_task_failure_rounds round
		  on round.issue_key = a.issue_key and round.id = a.failure_round
		where a.issue_key = $1 order by a.started_at, a.id`, func(row pgx.Rows) error {
		var a TaskAttempt
		var stored storedTaskDefinition
		var round string
		var custodyReleased bool
		if err := row.Scan(&a.ID, &a.Task, &a.TaskKey, &a.TeamRun, &a.TeamProject, &a.PlanID, &a.PlanVersion, &stored, &a.Previous,
			&a.StartedAt, &a.FixCheck, &round, &a.Findings, &custodyReleased); err != nil {
			return err
		}
		a.FailureRound = round
		a.Definition, a.Authority, a.TeamIssue = report.AttemptPlanTask(stored.PlanTask), stored.TaskAuthority, stored.TeamIssue
		w.byAttempt[a.ID] = taskAttemptState{round: round, testedFailure: stored.TestedFailure, launchRoleTypes: stored.LaunchRoleTypes,
			custodyPrevious: stored.CustodyPrevious, custodyReleased: custodyReleased, revokedByFold: stored.RevokedByFold}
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
		if err := w.readImportedAttempts(ctx, q); err != nil {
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

func (w *TaskWorkflow) readImportedAttempts(ctx context.Context, q store.Queryer) error {
	return readTaskRows(ctx, q, w.Issue, `
		select a.id::text
		from workflow_task_attempts a
		where a.issue_key = $1 and (exists (
			select 1 from workflow_task_imports i
			cross join lateral jsonb_array_elements(nullif(i.contents->'attempts', 'null'::jsonb)) imported(attempt)
			where i.issue_key = a.issue_key and imported.attempt->>'id' = a.id::text
		) or exists (
			select 1 from workflow_task_import_continuations c
			where c.issue_key = a.issue_key and c.run_id = a.id
		))`, func(row pgx.Rows) error {
		var id string
		if err := row.Scan(&id); err != nil {
			return err
		}
		if w.Attempt(id) != nil {
			state := w.byAttempt[id]
			state.imported = true
			w.byAttempt[id] = state
		}
		return nil
	})
}

func (w *TaskWorkflow) readEvidence(ctx context.Context, q store.Queryer) error {
	issue := w.Issue
	if err := readTaskRows(ctx, q, issue, `
		select run_id::text, launch, session, retired, agent_key, placement,
		       coalesce(end_result, ''), coalesce(readiness_revision, 0), execution_model, ended_at, (scope_end->>'at')::timestamptz,
		       coalesce(review_base, ''), coalesce(binding_id::text, ''), review_comparison, durable_reports
		from workflow_run_launches where issue_key = $1 order by run_id, launch`, func(row pgx.Rows) error {
		var id, binding string
		var launch AttemptLaunch
		var durableReports bool
		if err := row.Scan(&id, &launch.Number, &launch.Session, &launch.Retired, &launch.Agent, &launch.Placement,
			&launch.EndResult, &launch.ReadinessRevision, &launch.ExecutionModel, &launch.EndedAt, &launch.ScopeEndedAt,
			&launch.ReviewBase, &binding, &launch.ReviewComparison, &durableReports); err != nil {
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
		       coalesce(r.pull_repository_id, 0), coalesce(r.pull_request_id, 0), r.pull_identity_checked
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
			&serial, &decision, &tested, &notPassed, &protectedTest, &repositoryID, &pullID, &identityChecked); err != nil {
			return err
		}
		r.Launch = uint64(launch)
		if a := w.Attempt(r.Run); a != nil {
			a.Report, a.Decision, a.CheckSerial = &r, decision, serial
			a.TestedCommit, a.ChecksNotPassed = tested, notPassed
			state := w.byAttempt[a.ID]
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
	facts := w.pullFacts(pull)
	if pull == nil || attempt.Report.Commit == "" || pull.Head == "" || pull.Head == attempt.Report.Commit ||
		slices.Contains(facts.carriedReceipts, attempt.Report.ID) {
		return MergeInclusion{}
	}
	reported := ResultPullRequest(attempt)
	if reported == nil {
		return MergeInclusion{}
	}
	return MergeInclusion{Repository: strings.ToLower(reported.Repository), Reported: attempt.Report.Commit,
		Head: pull.Head, Merge: w.DeliveryMerge(pull), AcceptedAttempt: attempt.ID, AcceptedReport: attempt.Report.ID,
		RepositoryID: facts.repositoryID, PullNumber: pull.Number, PullRequestID: facts.pullRequestID}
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
		select s.repo, s.head_sha, coalesce(v.serial, 0), s.pull_requests, s.pull_checks, s.event_seq, coalesce(s.check_artifact_id::text, ''),
		       exists (select from check_state_pull_scope_owed o where o.issue_key = s.issue_key),
		       coalesce(s.verification_serial <= v.verification_serial and v.basis_owed is null and v.parent_verification_owed is null, false),
		       v.basis_owed is not null or v.parent_verification_owed is not null,
		       ids.id, coalesce(c.state, 'unknown'), coalesce(c.reason, ''), coalesce(c.ci_case, ''), coalesce(c.event_seq, 0),
		       c.ci_result_id, c.ci_log_url, c.ci_job_name
		from check_state_sets s left join check_state_serials v using (issue_key)
		left join lateral unnest(s.checks) ids(id) on true
		left join check_states c on c.issue_key = s.issue_key and c.repo = s.repo and c.head_sha = s.head_sha and c.check_block_id = ids.id
		where s.issue_key = $1 order by s.repo, s.head_sha, ids.id`, func(row pgx.Rows) error {
		var repo, head, artifact string
		var serial int64
		var current, scopePending, basisOwed bool
		var pullRequests []int
		var scope *PublishedPullChecks
		var scopeSeq int64
		var id *string
		var check TaskCheck
		var ci taskCIObservation
		if err := row.Scan(&repo, &head, &serial, &pullRequests, &scope, &scopeSeq, &artifact, &scopePending, &current, &basisOwed, &id, &check.State, &check.Reason,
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
				scopePending: scopePending, basisOwed: basisOwed, scopeStampMismatch: scope != nil && (scopeSeq == 0 || scope.EventSeq != scopeSeq)}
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
	hasProducer, hasUndelivered := false, false
	var producers []*TaskAttempt
	for _, edge := range a.Inputs {
		if !edge.Attests {
			continue
		}
		input := w.Attempt(edge.Attempt)
		if input == nil {
			return false
		}
		if !PlanTask(input.Definition).ProducesWork() {
			continue
		}
		hasProducer = true
		if input.Report == nil {
			return false
		}
		hasUndelivered = hasUndelivered || !input.Delivered && input.Report.Commit != ""
		if input.Report.Commit == head && ResultPullRequest(input) != nil {
			producers = append(producers, input)
		}
	}
	attested := len(producers)
	if hasProducer {
		if head != placement.Revision || !report.InputRevisionCovers(a.Inputs, repo, head, w.testingInputRevision) {
			return false
		}
		for _, edge := range a.Inputs {
			if edge.Attests {
				continue
			}
			input := w.Attempt(edge.Attempt)
			if input != nil && PlanTask(input.Definition).Joins() && input.Report != nil &&
				input.Report.Commit == head && ResultPullRequest(input) != nil {
				producers = append(producers, input)
			}
		}
	}
	matched, matchedAttested := false, false
	for i, input := range producers {
		if hasUndelivered && input.Delivered {
			continue
		}
		pull := w.ReportedPull(input)
		if pull == nil || !strings.EqualFold(repo, pull.Repository) && !strings.EqualFold(repo, w.pullCheckRepository(pull)) {
			if i >= attested && matchedAttested {
				continue
			}
			return false
		}
		matched = true
		matchedAttested = matchedAttested || i < attested
		visit(w.pullCheckRepository(pull), pull, pull.Number)
	}
	if !matched {
		visit(repo, nil, 0)
	}
	return true
}

func (w *TaskWorkflow) testingInputRevision(id string) (report.InputRevision, bool) {
	input := w.Attempt(id)
	if input == nil {
		return report.InputRevision{}, false
	}
	var defaultRepository string
	if w.Repository != nil {
		defaultRepository = *w.Repository
	}
	source := report.InputRevision{Inputs: input.Inputs, Delivered: input.Delivered}
	if input.Report == nil {
		source.Repository = report.ReportingInputRepository(nil, input.Definition.Repository, defaultRepository, nil)
		return source, false
	}
	var placement *report.Placement
	for _, launch := range input.Launches {
		if uint64(launch.Number) == input.Report.Launch {
			placement = launch.Placement
			break
		}
	}
	source.Head = input.Report.Commit
	source.Repository = report.ReportingInputRepository(placement, input.Definition.Repository, defaultRepository, input.Report.PullRequest)
	return source, true
}

// StandaloneTestingBasis identifies a confirmed revision whose checks have no pull scope.
func (w *TaskWorkflow) StandaloneTestingBasis(a *TaskAttempt, placement *report.Placement) bool {
	if !PlanTask(a.Definition).Testing() || placement.Repository == "" || placement.PullRequest != 0 ||
		!commitid.Valid(placement.Revision) || commitid.Zero(placement.Revision) {
		return false
	}
	standalone := false
	bound := w.visitTestingCheckTargets(a, placement, placement.Revision, func(_ string, _ *TaskPull, number int) {
		standalone = number == 0
	})
	return bound && standalone
}

// StandaloneTestingPlacements returns the bound check bases of selected testing attempts.
func (w *TaskWorkflow) StandaloneTestingPlacements() []report.Placement {
	var placements []report.Placement
	for i := range w.Tasks {
		a := w.TaskResultAttempt(&w.Tasks[i])
		if a == nil || w.RevokedByFold(a) {
			continue
		}
		launch := a.LatestLaunch()
		if launch == nil || launch.Placement == nil || launch.Session == "" || launch.Retired ||
			!w.StandaloneTestingBasis(a, launch.Placement) {
			continue
		}
		placements = append(placements, *launch.Placement)
	}
	return placements
}

// ReviewInputPull finds the current pull named by the review's attested producer results.
// A pull number can narrow the selection to an attested producer's launch-bound result.
func (w *TaskWorkflow) ReviewInputPull(review *TaskAttempt, placement *report.Placement) *TaskPull {
	hint := placement.PullRequest
	if placement.Repository == "" || placement.Revision == "" && hint == 0 {
		return nil
	}
	var target *TaskPull
	for _, edge := range review.Inputs {
		if !edge.Attests {
			continue
		}
		source := w.Attempt(edge.Attempt)
		if source == nil {
			return nil
		}
		if !PlanTask(source.Definition).ProducesWork() {
			continue
		}
		receipt := source.Report
		if receipt == nil {
			return nil
		}
		named := receipt.PullRequest
		if hint > 0 {
			named = ResultPullRequest(source)
		}
		if named == nil || !strings.EqualFold(named.Repository, placement.Repository) ||
			hint > 0 && hint != named.Number || placement.Revision != "" && receipt.Commit != placement.Revision {
			continue
		}
		if w.TaskResultAttempt(w.Slot(source.TaskKey)) != source || !source.PassStands && !source.Delivered {
			return nil
		}
		launch := source.LatestLaunch()
		if launch == nil || launch.Session == "" ||
			!receipt.ForLaunch(w.Issue, source.ID, uint64(launch.Number), launch.Session) {
			return nil
		}
		pull := w.Pull(placement.Repository, named.Number)
		if pull == nil || pull.Head != receipt.Commit || !commitid.Valid(pull.Head) || commitid.Zero(pull.Head) ||
			!strings.EqualFold(pull.HeadRepository, placement.Repository) || pull.State != "open" && pull.State != "merged" {
			return nil
		}
		current := w.pullFacts(pull)
		delivery := w.DeliveryPull(source)
		if !current.latest || delivery == nil {
			return nil
		}
		identity := w.pullFacts(delivery)
		if current.repositoryID != identity.repositoryID || current.pullRequestID != identity.pullRequestID {
			return nil
		}
		if target != nil && target.Number != pull.Number {
			return nil
		}
		target = pull
	}
	return target
}

type ReviewPullIdentity struct {
	Observed ReportPullIdentity
	CanPost  bool
}

// ReviewLaunchPullIdentity binds a comparison to the known current observation.
// Posting also requires the original assignment's immutable identity.
func (w *TaskWorkflow) ReviewLaunchPullIdentity(ctx context.Context, q store.Queryer, review *TaskAttempt,
	placement *report.Placement, opening *report.ResultPullRequest) (*ReviewPullIdentity, error) {
	if placement.PullRequest <= 0 || !commitid.Valid(placement.Revision) || commitid.Zero(placement.Revision) {
		return nil, nil
	}
	pull := w.Pull(placement.Repository, placement.PullRequest)
	if pull == nil || pull.Head != placement.Revision || !strings.EqualFold(pull.HeadRepository, placement.Repository) ||
		pull.State != "open" && pull.State != "merged" {
		return nil, nil
	}
	facts := w.pullFacts(pull)
	if !facts.latest {
		return nil, nil
	}
	current := ReportPullIdentity{RepositoryID: facts.repositoryID, PullID: facts.pullRequestID}
	var original ReportPullIdentity
	switch {
	case opening != nil:
		original = ReportPullIdentity{RepositoryID: opening.RepositoryID, PullID: opening.PullID}
	case review.Definition.PullRequest > 0:
		repository := review.Definition.Repository
		if repository == "" {
			repository = placement.Repository
		}
		var err error
		original, err = TaskBoundPullIdentity(ctx, q, w.Issue, review.TaskKey, repository, review.Definition.PullRequest)
		if errors.Is(err, pgx.ErrNoRows) {
			if review.PreparedPlacement == nil {
				return nil, nil
			}
		} else if err != nil {
			return nil, err
		}
	default:
		if !current.Known() || w.ReviewInputPull(review, placement) != pull {
			return nil, nil
		}
		original = current
	}
	if original != (ReportPullIdentity{}) && (!original.Known() || original != current) {
		return nil, nil
	}
	return &ReviewPullIdentity{Observed: current, CanPost: original.Known()}, nil
}

// TestingDecision judges a tester's launch from the checks published at its tested head. An
// applicable check without a decisive state keeps it waiting, even when another check failed. At a
// failure it also names each applicable check, other than CI, that did not pass, in order, and the
// attested inputs whose own pull requests hold a failed check.
func (w *TaskWorkflow) TestingDecision(a *TaskAttempt, placement *report.Placement, head string) (report.TaskDecision, int64, TestingResult) {
	return w.testingDecision(a, placement, head, false)
}

func (w *TaskWorkflow) testingDecision(a *TaskAttempt, placement *report.Placement, head string, usePublishedScope bool) (report.TaskDecision, int64, TestingResult) {
	var serial int64
	result := TestingResult{Head: head}
	var notPassed, failedInputs []string
	waiting, failed, scopeKnown := false, false, true
	unownedFailure, unownedOpen := false, false
	bound := w.visitTestingCheckTargets(a, placement, head, func(repo string, pull *TaskPull, number int) {
		owners := w.attestedPullOwners(a, pull)
		set := w.checkSet(repo, head)
		if set != nil {
			serial = max(serial, set.Serial)
		}
		facts := w.checkFacts(set)
		if set != nil && usePublishedScope && (number == 0 || pull != nil && pull.Head == head && (pull.State == "open" || pull.State == "merged")) {
			published := *set
			facts.scopePending, published.Current = false, !facts.basisOwed
			set = &published
		}
		if !scopeCurrent(set, facts) || set.Serial == 0 {
			scopeKnown, unownedOpen = false, unownedOpen || len(owners) == 0
			return
		}
		var ids []string
		if number == 0 {
			scope := facts.pullChecks
			if head != placement.Revision || scope == nil || scope.RevisionChecks == nil ||
				facts.checkArtifact != w.verificationArtifact || scope.VerificationVersion != w.verificationVersion {
				scopeKnown, unownedOpen = false, true
				return
			}
			checks := make([]TaskCheck, 0, len(scope.RevisionChecks))
			for _, check := range scope.RevisionChecks {
				checks = append(checks, TaskCheck{ID: check.Check, State: check.State, Reason: check.Reason, Cursor: scope.EventSeq})
			}
			set = &TaskCheckSet{Checks: checks}
		} else {
			var known bool
			ids, known = w.taskPullChecks(set, facts, pull, number)
			if !known {
				scopeKnown, unownedOpen = false, unownedOpen || len(owners) == 0
				return
			}
		}
		pending, failure, names := testingCheckVerdicts(set, ids)
		waiting, failed = waiting || pending, failed || failure
		notPassed = unionTaskIDs(notPassed, names)
		if failure {
			failedInputs = unionTaskIDs(failedInputs, owners)
		}
		unownedFailure = unownedFailure || failure && len(owners) == 0
		unownedOpen = unownedOpen || pending && len(owners) == 0
	})
	result.Traced = !unownedFailure && !unownedOpen
	if !bound || !scopeKnown || waiting {
		return report.TaskWaiting, serial, result
	}
	if failed {
		slices.Sort(notPassed)
		result.NotPassed, result.Failed, result.Traced = notPassed, failedInputs, !unownedFailure
		return report.TaskFail, serial, result
	}
	return report.TaskPass, serial, result
}

// attestedPullOwners names the attested inputs whose reported pull request is pull. Inputs that
// share a branch share its pull request, and a failed check there fails each of them.
func (w *TaskWorkflow) attestedPullOwners(a *TaskAttempt, pull *TaskPull) []string {
	if pull == nil {
		return nil
	}
	var owners []string
	for _, edge := range a.Inputs {
		input := w.Attempt(edge.Attempt)
		if !edge.Attests || input == nil {
			continue
		}
		reported := w.ReportedPull(input)
		if reported != nil && reported.Number == pull.Number && strings.EqualFold(reported.Repository, pull.Repository) {
			owners = unionTaskIDs(owners, []string{input.ID})
		}
	}
	return owners
}

func testingCheckVerdicts(set *TaskCheckSet, ids []string) (waiting, failed bool, notPassed []string) {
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
		default:
			continue
		}
		notPassed = append(notPassed, check.ID)
	}
	for _, id := range ids {
		if !slices.ContainsFunc(set.Checks, func(check TaskCheck) bool { return check.ID == id }) {
			notPassed = append(notPassed, id)
		}
	}
	return waiting || ids != nil && matched != len(ids), failed, notPassed
}

func (w *TaskWorkflow) PullRequestsForClose() []TaskPull {
	pulls := slices.Clone(w.closeOpenPulls)
	for pull := range w.pullObservations() {
		if pull.State != "open" {
			pulls = append(pulls, *pull)
		}
	}
	return pulls
}

// pullObservations yields each current pull occurrence (PullRequests), then the issue's other
// attributed occurrences of the same pulls (readOtherPullObservations): another spelling of a
// name, or another name with the same immutable IDs. Name and identity checks read them all.
func (w *TaskWorkflow) pullObservations() iter.Seq[*TaskPull] {
	return func(yield func(*TaskPull) bool) {
		for i := range w.PullRequests {
			if !yield(&w.PullRequests[i]) {
				return
			}
		}
		for i := range w.otherPullObservations {
			if !yield(&w.otherPullObservations[i]) {
				return
			}
		}
	}
}

// Pull returns the latest observation stored under the pull's lowercased name; PullRequests can hold
// several spellings of one name, each its own observation.
func (w *TaskWorkflow) Pull(repo string, number int) *TaskPull {
	return w.pullByName(w.PullRequests, repo, number)
}

func (w *TaskWorkflow) pullByName(pulls []TaskPull, repo string, number int) *TaskPull {
	var found *TaskPull
	for i := range pulls {
		p := &pulls[i]
		if strings.EqualFold(p.Repository, repo) && p.Number == number {
			if w.pullFacts(p).latest {
				return p
			}
			if found == nil {
				found = p
			}
		}
	}
	return found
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
	pull.RepositoryID, pull.PullID = facts.repositoryID, facts.pullRequestID
	w.pullState[taskPullID{pull.Repository, pull.Number}] = facts
	if facts.namedObservationOnly {
		w.namedPullObservations = append(w.namedPullObservations, pull)
		return
	}
	w.PullRequests = append(w.PullRequests, pull)
}

func (w *TaskWorkflow) ReportedPull(attempt *TaskAttempt) *TaskPull {
	pull := ResultPullRequest(attempt)
	if pull == nil {
		return nil
	}
	return w.Pull(pull.Repository, pull.Number)
}

func (w *TaskWorkflow) ReportedPullObservation(attempt *TaskAttempt) *TaskPull {
	pull := ResultPullRequest(attempt)
	if pull == nil {
		return nil
	}
	current := w.Pull(pull.Repository, pull.Number)
	if w.pullFacts(current).latest {
		return current
	}
	if observation := w.pullByName(w.namedPullObservations, pull.Repository, pull.Number); observation != nil {
		return observation
	}
	return current
}

func (w *TaskWorkflow) ReportedPullMergeObserved(attempt *TaskAttempt) bool {
	if attempt == nil {
		return false
	}
	pull := w.ReportedPullObservation(attempt)
	if pull != nil && w.DeliveryMerge(pull) != "" {
		return true
	}
	if w.DeliveryPull(attempt) != nil {
		return false
	}
	if pull == nil {
		if reported := ResultPullRequest(attempt); reported != nil {
			pull = w.pullByName(w.otherPullObservations, reported.Repository, reported.Number)
		}
	}
	return pull != nil && pull.State == "merged" && pull.Merge != ""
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
		facts := w.pullFacts(pull)
		repositoryID, pullID = facts.repositoryID, facts.pullRequestID
	} else if !state.identityChecked {
		if _, ambiguous := w.namedDeliveryPull(ResultPullRequest(attempt), true); ambiguous {
			return nil
		}
	}
	var match, delivered *TaskPull
	var firstMergedAt, lastClosedAt *time.Time
	var undatedClosure bool
	var mergedHead, mergeCommit string
	for pull := range w.pullObservations() {
		facts := w.pullFacts(pull)
		if facts.repositoryID != repositoryID || facts.pullRequestID != pullID {
			continue
		}
		switch pull.State {
		case "closed":
			if facts.stateAt == nil {
				undatedClosure = true
			} else if lastClosedAt == nil || facts.stateAt.After(*lastClosedAt) {
				lastClosedAt = facts.stateAt
			}
		case "merged":
			if facts.stateAt != nil && (firstMergedAt == nil || facts.stateAt.Before(*firstMergedAt)) {
				firstMergedAt = facts.stateAt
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

// UnanchoredLegacyPull reports a legacy receipt whose launch recorded no GitHub ids of its pull
// request: no observation can deliver it (R34).
func (w *TaskWorkflow) UnanchoredLegacyPull(attempt *TaskAttempt) bool {
	if !w.legacyReceipt(attempt) {
		return false
	}
	repositoryID, pullID := launchAnchor(attempt)
	return repositoryID <= 0 || pullID <= 0
}

func (w *TaskWorkflow) legacyReceipt(attempt *TaskAttempt) bool {
	if attempt == nil || attempt.Report == nil || attempt.Report.Commit == "" {
		return false
	}
	state := w.byAttempt[attempt.ID]
	return !state.identityChecked && state.pullRepositoryID == 0 && state.pullRequestID == 0
}

// launchAnchor is GitHub's ids of the pull request the reported launch recorded, 0 where none.
func launchAnchor(attempt *TaskAttempt) (repositoryID, pullID int64) {
	for _, launch := range attempt.Launches {
		if uint64(launch.Number) == attempt.Report.Launch && launch.Placement != nil {
			return launch.Placement.RepositoryID, launch.Placement.PullID
		}
	}
	return 0, 0
}

// legacyNamedPull lets a receipt without ids name its pull request, but credits only the
// observation holding the ids its launch recorded: never the name alone (R34).
func (w *TaskWorkflow) legacyNamedPull(attempt *TaskAttempt) (*TaskPull, *report.ResultPullRequest) {
	if !w.legacyReceipt(attempt) {
		return nil, nil
	}
	reported := ResultPullRequest(attempt)
	match, ambiguous := w.namedDeliveryPull(reported, false)
	if ambiguous {
		return nil, reported
	}
	repositoryID, pullID := launchAnchor(attempt)
	if match == nil || repositoryID <= 0 || pullID <= 0 ||
		w.pullFacts(match).repositoryID != repositoryID || w.pullFacts(match).pullRequestID != pullID {
		return nil, nil
	}
	return match, nil
}

func (w *TaskWorkflow) namedDeliveryPull(reported *report.ResultPullRequest, allowSameIdentity bool) (*TaskPull, bool) {
	if reported == nil {
		return nil, false
	}
	var match *TaskPull
	for pull := range w.pullObservations() {
		if pull.Number != reported.Number || !strings.EqualFold(pull.Repository, reported.Repository) {
			continue
		}
		if match != nil {
			held, other := w.pullFacts(match), w.pullFacts(pull)
			if !allowSameIdentity || held.repositoryID <= 0 || held.pullRequestID <= 0 ||
				held.repositoryID != other.repositoryID || held.pullRequestID != other.pullRequestID {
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
	for _, launch := range slices.Backward(attempt.Launches) {
		if uint64(launch.Number) == attempt.Report.Launch && launch.Placement != nil && launch.Placement.PullRequest > 0 {
			return &report.ResultPullRequest{Repository: launch.Placement.Repository, Number: launch.Placement.PullRequest}
		}
	}
	return nil
}

func (w *TaskWorkflow) InputsCurrent(a *TaskAttempt) bool {
	return w.inputsCurrent(a, false)
}

// ReportInputsCurrent checks the recorded inputs of a report against the last published scope
// during pull scope settlement. Task readiness still requires the current scope.
func (w *TaskWorkflow) ReportInputsCurrent(a *TaskAttempt) bool {
	return w.inputsCurrent(a, true)
}

func (w *TaskWorkflow) inputsCurrent(a *TaskAttempt, usePublishedScope bool) bool {
	if w.dependencies != nil && w.Plan.TaskByKey(a.TaskKey) != nil && !w.DependencyBasisCurrent(a) {
		return false
	}
	for _, edge := range a.Inputs {
		input := w.Attempt(edge.Attempt)
		if input == nil || !w.inputStillStands(input, usePublishedScope) || !w.inputsCurrent(input, usePublishedScope) {
			return false
		}
	}
	return true
}

func selectedAttempt(slot *TaskSlot, attempt *TaskAttempt) bool {
	return slot != nil && slot.Attempt == attempt.ID && !slot.Cancelled
}

func (w *TaskWorkflow) inputStillStands(input *TaskAttempt, usePublishedScope bool) bool {
	slot := w.Slot(input.TaskKey)
	fix := w.TaskResultAttempt(slot)
	if fix == nil || input.Report == nil {
		return false
	}
	if fix == input {
		if input.Delivered {
			return true
		}
		if w.byTaskKey[slot.Key].failedWhenClosed {
			return false
		}
		return input.Decision == report.TaskPass || usePublishedScope && w.testPassBeforeScopeSettlement(input)
	}
	if slot.ClosedAt != nil {
		return false
	}
	return w.reportedBefore(fix) == input && fix.FixCheck != "" && fix.Report != nil &&
		fix.Decision == report.TaskPass && input.Report.Commit != "" && input.Report.Commit == fix.Report.Commit
}

func (w *TaskWorkflow) testPassBeforeScopeSettlement(a *TaskAttempt) bool {
	if a.Decision != report.TaskWaiting || w.byAttempt[a.ID].decision != report.TaskPass ||
		a.CheckSerial == 0 || !w.testingInputsMatchPlan(a) {
		return false
	}
	launch := a.LatestLaunch()
	if launch == nil || launch.Placement == nil || uint64(launch.Number) != a.Report.Launch {
		return false
	}
	decision, serial, _ := w.testingDecision(a, launch.Placement, testedHead(a, launch.Placement), true)
	return decision == report.TaskPass && serial >= a.CheckSerial
}

// reportedBefore returns the nearest attempt before a, of a's task, that has a report, or the first
// attempt of another task on the way. It returns nil when no such attempt precedes a.
func (w *TaskWorkflow) reportedBefore(a *TaskAttempt) *TaskAttempt {
	for previous := range w.earlierAttempts(a) {
		if previous.Report != nil || previous.TaskKey != a.TaskKey {
			return previous
		}
	}
	return nil
}

// earlierAttempts yields the attempts that a follows through Previous, nearest first. An import
// can store attempts that name each other as their previous attempt, as it checks only that both
// are attempts of one task, so the walk ends at an attempt it has already passed.
func (w *TaskWorkflow) earlierAttempts(a *TaskAttempt) iter.Seq[*TaskAttempt] {
	return func(yield func(*TaskAttempt) bool) {
		passed := map[string]bool{a.ID: true}
		for previous := w.Attempt(a.Previous); previous != nil && !passed[previous.ID]; previous = w.Attempt(previous.Previous) {
			passed[previous.ID] = true
			if !yield(previous) {
				return
			}
		}
	}
}

// holdJoinedDeliveries keeps a joined delivery undelivered until its merged pull request holds the
// report of each joined input (pullHoldsJoinedInput): the gate's joined carry before the merge, or
// the post-merge proof (UnheldJoinedInputs), shows that the joined head or the protected merge
// commit holds that input's passed commit. A joined delivery delivers its inputs' work too, and
// unknown evidence is not delivery (R51). Each set of inputs is read before any delivery changes, so
// the order of the attempts changes nothing.
func (w *TaskWorkflow) holdJoinedDeliveries() {
	joined := make(map[*TaskAttempt]map[string]*TaskAttempt)
	for i := range w.Attempts {
		if a := &w.Attempts[i]; a.Delivered {
			joined[a] = w.MergeContributors(a)
		}
	}
	for a, contributors := range joined {
		pull := w.DeliveryPull(a)
		for _, input := range contributors {
			if input != a && !w.pullHoldsJoinedInput(pull, input.Report) {
				a.Delivered = false
				break
			}
		}
	}
}

func (w *TaskWorkflow) pullHoldsJoinedInput(pull *TaskPull, receipt *report.Receipt) bool {
	return w.pullHoldsReport(pull, receipt) &&
		(pull.Head == receipt.Commit || pull.State != "merged" || slices.Contains(w.pullFacts(pull).provedReceipts, receipt.ID))
}

// JoinedInputProof is one joined input whose passed commit a post-merge read must find inside the
// protected merge commit: its receipt, that commit, and the review base its launch read the commit
// from.
type JoinedInputProof struct {
	Receipt, Commit, Base string
}

// UnheldJoinedInputs returns, sorted by receipt, the joined inputs of source that its protected
// merged pull request does not hold yet (pullHoldsJoinedInput). A post-merge read of each against
// the protected merge commit, the tree that landed, lets the pull request hold them (R51: a verified
// merge can deliver another task's work). It returns nil when no post-merge proof applies: pull does
// not hold source's report and holds no merge inclusion proof of the commit source reported (as
// deriveAttempts counts delivery), source is delivered already, or the gate's joined carry owns that
// head (HasJoinedApproval, also when the gate withdrew it). A carry of source's receipt that the
// gate recorded while a check waited holds source's report, as it does for a delivery of one task,
// but not the inputs': the read here proves them. It also returns nil when an input has no standing
// pass, or no launch review base to read from: that input stays unknown, so the delivery stays held.
func (w *TaskWorkflow) UnheldJoinedInputs(source *TaskAttempt, pull *TaskPull) []JoinedInputProof {
	if source == nil || source.Delivered || source.Report == nil || pull == nil || !pull.Protected ||
		w.DeliveryMerge(pull) == "" || !w.pullHoldsReport(pull, source.Report) && !w.mergeInclusions[w.mergeInclusionOf(source, pull)] ||
		w.HasJoinedApproval(pull, source.Report.ID) {
		return nil
	}
	var proofs []JoinedInputProof
	for _, input := range w.MergeContributors(source) {
		if input == source || w.pullHoldsJoinedInput(pull, input.Report) {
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
		pull := w.DeliveryPull(a)
		_, generated := generatedTaskOf(a.TaskKey)
		a.Delivered = !generated && PlanTask(a.Definition).ProducesWork() && pull != nil && w.DeliveryMerge(pull) != "" &&
			(w.pullHoldsReport(pull, a.Report) || w.mergeInclusions[w.mergeInclusionOf(a, pull)]) && !w.JoinedDeliveryOwed(pull, a.Report)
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
		if w.reviewCheckRunOwed(a) {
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
			decision, serial, _ := w.TestingDecision(a, latest.Placement, testedHead(a, latest.Placement))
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

// TaskSourceRepository resolves the repository Dispatch requires for Take and launch.
func (w *TaskWorkflow) TaskSourceRepository(task PlanTask) string {
	if task.Repository != "" {
		return task.Repository
	}
	if opening, _ := w.TaskOpeningPull(task); opening != nil {
		return opening.Repository
	}
	if w.Repository != nil {
		return *w.Repository
	}
	return ""
}

func (w *TaskWorkflow) taskBindsRepository(task PlanTask, repo string) bool {
	return strings.EqualFold(w.TaskSourceRepository(task), repo)
}

func (w *TaskWorkflow) checkStandsAtPull(a *TaskAttempt, task PlanTask, pull *TaskPull, bound bool) bool {
	if a == nil || !a.PassStands || a.Report.Verdict == "fail" && !task.Testing() || checkedCommit(a) != pull.Head ||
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
	for i := range w.Tasks {
		slot := &w.Tasks[i]
		if w.deriveGeneratedTaskSlot(slot) {
			continue
		}
		if a := w.Attempt(slot.Attempt); a != nil {
			w.deriveHeldTaskSlot(slot, a)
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
			slot.Ready = w.Open && slot.ClosedAt == nil && !slot.Cancelled && !slot.ReleaseRequired && w.ReadyToTake(slot, *task)
		}
	}
	for i := range w.Attempts {
		a := &w.Attempts[i]
		if a.Definition.Role != "merger" && !GeneratedMerger(a.TaskKey) {
			continue
		}
		held := ""
		if work := w.HeldWork(a); work != nil {
			held = work.ID
		}
		a.HeldWork = &held
	}
}

func (w *TaskWorkflow) deriveHeldTaskSlot(slot *TaskSlot, held *TaskAttempt) {
	slot.TeamRun = held.TeamRun
	slot.LaunchReady = w.LaunchAllowed(held)
	slot.ReleaseRequired = w.RevokedByFold(held)
}

// applyNextChangeHold holds the next change while a task of the current change is unfinished. It runs
// after readSelectedDeliveryReadiness, since a task that merges on its own finishes at its delivery.
func (w *TaskWorkflow) applyNextChangeHold() {
	w.nextChangeHeld, w.nextChangeEarly = w.currentChangeUnfinished()
	for i := range w.Tasks {
		if slot := &w.Tasks[i]; w.heldForNextChange(slot) {
			slot.Ready, slot.LaunchReady = false, false
		}
	}
}

// currentChangeUnfinished reports whether a task of the current change is unfinished (R22: the next
// change does not start while any current task is unfinished, including a waiting task). The next
// change is the tasks that fix a defect recorded after delivery, and the tasks that attest or need an
// unfinished one of them, since those finish only after the fix; every other selected task is current.
// Closing a held task starts its release. The task still holds the next change until it has a result.
// A task that merges on its own finishes at its delivery, which DeliveryReady also gives work with no
// changes, and a delegated task at its child's verified close (R10).
// It also returns the next-change tasks that run while the change is held: the checks that an
// undelivered current merge waits for, with their next-change inputs, since that merge cannot finish
// before them.
func (w *TaskWorkflow) currentChangeUnfinished() (bool, map[string]bool) {
	next, open := make(map[string]bool), make(map[string]bool)
	for i := range w.Tasks {
		slot := &w.Tasks[i]
		if w.FixesDefect(slot) == "" {
			continue
		}
		next[slot.Key] = true
		if a := w.TaskResultAttempt(slot); !slot.Cancelled && (slot.ClosedAt == nil || slot.Attempt != "") && (a == nil || !a.PassStands && !a.Delivered) {
			open[slot.Key] = true
		}
	}
	for grew := len(open) > 0 && w.Plan != nil; grew; {
		grew = false
		for _, task := range w.Plan.Tasks {
			if open[task.TaskKey()] {
				continue
			}
			if slices.ContainsFunc(w.planTaskInputs(task), func(input PlanTask) bool { return open[input.TaskKey()] }) {
				next[task.TaskKey()], open[task.TaskKey()], grew = true, true, true
			}
		}
	}
	held := false
	var merging []PlanTask
	for i := range w.Tasks {
		slot := &w.Tasks[i]
		if slot.Cancelled || slot.ClosedAt != nil && slot.Attempt == "" || next[slot.Key] {
			continue
		}
		if _, generated := generatedTaskOf(slot.Key); generated {
			continue
		}
		task := w.PlanTask(slot.ID)
		if task == nil || task.TaskKey() != slot.Key || task.Role == "retro" {
			continue
		}
		if task.ChildIssue != "" {
			held = held || w.dependencies[task.TaskKey()].delegated == nil
			continue
		}
		a := w.TaskResultAttempt(slot)
		switch {
		case a != nil && (a.Delivered || slot.DeliveryReady != nil && *slot.DeliveryReady):
		case a == nil || !a.PassStands:
			held = true
		case w.SeparatelyMerges(*task):
			held, merging = true, append(merging, *task)
		}
	}
	if !held {
		return false, nil
	}
	early := make(map[string]bool)
	var add func(PlanTask)
	add = func(task PlanTask) {
		if key := task.TaskKey(); next[key] && !early[key] {
			early[key] = true
			for _, input := range w.planTaskInputs(task) {
				add(input)
			}
		}
	}
	for _, task := range merging {
		for _, check := range w.MergePlanChecks(task) {
			add(check)
		}
	}
	return true, early
}

// planTaskInputs returns the tasks of this issue's plan that the task attests or needs.
func (w *TaskWorkflow) planTaskInputs(task PlanTask) []PlanTask {
	var inputs []PlanTask
	for _, id := range append(slices.Clone(task.Attests), taskNeeds(task)...) {
		if input := w.PlanTask(id); input != nil {
			inputs = append(inputs, *input)
		}
	}
	for _, need := range task.QualifiedNeeds {
		if input := w.Plan.TaskByKey(need.TaskKey); strings.EqualFold(need.Issue, w.Issue) && input != nil {
			inputs = append(inputs, *input)
		}
	}
	return inputs
}

// heldForNextChange reports whether the next-change hold stops the slot.
func (w *TaskWorkflow) heldForNextChange(slot *TaskSlot) bool {
	return w.nextChangeHeld && w.FixesDefect(slot) != "" && !w.nextChangeEarly[slot.Key]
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
		if !w.roundInputsCurrent(round) {
			continue
		}
		shares := slices.ContainsFunc(inputs, func(in AttemptInput) bool {
			return in.Attests && slices.Contains(round.Inputs, in.Attempt)
		}) || !GeneratedRetro(key) && len(round.Failed) > 0 && w.hasRejectedInput(inputs, round.Failed)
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

func (w *TaskWorkflow) hasRejectedInput(inputs []AttemptInput, rejected []string) bool {
	seen := make(map[string]bool)
	var visit func([]AttemptInput) bool
	visit = func(inputs []AttemptInput) bool {
		for _, in := range inputs {
			if seen[in.Attempt] {
				continue
			}
			seen[in.Attempt] = true
			if slices.Contains(rejected, in.Attempt) {
				return true
			}
			if parent := w.Attempt(in.Attempt); parent != nil && visit(parent.Inputs) {
				return true
			}
		}
		return false
	}
	return visit(inputs)
}

// ProjectFailureRoundFacts exposes individual check results and the currently applicable pending CI failures.
func (w *TaskWorkflow) ProjectFailureRoundFacts() {
	for i := range w.FailureRounds {
		round := &w.FailureRounds[i]
		round.Superseded = !w.roundInputsCurrent(*round)
		for _, id := range unionTaskIDs(slices.Clone(round.Members), round.Failed) {
			if a := w.Attempt(id); a != nil {
				state := w.roundMemberState(a)
				if a.Report != nil && slices.Contains(round.Reports, a.Report.ID) {
					state.Failed = w.roundFailureTargets(*round, a)
				}
				if a.RoundState != nil {
					state.Failed = unionTaskIDs(state.Failed, a.RoundState.Failed)
				}
				state.InputsChanged = a.Current && a.Report != nil && !w.returnableAttempt(a)
				a.RoundState = &state
			}
		}
		for _, id := range round.Members {
			a := w.Attempt(id)
			if a == nil || a.FixCheck == "" || a.Report != nil || a.FailureRound != round.ID {
				continue
			}
			if launch := a.LatestLaunch(); launch == nil || launch.Session == "" {
				a.Findings = unionTaskIDs(a.Findings, w.roundFindings(*round, a.Previous))
			}
		}
	}
	for i := range w.CIFailures {
		failure := &w.CIFailures[i]
		failure.Current = w.currentCIResult(w.Attempt(failure.Source), *failure)
	}
}
