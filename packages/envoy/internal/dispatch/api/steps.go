package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type stepIdentityInput struct {
	Actor      *model.Actor `json:"actor"`
	Task       *string      `json:"task"`
	Step       *int         `json:"step"`
	Kind       *string      `json:"kind" enum:"step,retro,merge"`
	Role       *string      `json:"role"`
	Type       *string      `json:"type"`
	Agent      *string      `json:"agent"`
	Generation *int64       `json:"generation"`
}

func (input stepIdentityInput) identityWrite() workflowstore.StepWrite {
	return workflowstore.StepWrite{
		Task: input.Task, Kind: input.Kind, Role: input.Role, Type: input.Type, Agent: input.Agent,
		Generation: input.Generation, Place: input.Step,
	}
}

type stepRecordInput struct {
	stepIdentityInput
	Session     *string            `json:"session"`
	Model       *string            `json:"model"`
	SetModel    *string            `json:"set_model"`
	Profile     *string            `json:"profile"`
	Answers     *[]stepAnswerInput `json:"answers"`
	StartedAt   *time.Time         `json:"started_at"`
	EndedAt     *time.Time         `json:"ended_at"`
	Result      *string            `json:"result" enum:"passed,failed,stopped"`
	ReturnedTo  *int               `json:"returned_to"`
	Report      *string            `json:"report"`
	Repo        *string            `json:"repo"`
	PullRequest *int               `json:"pull_request"`
}

type stepWriteInput struct {
	stepRecordInput
	EndCommit    *string `json:"end_commit"`
	StartOrdinal *int64  `json:"start_ordinal" minimum:"1"`
}

type stepAnswerInput struct {
	Model string `json:"model" required:"true"`
	Calls int64  `json:"calls" required:"true"`
}

func (input stepRecordInput) write() workflowstore.StepWrite {
	write := input.identityWrite()
	write.Session, write.Model, write.SetModel, write.Profile = input.Session, input.Model, input.SetModel, input.Profile
	write.Result, write.Report, write.ReturnedTo = input.Result, input.Report, input.ReturnedTo
	write.StartedAt, write.EndedAt = input.StartedAt, input.EndedAt
	if input.Answers != nil {
		answers := make([]workflowstore.StepAnswer, len(*input.Answers))
		for index, answer := range *input.Answers {
			answers[index] = workflowstore.StepAnswer(answer)
		}
		write.Answers = &answers
	}
	if repo := deref(input.Repo); repo != "" || input.PullRequest != nil {
		pulled := workflowstore.StepPullRequest{Repo: repo}
		if input.PullRequest != nil {
			pulled.Number = *input.PullRequest
		}
		write.PullRequest = &pulled
	}
	return write
}

type stepRatingInput struct {
	stepRecordInput
	Rating       *int    `json:"rating" required:"true"`
	RatingReason *string `json:"rating_reason" required:"true"`
}

type stepExperimentInput struct {
	stepRecordInput
	Experiment *string `json:"experiment" required:"true"`
	Variant    *string `json:"variant" required:"true"`
}

type stepCommitsInput struct {
	stepIdentityInput
	StartCommit *string `json:"start_commit"`
	EndCommit   *string `json:"end_commit"`
	FixCheck    *string `json:"fix_check"`
}

func (s *server) putIssueStep(w http.ResponseWriter, r *http.Request) {
	var input stepWriteInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.putIssueStepFrom(w, r, input, apicode.StepInput, nil)
}

func (s *server) putIssueStepFrom(w http.ResponseWriter, r *http.Request, input stepWriteInput, unmade apicode.Code, unchanged func(workflowstore.StepRead) bool) {
	actor, key, assignee, ok := s.requireStepWriter(w, r, input.Actor)
	if !ok {
		return
	}
	write := input.write()
	write.StartOrdinal = input.StartOrdinal
	if assignee {
		write.EndCommit = input.EndCommit
	}
	s.writeIssueStep(w, r, write, actor, key, assignee, unmade, unchanged)
}

func (s *server) putIssueStepRating(w http.ResponseWriter, r *http.Request) {
	var input stepRatingInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.putIssueStepRatingFrom(w, r, input, apicode.StepInput, nil)
}

func (s *server) putIssueStepRatingFrom(w http.ResponseWriter, r *http.Request, input stepRatingInput, unmade apicode.Code, unchanged func(workflowstore.StepRead) bool) {
	actor, key, ok := s.requireIssueDaemon(w, r, input.Actor, "a step record")
	if !ok {
		return
	}
	if input.Rating == nil {
		writeError(w, r, apicode.StepInput, fmt.Sprintf(
			"rating is required: the rating route writes a retro's rating, %d to %d, with its rating_reason", contracts.PlanRatingLeast, contracts.PlanRatingMost))
		return
	}
	write := input.write()
	write.Rating = &workflowstore.StepRating{Rating: *input.Rating}
	if input.RatingReason != nil {
		write.Rating.Reason = pmdoc.LineFeeds(*input.RatingReason)
	}
	s.writeIssueStep(w, r, write, actor, key, false, unmade, unchanged)
}

func (s *server) putIssueStepExperiment(w http.ResponseWriter, r *http.Request) {
	var input stepExperimentInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.putIssueStepExperimentFrom(w, r, input, apicode.StepInput, nil)
}

func (s *server) putIssueStepExperimentFrom(w http.ResponseWriter, r *http.Request, input stepExperimentInput, unmade apicode.Code, unchanged func(workflowstore.StepRead) bool) {
	actor, key, ok := s.requireIssueDaemon(w, r, input.Actor, "a step record")
	if !ok {
		return
	}
	if input.Experiment == nil && input.Variant == nil {
		writeError(w, r, apicode.StepInput,
			"experiment and variant are required: the experiment route writes the experiment and the variant of the run's issue")
		return
	}
	write := input.write()
	write.Experiment = &workflowstore.StepExperiment{}
	if input.Experiment != nil {
		write.Experiment.Experiment = *input.Experiment
	}
	if input.Variant != nil {
		write.Experiment.Variant = *input.Variant
	}
	s.writeIssueStep(w, r, write, actor, key, false, unmade, unchanged)
}

func (s *server) putIssueStepCommits(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	input := v2Body[stepCommitsInput](r)
	actor, key, assignee, ok := s.requireStepWriter(w, r, input.Actor)
	if !ok {
		return
	}
	if input.FixCheck != nil {
		warnOfALoneCR(r, "fix_check", *input.FixCheck)
	}
	write := input.identityWrite()
	write.StartCommit, write.EndCommit, write.FixCheck = input.StartCommit, input.EndCommit, input.FixCheck
	unchanged := func(stored workflowstore.StepRead) bool {
		return putChangesNothing(input, commitsHeld(input, stored), noSetterRecorded, "")
	}
	s.writeIssueStep(w, r, write, actor, key, assignee, apicode.StepNotFound, unchanged)
}

func (s *server) writeIssueStep(w http.ResponseWriter, r *http.Request, write workflowstore.StepWrite, actor model.Actor, key string, assignee bool, unmade apicode.Code, unchanged func(workflowstore.StepRead) bool) {
	if unchanged != nil && !assignee {
		if id, err := uuid.Parse(r.PathValue("id")); err == nil {
			steps, err := workflowstore.IssueSteps(r.Context(), s.deps.Store.Pool, key)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			index := slices.IndexFunc(steps, func(step workflowstore.StepRead) bool { return step.ID == id.String() })
			if index >= 0 && unchanged(steps[index]) {
				WriteJSON(w, http.StatusOK, steps[index].Record())
				return
			}
		}
	}

	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	project, ok := s.lockRecordedIssue(w, r, tx, key)
	if !ok {
		return
	}
	write.ID, write.Issue, write.Project = r.PathValue("id"), key, &project
	put := workflowstore.PutStep
	if assignee {
		if err := refuseAllButTheAssignee(r.Context(), tx, key, actor); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		put = workflowstore.PutOwnAcceptance
	}
	written, set, err := put(r.Context(), tx, write, actor, time.Now())
	switch {
	case errors.Is(err, workflowstore.ErrStepUnmade):
		writeError(w, r, unmade, err.Error())
		return
	case errors.Is(err, workflowstore.ErrStepInput):
		writeError(w, r, apicode.StepInput, err.Error())
		return
	case errors.Is(err, workflowstore.ErrStepOtherIssue):
		writeError(w, r, apicode.StepOtherIssue, err.Error())
		return
	case errors.Is(err, workflowstore.ErrStepOtherWriter):
		writeError(w, r, apicode.StepWriter, err.Error()+"; otherwise "+issueDaemonText("a step record", key))
		return
	case err != nil:
		s.writeHandlerError(w, r, err)
		return
	}
	steps, err := workflowstore.IssueSteps(r.Context(), tx, key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	index := slices.IndexFunc(steps, func(step workflowstore.StepRead) bool { return step.ID == written.ID })
	if index < 0 {
		s.writeHandlerError(w, r, fmt.Errorf("the read of %s does not list step %s, which this write holds", key, written.ID))
		return
	}
	record := steps[index].Record()
	s.commitRecordWrite(w, r, tx, nil, actor, set, model.StepRecordedEventType, func(changed []string) any {
		return model.StepRecordedEventPayload{StepRecord: record, Changed: changed}
	}, record)
}

func (s *server) commitRecordWrite(w http.ResponseWriter, r *http.Request, tx pgx.Tx, issue *string, actor model.Actor, set []string, eventType string, payloadOf func(changed []string) any, record any) {
	changed := workflowstore.RecordFields(set)
	var appended []model.Event
	if len(changed) > 0 {
		event, err := s.appendEvent(r.Context(), tx, model.Event{IssueKey: issue, Type: eventType, Actor: actor, Payload: payloadOf(changed)})
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		appended = append(appended, event)
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), appended...)
	WriteJSON(w, http.StatusOK, record)
}

func (s *server) requireIssueDaemon(w http.ResponseWriter, r *http.Request, supplied *model.Actor, record string) (model.Actor, string, bool) {
	actor, ok := s.requireActor(w, r, supplied)
	if !ok {
		return model.Actor{}, "", false
	}
	key := r.PathValue("key")
	if !s.isIssueDaemon(r, actor, key) {
		writeError(w, r, apicode.StepWriter, "only "+issueDaemonText(record, key))
		return model.Actor{}, "", false
	}
	return actor, key, true
}

func issueDaemonText(record, key string) string {
	return fmt.Sprintf(
		"a Legion daemon writes %s of %s: the session %s, on a credential that acts for no person or on the daemon's own broker token, which holds %s and proves that session, or the session legion-daemon:<P> of another project's daemon whose broker token holds %s, names P and proves that session",
		record, key, legionDaemonSessionOf(key), model.ScopeLegionStatus, model.ScopeLegionStatus)
}

const stepAssigneeText = "A credential that acts for a person, a sign-in, a personal agent token or a broker token " +
	"that holds person, writes only a run of role acceptance and kind step, and only as the issue's assignee, on " +
	"any issue, Legion's included: the run records that person as its maker, with the session the credential " +
	"acted through, and the person writes only a run it made. Its id is a random (version 4) uuid, or its " +
	"acceptance id: the version 5 uuid, in the namespace defc261e-1c99-5eb3-8b55-0df00d117e45, of the name " +
	"<issue>/<repo>/<pull_request>/<end_commit> of the record's own values, so the write that makes it names its " +
	"repo, pull_request and end_commit; any other id is 400 STEP_INPUT. It states only its task, step, kind, " +
	"role, generation, started_at, ended_at, result, repo, pull_request, start_commit and end_commit. The " +
	"issue's claim confers nothing. The merge bot's gate can count such a run only on a non-Legion pull " +
	"request. A pull request is Legion if it uses its issue's Legion branch or a record from a proven " +
	"Legion daemon session for the issue names it. Another person, an issue with no assignee, a run " +
	"another writer made, a run of another role or kind, any other field and any other route of the " +
	"run are 403 STEP_WRITER, even where the body changes nothing the run holds. "

func (s *server) requireStepWriter(w http.ResponseWriter, r *http.Request, supplied *model.Actor) (actor model.Actor, key string, assignee, ok bool) {
	key = r.PathValue("key")
	if s.callerHoldsScope(r, model.ScopePerson) {
		person, ok := s.actingPerson(w, r)
		if ok {
			person, ok = actSessionFromBody(w, r, person, supplied)
		}
		return person, key, true, ok
	}
	actor, ok = s.requireActor(w, r, supplied)
	if !ok {
		return model.Actor{}, "", false, false
	}
	if !s.isIssueDaemon(r, actor, key) {
		writeError(w, r, apicode.StepWriter, fmt.Sprintf(
			"only %s; or, for a run of role %s alone, the issue's assignee, on a credential that holds the %s scope",
			issueDaemonText("a step record", key), workflowstore.RoleAcceptance, model.ScopePerson))
		return model.Actor{}, "", false, false
	}
	return actor, key, false, true
}

// refuseAllButTheAssignee refuses a person's acceptance (requireStepWriter) of the issue key unless
func refuseAllButTheAssignee(ctx context.Context, tx pgx.Tx, key string, actor model.Actor) error {
	var assignee *string
	if err := tx.QueryRow(ctx, `select assignee from issues where key = $1`, key).Scan(&assignee); err != nil {
		return fmt.Errorf("read the assignee of %s: %w", key, err)
	}
	if assignee == nil || model.CanonicalLogin(*assignee) != actor.ID {
		held := "no assignee"
		if assignee != nil {
			held = "the assignee " + *assignee
		}
		return errorf(apicode.StepWriter,
			"a person records an acceptance only of an issue it is the assignee of, and %s has %s; %s is not that person; otherwise %s",
			key, held, actor.ID, issueDaemonText("a step record", key))
	}
	return nil
}

func (s *server) lockRecordedIssue(w http.ResponseWriter, r *http.Request, tx pgx.Tx, key string) (string, bool) {
	if err := store.LockOwnersShared(r.Context(), tx, store.IssueOwner(key)); err != nil {
		s.writeHandlerError(w, r, err)
		return "", false
	}
	var project string
	if err := tx.QueryRow(r.Context(), `
		select project_key from issues where key = $1
	`, key).Scan(&project); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, r, apicode.IssueNotFound, fmt.Sprintf("no issue %s", key))
			return "", false
		}
		s.writeHandlerError(w, r, err)
		return "", false
	}
	return project, true
}

type IssueSteps struct {
	model.IssueSteps
	TaskWorkflow *IssueTaskView     `json:"task_workflow,omitempty"`
	Planning     *IssuePlanningView `json:"planning,omitempty"`
}

type IssuePlanningView struct {
	Slot     workflowstore.TaskViewSlot      `json:"slot"`
	Attempts []workflowstore.TaskViewAttempt `json:"attempts" nullable:"false"`
}

type IssueTaskView struct {
	workflowstore.TaskView
	Plan     model.PlanRecord     `json:"plan"`
	Parent   *IssueTaskReference  `json:"parent"`
	Children []IssueTaskChildView `json:"children" nullable:"false"`
}

type IssueTaskReference struct {
	Issue   string `json:"issue"`
	TaskKey string `json:"task_key"`
}

type IssueTaskChildView struct {
	workflowstore.TaskViewIssueState
	TaskKey  string             `json:"task_key"`
	Labeled  bool               `json:"labeled"`
	Workflow *IssueTaskView     `json:"workflow"`
	Planning *IssuePlanningView `json:"planning,omitempty"`
}

func (s *server) readIssueSteps(ctx context.Context, key string, includeWorkflow bool) (answer IssueSteps, err error) {
	pool, err := s.readyPool()
	if err != nil {
		return answer, err
	}
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		steps, err := workflowstore.IssueSteps(ctx, tx, key)
		if err != nil {
			return err
		}
		if len(steps) == 0 {
			var held bool
			if err := tx.QueryRow(ctx, `select exists(select 1 from issues where key = $1)`, key).Scan(&held); err != nil {
				return err
			}
			if !held {
				return pgx.ErrNoRows
			}
		}
		plans, err := workflowstore.IssuesPlans(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		versions := plans[key].Versions
		if includeWorkflow {
			answer.TaskWorkflow, answer.Planning, err = issueTaskView(ctx, tx, key, versions)
			if err != nil {
				return err
			}
		}
		if len(versions) > 0 {
			selected := &versions[len(versions)-1].Plan
			if answer.TaskWorkflow != nil {
				*selected = *answer.TaskWorkflow.TaskView.Plan
			} else if err := redactStepsTaskReferences(ctx, tx, &workflowstore.TaskView{Plan: selected}); err != nil {
				return err
			}
		}
		answer.IssueSteps = issueStepTasks(key, versions, steps)
		return nil
	})
	return answer, err
}

func issueTaskView(ctx context.Context, tx pgx.Tx, key string, versions []workflowstore.MadePlan) (*IssueTaskView, *IssuePlanningView, error) {
	if len(versions) == 0 || !versions[len(versions)-1].Plan.TaskForm() {
		recorded, err := taskPlanHasCustody(ctx, tx, key)
		if err != nil || !recorded {
			return nil, nil, err
		}
	}
	workflow, facts, err := readTaskWorkflowState(ctx, tx, key)
	if err != nil {
		return nil, nil, err
	}
	taskView, err := workflowstore.ReadTaskView(ctx, tx, workflow, versions)
	if err != nil {
		return nil, nil, err
	}
	if err := redactStepsTaskReferences(ctx, tx, taskView); err != nil {
		return nil, nil, err
	}
	var planning *IssuePlanningView
	if taskView.PlanCustody != nil {
		var attempts []workflowstore.TaskViewAttempt
		for _, attempt := range taskView.Attempts {
			if attempt.TaskKey == workflowstore.PlanningTaskKey {
				attempts = append(attempts, attempt)
			}
		}
		if len(attempts) != 0 {
			planning = &IssuePlanningView{Slot: *taskView.PlanCustody, Attempts: attempts}
		}
	}
	if !workflow.Plan.TaskForm() {
		return nil, planning, nil
	}
	childKeys := make([]string, 0, len(facts.Children))
	for _, child := range facts.Children {
		childKeys = append(childKeys, child.Issue)
		if task := taskView.Plan.TaskByKey(child.TaskKey); task != nil {
			task.ChildIssue = child.Issue
		}
	}
	answer := &IssueTaskView{
		TaskView: *taskView, Plan: planRecord(*taskView.Plan), Children: make([]IssueTaskChildView, 0, len(childKeys)),
	}
	if facts.Parent != nil {
		answer.Parent = &IssueTaskReference{Issue: facts.Parent.Issue, TaskKey: facts.Parent.TaskKey}
	}
	if len(childKeys) == 0 {
		return answer, planning, nil
	}
	plans, err := workflowstore.IssuesPlans(ctx, tx, childKeys)
	if err != nil {
		return nil, nil, err
	}
	for _, binding := range facts.Children {
		childVersions := plans[binding.Issue].Versions
		child, childPlanning, err := issueTaskView(ctx, tx, binding.Issue, childVersions)
		if err != nil {
			return nil, nil, err
		}
		answer.Children = append(answer.Children, IssueTaskChildView{
			TaskViewIssueState: workflowstore.TaskViewIssueState(binding.TaskChild), TaskKey: binding.TaskKey,
			Labeled: binding.Labeled, Workflow: child, Planning: childPlanning,
		})
	}
	return answer, planning, nil
}

func stepTaskNeedIssue(reference string) string {
	if !workflowstore.IsQualifiedNeed(reference) {
		return ""
	}
	ref, ok := text.LocateSpan(reference, text.Origins{}, false)
	if !ok || ref.Kind != "issue" && (ref.Kind != "block" || ref.Item != "") {
		return ""
	}
	return ref.IssueKey
}

func redactStepsTaskReferences(ctx context.Context, tx pgx.Tx, view *workflowstore.TaskView) error {
	tasks := make([]*workflowstore.PlanTask, 0, len(view.Attempts))
	var named []string
	if view.Plan != nil {
		for index := range view.Plan.Tasks {
			tasks = append(tasks, &view.Plan.Tasks[index])
		}
	}
	for index := range view.Attempts {
		attempt := &view.Attempts[index]
		tasks = append(tasks, &attempt.Definition)
		if attempt.TeamIssue != "" {
			named = append(named, attempt.TeamIssue)
		}
	}
	addEvidenceIssues := func(inputs []workflowstore.TaskDependencyResult) {
		for _, input := range inputs {
			named = append(named, input.Issue)
		}
	}
	for _, task := range tasks {
		task.ChildIssue = ""
		named = appendPlanTaskIssueKeys(named, *task)
	}
	for _, slot := range view.Tasks {
		addEvidenceIssues(slot.DependencyInputs)
	}
	hidden, err := hiddenIssueKeys(ctx, tx, named)
	if err != nil {
		return err
	}
	hiddenEvidence := func(input workflowstore.TaskDependencyResult) bool {
		return input.Issue == "" || hidden[input.Issue]
	}
	for _, task := range tasks {
		redactPlanTaskReferences(task, hidden)
	}
	seesProject := projectSeen(ctx)
	hiddenCustody := make(map[string]bool)
	for index := range view.Attempts {
		attempt := &view.Attempts[index]
		if hidden[attempt.TeamIssue] || !seesProject(attempt.TeamProject) {
			hiddenCustody[attempt.ID] = true
			attempt.TeamIssue, attempt.TeamProject, attempt.TeamRun = "", "", ""
		}
	}
	redactSlot := func(slot *workflowstore.TaskViewSlot) {
		slot.DependencyInputs = slices.DeleteFunc(slices.Clone(slot.DependencyInputs), hiddenEvidence)
		if hiddenCustody[slot.Attempt] || !seesProject(slot.TeamProject) {
			slot.TeamProject, slot.TeamRun = "", ""
		}
	}
	for index := range view.Tasks {
		redactSlot(&view.Tasks[index])
	}
	if view.PlanCustody != nil {
		redactSlot(view.PlanCustody)
	}
	for index := range view.Grants {
		grant := &view.Grants[index]
		if hiddenCustody[grant.Attempt] || !seesProject(grant.TeamProject) {
			grant.TeamProject, grant.TeamRun, grant.RequestID = "", "", ""
		}
	}
	return nil
}

func appendPlanTaskIssueKeys(keys []string, task workflowstore.PlanTask) []string {
	if task.ChildIssue != "" {
		keys = append(keys, task.ChildIssue)
	}
	if task.Needs != nil {
		for _, reference := range *task.Needs {
			if issue := stepTaskNeedIssue(reference); issue != "" {
				keys = append(keys, issue)
			}
		}
	}
	for _, need := range task.QualifiedNeeds {
		keys = append(keys, need.Issue)
	}
	for _, input := range task.DependencyInputs {
		keys = append(keys, input.Issue)
	}
	return keys
}

func redactPlanTaskReferences(task *workflowstore.PlanTask, hidden map[string]bool) {
	if hidden[task.ChildIssue] {
		task.ChildIssue = ""
	}
	task.QualifiedNeeds = slices.DeleteFunc(slices.Clone(task.QualifiedNeeds), func(need workflowstore.TaskNeed) bool {
		return need.Issue == "" || stepTaskNeedIssue(need.Reference) != need.Issue || hidden[need.Issue]
	})
	task.DependencyInputs = slices.DeleteFunc(slices.Clone(task.DependencyInputs), func(input workflowstore.TaskDependencyResult) bool {
		return input.Issue == "" || hidden[input.Issue]
	})
	if task.Needs != nil {
		needs := slices.DeleteFunc(slices.Clone(*task.Needs), func(reference string) bool {
			if !workflowstore.IsQualifiedNeed(reference) {
				return false
			}
			issue := stepTaskNeedIssue(reference)
			return issue == "" || hidden[issue]
		})
		task.Needs = &needs
	}
}

func (s *server) listIssueSteps(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	project, _ := s.callerProject(r)
	answer, err := s.readIssueSteps(taskDependencyContext(r.Context(), project), r.PathValue("key"), true)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) readIssueStepsV2(w http.ResponseWriter, r *http.Request) (IssueSteps, bool) {
	key := r.PathValue("key")
	if !s.requireAuthenticated(w, r) || !s.requireIssueV2(w, r, key) {
		return IssueSteps{}, false
	}
	answer, err := s.readIssueSteps(r.Context(), key, false)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return IssueSteps{}, false
	}
	return answer, true
}

func (s *server) listIssueStepsV2(w http.ResponseWriter, r *http.Request) {
	query := v2Query[issueStepsV2Query](r)
	var shape readShape
	shape.page(query.pageQuery)
	noteReadShape(r.Context(), shape)
	answer, ok := s.readIssueStepsV2(w, r)
	if !ok {
		return
	}
	var records []model.StepRecord
	for _, task := range answer.Tasks {
		records = append(records, task.Steps...)
	}
	WriteJSON(w, http.StatusOK, pageOf(records, query.pageQuery))
}

func (s *server) listIssueStepTasksV2(w http.ResponseWriter, r *http.Request) {
	answer, ok := s.readIssueStepsV2(w, r)
	if !ok {
		return
	}
	query := v2Query[issueStepTasksV2Query](r)
	WriteJSON(w, http.StatusOK, pageOf(answer.Tasks, query.pageQuery))
}

func issueStepTasks(issue string, plans []workflowstore.MadePlan, steps []workflowstore.StepRead) model.IssueSteps {
	read := model.IssueSteps{Issue: issue, Tasks: []model.StepTask{}}
	tasks := map[string]int{}
	var plan *workflowstore.Plan
	if len(plans) > 0 {
		plan = &plans[len(plans)-1].Plan
	}
	if plan != nil {
		type stepOf struct {
			task string
			step int
			role string
		}
		newest := map[stepOf]string{}
		for _, step := range steps {
			if step.Generation == plan.Generation && step.Kind == workflowstore.StepKindStep {
				newest[stepOf{step.Task, step.Place, step.Role}] = step.Result
			}
		}
		document := stepPlanDocument(plan.Document)
		for _, task := range plan.Tasks {
			tasks[task.ID] = len(read.Tasks)
			planned := model.StepTask{Task: task.ID, Document: document, Planned: make([]model.PlannedStep, 0, len(task.Steps)), Steps: []model.StepRecord{}}
			for _, word := range task.Steps {
				for _, name := range workflowstore.JoinedSteps(word) {
					place := len(planned.Planned) + 1
					role, _, _ := strings.Cut(name, ":")
					state := contracts.PlannedStepNotStarted
					if result, ran := newest[stepOf{task.ID, place, role}]; ran {
						state = cmp.Or(result, contracts.PlannedStepRunning)
					}
					planned.Planned = append(planned.Planned, model.PlannedStep{Step: place, Name: name, State: state})
				}
			}
			if task.Needs != nil {
				needs := append([]string{}, (*task.Needs)...)
				planned.Needs = &needs
			}
			read.Tasks = append(read.Tasks, planned)
		}
	}
	for _, step := range steps {
		index, known := tasks[step.Task]
		if !known {
			index = len(read.Tasks)
			tasks[step.Task] = index
			read.Tasks = append(read.Tasks, model.StepTask{Task: step.Task})
		}
		record := step.Record()
		record.PlanDocument = stepPlanDocument(planInForce(plans, step))
		read.Tasks[index].Steps = append(read.Tasks[index].Steps, record)
	}
	return read
}

func planInForce(plans []workflowstore.MadePlan, step workflowstore.StepRead) *workflowstore.PlanDocument {
	for index := len(plans) - 1; index >= 0; index-- {
		plan := &plans[index]
		if plan.Plan.Generation == step.Generation && (step.StartedAt == nil || !plan.Made.After(*step.StartedAt)) {
			document := plan.Plan.Document
			if document == nil || document.Version == 0 {
				return nil
			}
			return document
		}
	}
	return nil
}

func stepPlanDocument(document *workflowstore.PlanDocument) *model.StepPlanDocument {
	if document == nil {
		return nil
	}
	return &model.StepPlanDocument{ArtifactID: document.ArtifactID, Version: document.Version}
}
