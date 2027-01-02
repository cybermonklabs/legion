package workflowstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	dispatchtext "github.com/sjawhar/envoy/internal/dispatch/text"
)

type TaskWorkflowImport struct {
	TeamRun                string                `json:"team_run,omitempty"`
	ID                     string                `json:"import_id" required:"true"`
	Plan                   TaskImportPlan        `json:"plan"`
	Attempts               []TaskImportAttempt   `json:"attempts" required:"true"`
	Stopped                []string              `json:"stopped_tasks,omitempty"`
	CompletedWithoutCommit []string              `json:"completed_without_commit,omitempty"`
	PersonWait             *TaskImportPersonWait `json:"person_wait,omitempty"`
	Waits                  []TaskImportWait      `json:"waits,omitempty"`
	Notices                []WorkflowNotice      `json:"notices,omitempty"`
}

type TaskImportPlan struct {
	model.PlanRecord
}

type TaskImportAttempt struct {
	ID      string `json:"id" required:"true"`
	Task    string `json:"task" required:"true"`
	TeamRun string `json:"team_run" required:"true"`
	Current bool   `json:"current"`
	// Result names the attempt whose accepted result the slot keeps while another attempt holds
	// custody. The daemon selects it where an earlier generation delivered the task and the open
	// generation's attempt has built nothing: the open attempt stays the slot's current attempt, so
	// its history is retained, and only when it really ends does the reader fall back to this result.
	Result            bool               `json:"result,omitempty"`
	StartedAt         *time.Time         `json:"started_at,omitempty"`
	Previous          string             `json:"previous_attempt,omitempty"`
	Inputs            []AttemptInput     `json:"inputs,omitempty"`
	Launches          []TaskImportLaunch `json:"launches,omitempty"`
	PreparedPlacement *report.Placement  `json:"prepared_placement,omitempty"`
	Report            *report.Receipt    `json:"report,omitempty"`
	Decision          string             `json:"decision,omitempty"`
	CheckSerial       int64              `json:"check_serial,omitempty"`
	PlanVersion       *int               `json:"plan_version,omitempty"`
	Role              string             `json:"role,omitempty"`
	Type              string             `json:"type,omitempty"`
	Model             string             `json:"model,omitempty"`
	LegacyTask        string             `json:"legacy_task,omitempty"`
	LegacyPlace       int                `json:"legacy_place,omitempty"`
	LegacyReviewID    int64              `json:"legacy_review_id,omitempty"`
}

type TaskImportLaunch struct {
	Number            int64             `json:"number"`
	Session           string            `json:"session,omitempty"`
	Retired           bool              `json:"retired"`
	Agent             string            `json:"agent_key,omitempty"`
	Placement         *report.Placement `json:"placement,omitempty"`
	EndResult         string            `json:"result,omitempty" enum:"checkout_mismatch"`
	ReadinessRevision int64             `json:"readiness_revision,omitempty"`
	BindingID         string            `json:"binding_id" required:"true"`
}

type TaskImportWait struct {
	ID          string    `json:"id" required:"true"`
	Attempt     string    `json:"attempt" required:"true"`
	Session     string    `json:"session" required:"true"`
	WaitingOn   string    `json:"waiting_on" required:"true"`
	WakeAt      time.Time `json:"wake_at" required:"true"`
	SourceEvent *int64    `json:"source_event_id,omitempty"`
}

type TaskImportPersonWait struct {
	ID string `json:"id" required:"true"`
	WorkflowWaitDeclaration
}

type TaskWorkflowImportReceipt struct {
	ID   string `json:"import_id"`
	Plan string `json:"plan_id"`
}

// HasTaskImport says whether issue's workflow was imported. An issue is imported once, so Import then
// writes nothing: it answers the saved receipt, or refuses another import.
func HasTaskImport(ctx context.Context, tx pgx.Tx, issue string) (imported bool, err error) {
	err = tx.QueryRow(ctx, `select exists (select 1 from workflow_task_imports where issue_key = $1)`, issue).Scan(&imported)
	return imported, err
}

const insertAttemptInputSQL = `insert into workflow_task_attempt_inputs (issue_key, attempt, input_attempt, attests) values ($1, $2::uuid, $3::uuid, $4)`

func (w *TaskWorkflow) Import(ctx context.Context, tx pgx.Tx, input TaskWorkflowImport, actor model.Actor, at time.Time) (TaskWorkflowImportReceipt, bool, error) {
	answer := TaskWorkflowImportReceipt{ID: input.ID, Plan: input.Plan.ID}
	body, err := json.Marshal(input)
	if err != nil {
		return answer, false, err
	}
	var exact bool
	err = tx.QueryRow(ctx, `select import_id = $2::uuid and contents #- '{plan,production_check_role}' = $3::jsonb
		from workflow_task_imports where issue_key = $1`, w.Issue, input.ID, body).Scan(&exact)
	switch {
	case err == nil && exact:
		return answer, false, nil
	case err == nil:
		return answer, false, ErrTaskStale
	case !errors.Is(err, pgx.ErrNoRows):
		return answer, false, err
	case w.Plan.TaskForm(), input.Plan.Issue != "" && input.Plan.Issue != w.Issue:
		return answer, false, ErrTaskStale
	}
	if slices.ContainsFunc(input.Attempts, func(a TaskImportAttempt) bool { return !w.importedLaunchesPlaced(input.Plan, a) }) {
		return answer, false, ErrTaskStale
	}
	if input.TeamRun != "" {
		team, err := uuid.Parse(input.TeamRun)
		if err != nil || team.String() != input.TeamRun || team == uuid.Nil || slices.ContainsFunc(input.Attempts, func(a TaskImportAttempt) bool {
			return a.TeamRun != input.TeamRun
		}) {
			return answer, false, ErrTaskStale
		}
	}
	var written Plan
	if input.Plan.ID != "" {
		written, err = putImportedPlan(ctx, tx, w, input.Plan, actor, at)
		if err != nil {
			return answer, false, err
		}
		if err := SyncTaskPlan(ctx, tx, w.Issue, w.Plan, &written, nil); err != nil {
			return answer, false, err
		}
	} else if len(input.Plan.Tasks) != 0 || len(input.Attempts) != 0 || input.PersonWait == nil {
		return answer, false, ErrTaskStale
	}
	bySlug := make(map[string]PlanTask, len(written.Tasks))
	for _, task := range written.Tasks {
		bySlug[task.ID] = task
	}
	for _, id := range input.Stopped {
		task, found := bySlug[id]
		if !found {
			return answer, false, ErrTaskStale
		}
		if _, err := tx.Exec(ctx, `update workflow_task_slots set closed_at = $3, release_id = gen_random_uuid()
			where issue_key = $1 and task_key = $2 and closed_at is null`, w.Issue, task.TaskKey(), at); err != nil {
			return answer, false, err
		}
	}
	completed := make(map[string]bool, len(input.CompletedWithoutCommit))
	for _, id := range input.CompletedWithoutCommit {
		task, found := bySlug[id]
		if !found || completed[id] || task.ChildIssue != "" {
			return answer, false, ErrTaskStale
		}
		closed, err := tx.Exec(ctx, `update workflow_task_slots set closed_at = $3
			where issue_key = $1 and task_key = $2 and attempt is null and result_attempt is null
				and closed_at is null and release_id is null and not cancelled`, w.Issue, task.TaskKey(), at)
		if err != nil {
			return answer, false, err
		}
		if closed.RowsAffected() != 1 {
			return answer, false, ErrTaskStale
		}
		completed[id] = true
	}
	attempts := make(map[string]TaskImportAttempt, len(input.Attempts))
	current := make(map[string]bool)
	results := make(map[string]bool)
	duties := make(map[string]string)
	for _, attempt := range input.Attempts {
		task, found := bySlug[attempt.Task]
		oldRetro := found && task.Role == generatedRetro && convertedRetroImport(input.ID, attempt)
		if !found || oldRetro {
			duty, source, err := importedRetroSource(ctx, tx, w.Issue, actor.ID, &written, input.Attempts, attempt, nil, oldRetro, true)
			if err != nil {
				return answer, false, err
			}
			if source == nil && !oldRetro {
				return answer, false, ErrTaskStale
			}
			if source != nil {
				if duties[source.ID] != "" && duties[source.ID] != attempt.Task {
					return answer, false, ErrTaskStale
				}
				duties[source.ID] = attempt.Task
			}
			if !oldRetro {
				task = PlanTask{ID: attempt.Task, BlockID: attempt.Task, Role: duty.role}
				if pull := source.Report.PullRequest; pull != nil {
					task.Repository, task.PullRequest = strings.ToLower(pull.Repository), pull.Number
				}
				if err := upsertTaskPlanSlots(ctx, tx, w.Issue, []string{task.ID}, []string{task.ID}, []string{""}, []bool{false}); err != nil {
					return answer, false, err
				}
				found = true
			}
		}
		if !found || attempt.ID == "" || attempt.TeamRun == "" || attempts[attempt.ID].ID != "" || attempt.Current && current[task.ID] {
			return answer, false, ErrTaskStale
		}
		if completed[attempt.Task] && (attempt.Current || attempt.LegacyReviewID != 0 || attempt.Report == nil ||
			slices.ContainsFunc(attempt.Launches, func(launch TaskImportLaunch) bool { return !launch.Retired })) {
			return answer, false, ErrTaskStale
		}
		// A selected result is one per task, it is not the attempt that holds custody, and it carries
		// the accepted result it stands for. Without those an import could name a slot's result for
		// work that never passed.
		if attempt.Result && (results[task.ID] || attempt.Current || attempt.Report == nil || attempt.Decision != "pass") {
			return answer, false, ErrTaskStale
		}
		if completed[attempt.Task] && attempt.Result {
			receipt := attempt.Report
			if (attempt.Role != "implementer" && attempt.Role != "joiner") ||
				receipt.Status != report.Applied || receipt.Verdict != "pass" || receipt.HandoffID == "" ||
				receipt.ReturnTo != nil || !commitid.Valid(receipt.Commit) || commitid.Zero(receipt.Commit) ||
				receipt.PullRequest == nil || receipt.PullRequest.Repository == "" || receipt.PullRequest.Number <= 0 {
				return answer, false, ErrTaskStale
			}
		}
		attempts[attempt.ID] = attempt
		current[task.ID] = current[task.ID] || attempt.Current
		results[task.ID] = results[task.ID] || attempt.Result
		version := 0
		if written.Document != nil {
			version = written.Document.Version
		}
		if attempt.PreparedPlacement != nil {
			if err := w.validateImportedPreparedPlacement(ctx, tx, task, attempt, version); err != nil {
				return answer, false, err
			}
		}
		if attempt.PlanVersion != nil {
			version = *attempt.PlanVersion
		}
		if attempt.Role != "" {
			task.Role = attempt.Role
		}
		if attempt.Type != "" {
			task.Type = attempt.Type
		}
		if attempt.Model != "" {
			task.Model = attempt.Model
		}
		if _, err := tx.Exec(ctx, `insert into workflow_task_attempts
			(issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, previous_attempt, started_at)
			values ($1, $2::uuid, $3, $4, $5::uuid, $6, $7, $8, $9, nullif($10, '')::uuid, coalesce($11::timestamptz, $12))`,
			w.Issue, attempt.ID, task.TaskKey(), task.ID, attempt.TeamRun, w.Project, written.ID, version, task, attempt.Previous, attempt.StartedAt, at); err != nil {
			return answer, false, err
		}
		if attempt.Current {
			if _, err := tx.Exec(ctx, `update workflow_task_slots set attempt = $3::uuid
				where issue_key = $1 and task_key = $2`, w.Issue, task.TaskKey(), attempt.ID); err != nil {
				return answer, false, err
			}
		}
		if attempt.Result {
			if _, err := tx.Exec(ctx, `update workflow_task_slots
				set result_attempt = $3::uuid, closed_at = case when $4 then null else closed_at end
				where issue_key = $1 and task_key = $2`, w.Issue, task.TaskKey(), attempt.ID, completed[attempt.Task]); err != nil {
				return answer, false, err
			}
		}
	}
	for _, attempt := range input.Attempts {
		if previous := attempt.Previous; previous != "" && (previous == attempt.ID || attempts[previous].Task != attempt.Task) {
			return answer, false, ErrTaskStale
		}
		for _, edge := range attempt.Inputs {
			if edge.Attempt == attempt.ID || attempts[edge.Attempt].ID == "" {
				return answer, false, ErrTaskStale
			}
			if _, err := tx.Exec(ctx, insertAttemptInputSQL, w.Issue, attempt.ID, edge.Attempt, edge.Attests); err != nil {
				return answer, false, err
			}
		}
		if err := importTaskLaunches(ctx, tx, w.Issue, actor.ID, attempt); err != nil {
			return answer, false, err
		}
		if completed[attempt.Task] {
			var active bool
			if err := tx.QueryRow(ctx, `select exists (
				select 1 from workflow_run_launches where issue_key = $1 and run_id = $2::uuid and not retired
			)`, w.Issue, attempt.ID).Scan(&active); err != nil {
				return answer, false, err
			}
			if active {
				return answer, false, ErrTaskStale
			}
		}
	}
	for _, wait := range input.Waits {
		if attempts[wait.Attempt].ID == "" || wait.ID == "" || wait.Session == "" || wait.WakeAt.IsZero() {
			return answer, false, ErrTaskStale
		}
	}
	for _, notice := range input.Notices {
		if notice.ID == "" || notice.Recipient == "" || notice.SourceID == "" || notice.OwedAt.IsZero() {
			return answer, false, ErrTaskStale
		}
	}
	if _, err := tx.Exec(ctx, `insert into workflow_task_imports (issue_key, import_id, plan_id, contents)
		values ($1, $2::uuid, nullif($3, '')::uuid, $4::jsonb)`, w.Issue, answer.ID, answer.Plan, body); err != nil {
		return answer, false, err
	}
	return answer, true, nil
}

func convertedRetroImport(importID string, attempt TaskImportAttempt) bool {
	if attempt.LegacyTask == "" || !strings.HasPrefix(attempt.Task, "converted-") {
		return false
	}
	id, err := uuid.Parse(importID)
	return err == nil && attempt.Task == "converted-"+uuid.NewSHA1(id, []byte("retro/"+attempt.LegacyTask)).String()
}

func importedRetroSource(ctx context.Context, q store.Queryer, issue, writer string, plan *Plan, attempts []TaskImportAttempt, retro TaskImportAttempt, reported *report.Receipt, old, importing bool) (generatedTask, *TaskImportAttempt, error) {
	return importedRetroSourceFrom(func(id string) (ReportRun, error) {
		return ReadReportRun(ctx, q, issue, id)
	}, writer, plan, attempts, retro, reported, old, importing)
}

func importedRetroSourceFrom(readRun func(string) (ReportRun, error), writer string, plan *Plan, attempts []TaskImportAttempt, retro TaskImportAttempt, reported *report.Receipt, old, importing bool) (generatedTask, *TaskImportAttempt, error) {
	var duty generatedTask
	var sourceID string
	if old {
		if len(retro.Inputs) != 0 {
			return duty, nil, nil
		}
	} else {
		var ok bool
		duty, ok = generatedTaskOf(retro.Task)
		if !ok || duty.role != generatedRetro || duty.key() != retro.Task || len(retro.Inputs) != 1 || retro.Inputs[0].Attests {
			return duty, nil, nil
		}
		sourceID = retro.Inputs[0].Attempt
		if sourceID == "" {
			return duty, nil, nil
		}
	}
	if retro.LegacyTask == "" || retro.LegacyPlace != 0 || retro.Role != "" || retro.Type != "" ||
		retro.Result || retro.LegacyReviewID != 0 || retro.PreparedPlacement != nil {
		return duty, nil, nil
	}
	run, err := readRun(retro.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return duty, nil, nil
	}
	if err != nil {
		return duty, nil, err
	}
	if run.Writer != writer || run.Kind != "retro" || run.Place != 0 || run.Task != retro.LegacyTask ||
		run.Generation < 1 || run.Generation > plan.Generation || !old && run.Generation != duty.generation {
		return duty, nil, nil
	}
	receipt := reported
	if supplied := retro.Report; supplied != nil {
		if supplied.Status != report.Applied || supplied.Verdict != "pass" || retro.Decision != string(report.TaskPass) {
			return duty, nil, nil
		}
		receipt = supplied
	}
	// An authenticated receipt holds the duty while application catches up.
	if (run.Ended || retro.Report != nil) && (!run.Ended || run.Result != ResultPassed ||
		receipt == nil || (receipt.Status != report.Accepted && receipt.Status != report.Applied) ||
		run.Session != "" && receipt.Session != run.Session || run.Report != "" && receipt.HandoffID != run.Report) {
		// A supplied pass waits for its own end and cannot contradict it. A missing
		// producer below only leaves the alias unproved.
		if importing && retro.Report != nil {
			return duty, nil, ErrTaskStale
		}
		return duty, nil, nil
	}
	var source *TaskImportAttempt
	var sourceEndedAt time.Time
	var ambiguous bool
	for i := range attempts {
		candidate := &attempts[i]
		if candidate.ID == retro.ID || candidate.LegacyTask != run.Task ||
			candidate.LegacyPlace <= 0 || !importedRetroHasPassingReport(candidate) {
			continue
		}
		task := plan.taskByID(candidate.Task)
		if task == nil || task.ChildIssue != "" || !plan.SeparatelyMerges(*task) || !old && task.TaskKey() != duty.serves {
			continue
		}
		work, err := readRun(candidate.ID)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return duty, nil, err
		}
		receipt := candidate.Report
		if work.Writer != run.Writer || work.Generation != run.Generation || work.Task != run.Task ||
			work.Kind != "step" || work.Place != candidate.LegacyPlace || !work.Ended || work.Result != "passed" ||
			work.Session != receipt.Session || work.ReturnedTo != nil || work.EndCommit != receipt.Commit ||
			run.StartedAt != nil && work.EndedAt.After(*run.StartedAt) {
			continue
		}
		if !importedRetroMatchesPull(run.PullRequest, receipt.PullRequest) || !importedRetroMatchesPull(work.PullRequest, receipt.PullRequest) ||
			receipt.PullRequest == nil && (task.Merges == nil || !*task.Merges) {
			continue
		}
		if source == nil || run.StartedAt != nil && sourceEndedAt.Before(*work.EndedAt) {
			source, sourceEndedAt, ambiguous = candidate, *work.EndedAt, false
			duty = generatedTask{role: generatedRetro, generation: run.Generation, serves: task.TaskKey()}
		} else if run.StartedAt == nil || sourceEndedAt.Equal(*work.EndedAt) {
			ambiguous = true
		}
	}
	if ambiguous || sourceID != "" && (source == nil || source.ID != sourceID) {
		return duty, nil, nil
	}
	return duty, source, nil
}

func importedRetroHasPassingReport(source *TaskImportAttempt) bool {
	receipt := source.Report
	return source.Decision == "pass" && receipt != nil && receipt.Status == report.Applied &&
		receipt.Verdict == "pass" && receipt.ReturnTo == nil && len(receipt.FailedTasks) == 0 &&
		commitid.Valid(receipt.Commit) && !commitid.Zero(receipt.Commit)
}

func importedRetroMatchesPull(record *StepPullRequest, pull *report.ResultPullRequest) bool {
	if record == nil {
		return pull == nil || pull.Number > 0 && pull.Repository != ""
	}
	return pull != nil && record.Number == pull.Number && strings.EqualFold(record.Repo, pull.Repository)
}

type retainedRetroDuty struct {
	generatedTask
	source string
}

func (w *TaskWorkflow) readRetainedConvertedRetros(ctx context.Context, q store.Queryer) error {
	if !slices.ContainsFunc(w.Attempts, func(a TaskAttempt) bool {
		return w.byAttempt[a.ID].imported && convertedRetroCandidate(&a)
	}) {
		return nil
	}
	var body []byte
	var writer string
	err := q.QueryRow(ctx, `select i.contents, coalesce(n.made_by->>'id', '')
		from workflow_task_imports i left join workflow_nodes n on n.kind = $2 and n.id = i.plan_id::text
		where i.issue_key = $1`, w.Issue, KindPlan).Scan(&body, &writer)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var input TaskWorkflowImport
	if err := json.Unmarshal(body, &input); err != nil {
		return err
	}
	plan := ImportedPlan(w.Issue, input.Plan)
	plan.Generation = input.Plan.Generation
	for _, retro := range input.Attempts {
		a := w.Attempt(retro.ID)
		if a == nil || a.Task != retro.Task || a.Definition.Role != generatedRetro || !convertedRetroImport(input.ID, retro) {
			continue
		}
		state := w.byAttempt[a.ID]
		state.retainedRetro = &retainedRetroDuty{}
		if writer != "" {
			var reported *report.Receipt
			if a.Decision == report.TaskPass {
				reported = a.Report
			}
			duty, source, err := importedRetroSource(ctx, q, w.Issue, writer, &plan, input.Attempts, retro, reported, true, false)
			if err != nil {
				return err
			}
			if source != nil {
				state.retainedRetro = &retainedRetroDuty{generatedTask: duty, source: source.ID}
			}
		}
		if state.retainedRetro.source == "" && a.Decision == report.TaskPass {
			a.Decision, state.decision = report.TaskStale, report.TaskStale
		}
		w.byAttempt[a.ID] = state
		if slot, found := w.byTaskKey[a.TaskKey]; found {
			slot.retainedRetro = true
			w.byTaskKey[a.TaskKey] = slot
		}
	}
	return nil
}

func (w *TaskWorkflow) validateImportedPreparedPlacement(ctx context.Context, tx pgx.Tx, task PlanTask, attempt TaskImportAttempt, version int) error {
	if !w.Open || !attempt.Current || len(attempt.Launches) != 0 || attempt.Report != nil || attempt.Decision != "" ||
		attempt.CheckSerial != 0 || attempt.LegacyReviewID != 0 || attempt.PlanVersion != nil && *attempt.PlanVersion != version ||
		!w.preparedPlacementMatches(task, attempt.PreparedPlacement) {
		return ErrTaskStale
	}
	var queued bool
	err := tx.QueryRow(ctx, `select
		exists (select from workflow_task_slots where issue_key = $1 and task_key = $2
			and attempt is null and closed_at is null and not cancelled)
		and not exists (select from workflow_run_launches where issue_key = $1 and run_id = $3::uuid)
		and not exists (select from workflow_run_reports where issue_key = $1 and run_id = $3::uuid)`,
		w.Issue, task.TaskKey(), attempt.ID).Scan(&queued)
	if err != nil {
		return err
	}
	if !queued {
		return ErrTaskStale
	}
	return nil
}

func (w *TaskWorkflow) preparedPlacementMatches(task PlanTask, place *report.Placement) bool {
	workspace, key := "issue", w.Issue
	if task.Workspace != nil && *task.Workspace != "issue" {
		workspace, key = *task.Workspace, w.Issue+"/"+task.TaskKey()
	}
	_, _, repoErr := refs.SplitGitHubRepo(place.Repository)
	return place.Workspace == workspace && place.PlaceKey == key &&
		repoErr == nil && !strings.HasSuffix(strings.ToLower(place.Repository), ".git") &&
		w.Repository != nil && strings.EqualFold(place.Repository, *w.Repository) && strings.EqualFold(place.Repository, task.Repository) &&
		place.PullRequest > 0 && place.PullRequest <= math.MaxInt32 && place.PullRequest == task.PullRequest &&
		commitid.Valid(place.Revision) && !commitid.Zero(place.Revision)
}

func (w *TaskWorkflow) importedLaunchesPlaced(plan TaskImportPlan, a TaskImportAttempt) bool {
	own := "default/" + a.Task
	if i := slices.IndexFunc(plan.Tasks, func(task report.PlanTask) bool { return task.ID == a.Task }); i >= 0 && plan.Tasks[i].BlockID != "" {
		own = plan.Tasks[i].BlockID
	}
	branch := "legion/" + w.Issue
	for _, launch := range a.Launches {
		place := launch.Placement
		if place == nil {
			continue
		}
		switch place.Workspace {
		case "issue":
			if place.PlaceKey != branch && place.PlaceKey != w.Issue && (place.PlaceKey != own || placeNamesAnotherIssue(own, w.Issue)) {
				return false
			}
		case "worktree":
			part, legion := strings.CutPrefix(place.PlaceKey, branch+".")
			rest, native := strings.CutPrefix(place.PlaceKey, w.Issue+"/")
			if (!legion || part == "") && (!native || rest == "") {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func placeNamesAnotherIssue(key, issue string) bool {
	first, _, _ := strings.Cut(key, "/")
	first, _, _ = strings.Cut(first, ".")
	return strings.HasPrefix(key, "legion/") || (!strings.EqualFold(first, issue) && dispatchtext.IsIssueKey(strings.ToUpper(first)))
}

func importedTaskDefinitions(input TaskImportPlan) []PlanTask {
	tasks := make([]PlanTask, len(input.Tasks))
	for i, task := range input.Tasks {
		tasks[i] = PlanTask{
			ID: task.ID, BlockID: task.BlockID, Steps: task.Steps, Needs: task.Needs, Attesters: task.Attesters,
			Role: task.Role, Type: task.Type, Agent: task.Agent, Model: task.Model, Attests: task.Attests,
			Workspace: task.Workspace, Merges: task.Merges, Repository: task.Repository, PullRequest: task.PullRequest,
			ChildIssue: task.ChildIssue, QualifiedNeeds: task.QualifiedNeeds, DependencyInputs: task.DependencyInputs,
			FixesDefect: task.FixesDefect, Text: task.Text, Guidance: task.Guidance, RolePrompt: task.RolePrompt,
		}
	}
	return tasks
}

// ImportedPlan is the plan of issue that input selects, before any write stores it.
func ImportedPlan(issue string, input TaskImportPlan) Plan {
	plan := Plan{Issue: issue, Tasks: importedTaskDefinitions(input)}
	if input.ArtifactID != nil && input.Version != nil {
		plan.Document = &PlanDocument{ArtifactID: *input.ArtifactID, Version: *input.Version}
	}
	return plan
}

func putImportedPlan(ctx context.Context, tx pgx.Tx, w *TaskWorkflow, input TaskImportPlan, actor model.Actor, at time.Time) (Plan, error) {
	if input.ID == "" || input.Generation < 1 || w.Plan != nil && input.Generation < w.Plan.Generation {
		return Plan{}, ErrTaskStale
	}
	plan := ImportedPlan(w.Issue, input)
	var document PlanDocument
	if plan.Document != nil {
		document = *plan.Document
	}
	written, changed, err := PutPlan(ctx, tx, PlanWrite{
		ID: input.ID, Issue: w.Issue, Group: input.PlanGroup, Generation: &input.Generation,
		Project: &w.Project, Source: &input.Source, Document: document, Tasks: plan.Tasks,
	}, actor, at)
	if err != nil {
		return Plan{}, err
	}
	if !written.TaskForm() || len(changed) == 0 {
		return Plan{}, ErrTaskStale
	}
	selected, err := NewestPlan(ctx, tx, w.Issue)
	if err == nil && (selected == nil || selected.ID != written.ID) {
		return Plan{}, ErrTaskStale
	}
	return written, err
}

func importTaskLaunches(ctx context.Context, tx pgx.Tx, issue, writer string, attempt TaskImportAttempt) error {
	for _, launch := range attempt.Launches {
		if launch.Number <= 0 || launch.BindingID == "" || launch.Placement == nil {
			return ErrTaskStale
		}
		// The signed import can confirm a new exact binding for the plural report
		// route. Leave the route of an existing binding unchanged on conflict.
		written, err := tx.Exec(ctx, `insert into workflow_run_launches
			(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, agent_key, placement, retired, durable_reports)
			values ($1, $2::uuid, $3, $2::uuid::text, 'task', 0, 1, $4, $5::uuid, $6, $7, $8, true)
			on conflict (issue_key, run_id, launch) do update set placement = excluded.placement,
			  agent_key = excluded.agent_key, retired = workflow_run_launches.retired or excluded.retired
			where workflow_run_launches.session = excluded.session and workflow_run_launches.binding_id = excluded.binding_id
			  and (workflow_run_launches.placement is null or workflow_run_launches.placement = excluded.placement)`,
			issue, attempt.ID, launch.Number, launch.Session, launch.BindingID, launch.Agent, launch.Placement, launch.Retired)
		if err != nil {
			return err
		}
		if written.RowsAffected() != 1 {
			return ErrTaskStale
		}
	}
	if attempt.Report == nil {
		return nil
	}
	receipt := attempt.Report
	if attempt.Result && (receipt.Status != report.Applied || receipt.Verdict != "pass" ||
		receipt.ReturnTo != nil || len(receipt.FailedTasks) != 0) {
		return ErrTaskStale
	}
	if receipt.ID == "" || receipt.Issue != issue || receipt.Run != attempt.ID || receipt.Launch <= 0 {
		return ErrTaskStale
	}
	launch, err := ReadRunLaunch(ctx, tx, issue, attempt.ID, int64(receipt.Launch))
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrTaskStale
	}
	if err != nil {
		return err
	}
	if launch.Session != receipt.Session {
		return ErrTaskStale
	}
	// An unselected historical report can name a pull its launch never recorded.
	hasPlacedPull := launch.Placement != nil && launch.Placement.PullRequest > 0
	if (attempt.Result || !attempt.Current && receipt.PullRequest != nil && hasPlacedPull) &&
		!importedResultPullMatches(receipt.PullRequest, launch.Placement) {
		return ErrTaskStale
	}
	if receipt.HandoffID != "" {
		var ours bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from handoffs
			where id = $1::uuid and issue_key = $2 and ($3 = '' or step_session is null or step_session = $3))`,
			receipt.HandoffID, issue, launch.Session).Scan(&ours); err != nil {
			return err
		}
		if !ours {
			return ErrTaskStale
		}
	}
	positional := receipt.Status == report.Applied && receipt.Summary == ""
	if positional && (attempt.Decision == "pass" || attempt.Decision == "fail") && attempt.Decision != receipt.Verdict {
		return ErrTaskStale
	}
	if positional || attempt.Result {
		if err := checkImportedStep(ctx, tx, writer, attempt); err != nil {
			return err
		}
	}
	existing, err := ReadRunReport(ctx, tx, issue, attempt.ID, receipt.ID)
	switch {
	case err == nil:
		if existing.Launch != receipt.Launch || existing.Status != receipt.Status ||
			existing.HandoffID != receipt.HandoffID || !existing.Facts.SameAs(receipt.Facts) {
			return ErrTaskStale
		}
		return updateImportedReportDecision(ctx, tx, existing.ID, attempt, false)
	case !errors.Is(err, pgx.ErrNoRows):
		return err
	case receipt.HandoffID == "" && receipt.Body != "" && receipt.Status != report.Historical:
		return fmt.Errorf("%w: the converted report names no handoff", ErrTaskStale)
	}
	if positional {
		standing, err := StandingRunReport(ctx, tx, issue, attempt.ID)
		switch {
		case err == nil:
			if err := checkImportedStandingReport(attempt, standing, launch); err != nil {
				return err
			}
			return updateImportedReportDecision(ctx, tx, standing.ID, attempt, true)
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
	}
	_, err = tx.Exec(ctx, `insert into workflow_run_reports
		(id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, handoff_id, state,
		 reason, historical_body, task_decision, check_serial, result_pull_request, return_to, rating, rating_reason)
		values ($1, $2, $3, $4, $5, $6, $7, coalesce($8::text[], '{}'), nullif($9, '')::uuid, $10,
		    $11, $12, $13, nullif($14, 0), $15, $16, $17, $18)`, receipt.ID, issue, attempt.ID, int64(receipt.Launch), receipt.Summary, receipt.Verdict, receipt.Commit,
		receipt.FailedTasks, receipt.HandoffID, receipt.Status, receipt.Reason, receipt.Body,
		attempt.Decision, attempt.CheckSerial, receipt.PullRequest, receipt.ReturnTo, receipt.Rating, receipt.RatingReason)
	return err
}

func checkImportedStandingReport(attempt TaskImportAttempt, standing report.Receipt, launch RunLaunch) error {
	receipt := attempt.Report
	if standing.Launch != receipt.Launch || standing.HandoffID != receipt.HandoffID || standing.Commit != receipt.Commit ||
		standing.Session != receipt.Session {
		return ErrTaskStale
	}
	// The old report could omit a verdict or a return that the positional Step decided.
	// Compare facts that both sources state, and never adopt a known failure as a pass.
	if standing.Verdict != "" && standing.Verdict != receipt.Verdict ||
		standing.ReturnTo != nil && receipt.ReturnTo != nil && *standing.ReturnTo != *receipt.ReturnTo {
		return ErrTaskStale
	}
	if receipt.Verdict == "pass" && (standing.ReturnTo != nil || receipt.ReturnTo != nil || len(standing.FailedTasks) != 0) {
		return ErrTaskStale
	}
	if saved, supplied := standing.PullRequest, receipt.PullRequest; saved != nil {
		if supplied != nil && (saved.Number != supplied.Number || !strings.EqualFold(saved.Repository, supplied.Repository) ||
			!importedPullIDsAgree(saved, supplied.RepositoryID, supplied.PullID)) {
			return ErrTaskStale
		}
		if !attempt.Current && launch.Placement != nil && launch.Placement.PullRequest > 0 && !importedResultPullMatches(saved, launch.Placement) {
			return ErrTaskStale
		}
	}
	return nil
}

func checkImportedStep(ctx context.Context, tx pgx.Tx, writer string, attempt TaskImportAttempt) error {
	receipt := attempt.Report
	// The original daemon could commit its completion and apply the receipt before
	// its terminal Step reached Dispatch. Use that independent evidence when held.
	run, err := ReadReportRun(ctx, tx, receipt.Issue, receipt.Run)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if run.Writer != writer || !run.Ended {
		return nil
	}
	if run.Session != "" && run.Session != receipt.Session ||
		run.Report != "" && run.Report != receipt.HandoffID ||
		run.EndCommit != "" && run.EndCommit != receipt.Commit ||
		run.ReturnedTo != nil && receipt.ReturnTo != nil && *run.ReturnedTo != *receipt.ReturnTo {
		return ErrTaskStale
	}
	if saved, supplied := run.PullRequest, receipt.PullRequest; saved != nil && supplied != nil &&
		(saved.Number != supplied.Number || !strings.EqualFold(saved.Repo, supplied.Repository)) {
		return ErrTaskStale
	}
	if run.Result != "" && (receipt.Verdict == "pass" && run.Result != "passed" ||
		receipt.Verdict == "fail" && run.Result != "failed") {
		return ErrTaskStale
	}
	if attempt.Result && (run.ReturnedTo != nil || run.Role != "implementer" && run.Role != "joiner") {
		return ErrTaskStale
	}
	return nil
}

func updateImportedReportDecision(ctx context.Context, tx pgx.Tx, id string, attempt TaskImportAttempt, adopt bool) error {
	written, err := tx.Exec(ctx, `update workflow_run_reports set task_decision = $2, check_serial = nullif($3, 0),
		state = case when $4 then 'applied' else state end
		where id = $1::uuid and (task_decision is null or task_decision not in ('pass', 'fail') or task_decision = $2)`,
		id, attempt.Decision, attempt.CheckSerial, adopt)
	if err != nil {
		return err
	}
	if written.RowsAffected() != 1 {
		return ErrTaskStale
	}
	return nil
}

func importedResultPullMatches(pull *report.ResultPullRequest, place *report.Placement) bool {
	if pull == nil || place == nil || pull.Number <= 0 || pull.Number != place.PullRequest ||
		!strings.EqualFold(pull.Repository, place.Repository) || !importedPullIDsAgree(pull, place.RepositoryID, place.PullID) {
		return false
	}
	_, name, reportErr := refs.SplitGitHubRepo(pull.Repository)
	_, _, launchErr := refs.SplitGitHubRepo(place.Repository)
	return reportErr == nil && launchErr == nil && !strings.HasSuffix(strings.ToLower(name), ".git")
}

func importedPullIDsAgree(pull *report.ResultPullRequest, repositoryID, pullID int64) bool {
	return (pull.RepositoryID == 0 || repositoryID == 0 || pull.RepositoryID == repositoryID) &&
		(pull.PullID == 0 || pullID == 0 || pull.PullID == pullID)
}

type TaskImportContinuation struct {
	ID         string            `json:"import_id" required:"true"`
	Plan       string            `json:"plan_id" required:"true"`
	Generation int64             `json:"generation" required:"true"`
	Start      int64             `json:"start" required:"true"`
	Attempt    TaskImportAttempt `json:"attempt" required:"true"`
}

type TaskContinuationReceipt struct {
	ID   string `json:"import_id"`
	Plan string `json:"plan_id"`
	Run  string `json:"run"`
}

func (w *TaskWorkflow) ContinueImport(ctx context.Context, tx pgx.Tx, input TaskImportContinuation, writer string) (TaskContinuationReceipt, bool, error) {
	a := input.Attempt
	answer := TaskContinuationReceipt{ID: input.ID, Plan: input.Plan, Run: a.ID}
	body, err := json.Marshal(input)
	if err != nil {
		return answer, false, err
	}
	var exact bool
	err = tx.QueryRow(ctx, `select contents = $3::jsonb from workflow_task_import_continuations
		where issue_key = $1 and run_id = $2::uuid`, w.Issue, a.ID, body).Scan(&exact)
	if err == nil {
		if !exact {
			return answer, false, ErrTaskStale
		}
		return answer, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return answer, false, err
	}
	if !w.Open || !w.Plan.TaskForm() || w.Plan.ID != input.Plan || w.Plan.Generation != input.Generation ||
		w.Plan.TextEditBaseVersion != nil || !a.Current || a.LegacyTask == "" || a.LegacyPlace <= 0 || input.Start < 1 ||
		a.StartedAt == nil || a.Previous != "" || a.Decision != "" || a.PreparedPlacement != nil ||
		a.LegacyReviewID != 0 || a.CheckSerial != 0 || len(a.Launches) != 1 || a.Launches[0].Placement == nil || w.Attempt(a.ID) != nil {
		return answer, false, ErrTaskStale
	}
	var original TaskWorkflowImport
	err = tx.QueryRow(ctx, `select contents from workflow_task_imports
		where issue_key = $1 and import_id = $2::uuid and plan_id = $3::uuid
		and ($4::text = $5::text or $4::text = 'converted-' || md5(jsonb_build_array($1::text, $6::bigint, $5::text, $7::integer)::text))`,
		w.Issue, input.ID, input.Plan, a.Task, a.LegacyTask, input.Generation, a.LegacyPlace).Scan(&original)
	if errors.Is(err, pgx.ErrNoRows) {
		return answer, false, ErrTaskStale
	}
	if err != nil {
		return answer, false, err
	}
	if !w.sameImportedPlan(original.Plan) || original.TeamRun != a.TeamRun && !slices.ContainsFunc(original.Attempts, func(earlier TaskImportAttempt) bool {
		return earlier.TeamRun == a.TeamRun
	}) {
		return answer, false, ErrTaskStale
	}
	task := w.PlanTask(a.Task)
	if task == nil || task.Role != a.Role || task.Type != a.Type || task.ChildIssue != "" || len(task.QualifiedNeeds) != 0 {
		return answer, false, ErrTaskStale
	}
	slot := w.Slot(task.TaskKey())
	if slot == nil || !slot.Ready || slot.Attempt != "" || w.byTaskKey[slot.Key].resultAttempt != "" || slot.ReleaseID != "" || slot.ClosedAt != nil || slot.Cancelled {
		return answer, false, ErrTaskStale
	}
	inputs, ready := w.CurrentInputs(*task)
	if !ready || !sameAttemptInputs(inputs, a.Inputs) {
		return answer, false, ErrTaskStale
	}
	for _, edge := range inputs {
		prior := w.Attempt(edge.Attempt)
		if prior == nil || prior.TeamRun != a.TeamRun || prior.PlanID != input.Plan || prior.TeamProject != w.Project ||
			prior.Report == nil || edge.Attests && prior.Report.Commit != a.Launches[0].Placement.Revision {
			return answer, false, ErrTaskStale
		}
	}
	if err := w.validateContinuingLaunch(ctx, tx, &input, writer); err != nil {
		return answer, false, err
	}
	a = input.Attempt
	version := 0
	if w.Plan.Document != nil {
		version = w.Plan.Document.Version
	}
	if a.PlanVersion != nil && *a.PlanVersion != version {
		return answer, false, ErrTaskStale
	}
	if _, err := tx.Exec(ctx, `insert into workflow_task_attempts
		(issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
		values ($1, $2::uuid, $3, $4, $5::uuid, $6, $7, $8, $9, $10)`,
		w.Issue, a.ID, slot.Key, task.ID, a.TeamRun, w.Project, input.Plan, version, *task, a.StartedAt); err != nil {
		return answer, false, err
	}
	for _, edge := range inputs {
		if _, err := tx.Exec(ctx, insertAttemptInputSQL, w.Issue, a.ID, edge.Attempt, edge.Attests); err != nil {
			return answer, false, err
		}
	}
	if err := importTaskLaunches(ctx, tx, w.Issue, writer, a); err != nil {
		return answer, false, err
	}
	updated, err := tx.Exec(ctx, `update workflow_task_slots set attempt = $3::uuid
		where issue_key = $1 and task_key = $2 and attempt is null and closed_at is null and not cancelled`, w.Issue, slot.Key, a.ID)
	if err != nil {
		return answer, false, err
	}
	if updated.RowsAffected() != 1 {
		return answer, false, ErrTaskStale
	}
	if _, err := tx.Exec(ctx, `insert into workflow_task_import_continuations (issue_key, run_id, contents)
		values ($1, $2::uuid, $3::jsonb)`, w.Issue, a.ID, body); err != nil {
		return answer, false, err
	}
	return answer, true, w.custodyChanged(ctx, tx, slot)
}

func (w *TaskWorkflow) sameImportedPlan(p TaskImportPlan) bool {
	if p.ID != w.Plan.ID || p.Source != w.Plan.Source || p.Generation != w.Plan.Generation || p.PlanGroup != w.Plan.Group || len(p.Tasks) != len(w.Plan.Tasks) {
		return false
	}
	if w.Plan.Document == nil {
		if p.Version != nil || p.ArtifactID != nil {
			return false
		}
	} else if p.Version == nil || p.ArtifactID == nil || *p.Version != w.Plan.Document.Version || *p.ArtifactID != w.Plan.Document.ArtifactID {
		return false
	}
	return reflect.DeepEqual(importedTaskDefinitions(p), w.Plan.Tasks)
}

func (w *TaskWorkflow) validateContinuingLaunch(ctx context.Context, tx pgx.Tx, input *TaskImportContinuation, writer string) error {
	a := &input.Attempt
	launch := a.Launches[0]
	if launch.Number < 1 || launch.Agent == "" || launch.Session == "" || launch.Retired || launch.EndResult != "" ||
		launch.ReadinessRevision != 0 || launch.Placement == nil || launch.Placement.PlaceKey == "" {
		return ErrTaskStale
	}
	run, err := ReadReportRun(ctx, tx, w.Issue, a.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrTaskStale
	}
	if err != nil {
		return err
	}
	if run.Writer != writer || run.Generation != input.Generation || run.Task != a.LegacyTask || run.Place != a.LegacyPlace ||
		run.Kind != "step" || run.Role != a.Role || run.Type != a.Type || run.Agent != launch.Agent || run.Ended != (a.Report != nil) ||
		run.StartedAt == nil || run.StartedAt.UnixMicro() != a.StartedAt.UnixMicro() || run.StartOrdinal != nil && *run.StartOrdinal != input.Start ||
		run.Session != "" && run.Session != launch.Session || run.StartCommit != "" && run.StartCommit != launch.Placement.Revision ||
		run.PullRequest != nil && (run.PullRequest.Number != launch.Placement.PullRequest || !strings.EqualFold(run.PullRequest.Repo, launch.Placement.Repository)) {
		return ErrTaskStale
	}
	place := launch.Placement
	branch := "legion/" + w.Issue
	if place.Workspace == "issue" && place.PlaceKey != branch ||
		place.Workspace == "worktree" && place.PlaceKey != branch+"."+a.LegacyTask ||
		place.Workspace != "worktree" && place.Workspace != "issue" ||
		w.Repository != nil && place.Repository != "" && !strings.EqualFold(*w.Repository, place.Repository) {
		return ErrTaskStale
	}
	key := fmt.Sprintf("%s/%d/%s/step/%d/%d", w.Issue, input.Generation, a.LegacyTask, a.LegacyPlace, input.Start)
	id := uuid.NewSHA1(uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record")), []byte(key))
	if id.String() != a.ID {
		return ErrTaskStale
	}
	blocked, err := run.SupersededOrUnresolved(ctx, tx, input.Start)
	if err != nil {
		return err
	}
	if blocked {
		return ErrTaskStale
	}
	sealed, err := RunLaunchSealed(ctx, tx, w.Issue, a.ID, launch.Number)
	if err != nil {
		return err
	}
	if sealed {
		return ErrTaskStale
	}
	if a.Report != nil {
		if err := confirmEndedTester(ctx, tx, run, a, id); err != nil {
			return err
		}
	} else if run.Result != "" {
		return ErrTaskStale
	}
	kept, err := StandingRunReport(ctx, tx, w.Issue, a.ID)
	if err == nil {
		if a.Report == nil || !kept.ForLaunch(w.Issue, a.ID, uint64(launch.Number), launch.Session) ||
			kept.HandoffID != a.Report.HandoffID || kept.Commit != a.Report.Commit || kept.Verdict != a.Report.Verdict || kept.Body != a.Report.Body {
			return ErrTaskStale
		}
		a.Report = &kept
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	latest, err := run.LatestLaunch(ctx, tx)
	if errors.Is(err, pgx.ErrNoRows) {
		if uuid.NewSHA1(id, []byte(fmt.Sprintf("launch/%d", launch.Number))).String() != launch.BindingID {
			return ErrTaskStale
		}
		return nil
	}
	if err != nil {
		return err
	}
	if latest.Run != a.ID || latest.Number != launch.Number || latest.Start != input.Start || latest.Retired ||
		latest.Session != launch.Session || latest.BindingID != launch.BindingID || latest.Placement != nil {
		return ErrTaskStale
	}
	return nil
}

func confirmEndedTester(ctx context.Context, tx pgx.Tx, run ReportRun, a *TaskImportAttempt, id uuid.UUID) error {
	launch, r := a.Launches[0], a.Report
	verdict := "pass"
	if run.Result == "failed" {
		verdict = "fail"
	} else if run.Result != "passed" {
		return ErrTaskStale
	}
	if a.Type != "testing" || !r.ForLaunch(run.Issue, run.ID, uint64(launch.Number), launch.Session) ||
		r.ID != uuid.NewSHA1(id, []byte("settled report")).String() || r.Status != report.Applied || r.Verdict != verdict ||
		r.HandoffID == "" || r.HandoffID != run.Report || r.HandoffVersion < 1 || run.Session != launch.Session ||
		r.Commit == "" || r.Commit != run.EndCommit || r.Commit != launch.Placement.Revision ||
		!reflect.DeepEqual(r.ReturnTo, run.ReturnedTo) || r.Reason != "" || len(r.FailedTasks) != 0 || r.Rating != nil || r.RatingReason != nil || r.PullRequest != nil {
		return ErrTaskStale
	}
	var matching bool
	err := tx.QueryRow(ctx, `select exists (select from handoffs where issue_key = $1 and id = $2::uuid and version = $3
		and phase = 'test' and body = $4 and (step_session is null or step_session = $5))`,
		run.Issue, r.HandoffID, r.HandoffVersion, r.Body, launch.Session).Scan(&matching)
	if err != nil {
		return err
	}
	if !matching {
		return ErrTaskStale
	}
	return nil
}
