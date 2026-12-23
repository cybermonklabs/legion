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
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// The step, commits and experiment writes require a credential that proves the daemon's
// session and holds legion-status, even when the request changes nothing. A token for another
// project's daemon must also name that project (isIssueDaemon). Naming the session in the body
// is not proof. Rating keeps the issue project's daemon path without session proof, but adding
// or changing repo or pull_request on an existing run made by a proven daemon requires proof of
// that same session, whichever route sets the fields (workflowstore.PutStep).
// A write that sets a field appends one step.recorded in the write's own transaction,
// carrying the record the read of the issue's steps answers, but for its

// writer who does not meet the route's authorization or the run's pull-request field protection; and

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
	EndCommit *string `json:"end_commit"`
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

// writer held to a proven daemon session or, for an acceptance, to the issue's assignee
// (requireStepWriter, requireDaemonStepProof). The write answers the record (writeIssueStep).
// /api/v1 passes 400 STEP_INPUT and no no-op rule; /api/v2 passes 404 STEP_NOT_FOUND and
func (s *server) putIssueStepFrom(w http.ResponseWriter, r *http.Request, input stepWriteInput, unmade apicode.Code, unchanged func(workflowstore.StepRead) bool) {
	actor, key, assignee, ok := s.requireStepWriter(w, r, input.Actor)
	if !ok {
		return
	}
	if !assignee && !requireDaemonStepProof(w, r, actor) {
		return
	}
	write := input.write()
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
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	key := r.PathValue("key")
	if !s.isIssueDaemon(r, actor, key) {
		writeError(w, r, apicode.StepWriter, provenStepWriterText(key))
		return
	}
	if !requireDaemonStepProof(w, r, actor) {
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

// held to exist first (404 ISSUE_NOT_FOUND), the writer to a proven daemon session or, for an
// acceptance, to the issue's assignee. A write that names no identity to an id no record has
// is 404 STEP_NOT_FOUND; a body every member of which the record holds as sent answers
func (s *server) putIssueStepCommits(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	input := v2Body[stepCommitsInput](r)
	actor, key, assignee, ok := s.requireStepWriter(w, r, input.Actor)
	if !ok {
		return
	}
	if !assignee && !requireDaemonStepProof(w, r, actor) {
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
		reason := err.Error()
		if assignee {
			reason += fmt.Sprintf(". The daemon session for %s is %s.", key, legionDaemonSessionOf(key))
		}
		writeError(w, r, apicode.StepWriter, reason)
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
	s.commitRecordWrite(w, r, tx, actor, set, model.StepRecordedEventType, func(changed []string) any {
		return model.StepRecordedEventPayload{StepRecord: record, Changed: changed}
	}, record)
}

func (s *server) commitRecordWrite(w http.ResponseWriter, r *http.Request, tx pgx.Tx, actor model.Actor, set []string, eventType string, payloadOf func(changed []string) any, record any) {
	changed := workflowstore.RecordFields(set)
	var appended []model.Event
	if len(changed) > 0 {
		event, err := s.appendEvent(r.Context(), tx, model.Event{Type: eventType, Actor: actor, Payload: payloadOf(changed)})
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

func requireDaemonStepProof(w http.ResponseWriter, r *http.Request, actor model.Actor) bool {
	return requireDaemonRecordProof(w, r, actor, "this step record")
}

func requireDaemonRecordProof(w http.ResponseWriter, r *http.Request, actor model.Actor, record string) bool {
	if actor.Proven {
		return true
	}
	writeError(w, r, apicode.StepWriter, fmt.Sprintf("the credential must prove the daemon session %s to write %s", actor.ID, record))
	return false
}

// requireIssueDaemon checks that the actor is an authorized daemon. Rating does not require proof.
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

func (s *server) requireProvenIssueDaemon(w http.ResponseWriter, r *http.Request, supplied *model.Actor, record string) (model.Actor, string, bool) {
	actor, ok := s.requireActor(w, r, supplied)
	if !ok {
		return model.Actor{}, "", false
	}
	key := r.PathValue("key")
	if !s.isIssueDaemon(r, actor, key) {
		writeError(w, r, apicode.StepWriter, fmt.Sprintf(
			"to write %s of %s, use a broker token with the %s scope that proves %s, or proves legion-daemon:<P> and names project P.",
			record, key, model.ScopeLegionStatus, legionDaemonSessionOf(key)))
		return model.Actor{}, "", false
	}
	if !requireDaemonRecordProof(w, r, actor, record) {
		return model.Actor{}, "", false
	}
	return actor, key, true
}

func issueDaemonText(record, key string) string {
	return fmt.Sprintf(
		"a Legion daemon writes %s of %s: the session %s, on a credential that acts for no person or on the daemon's own broker token, which holds %s and proves that session, or the session legion-daemon:<P> of another project's daemon whose broker token holds %s, names P and proves that session",
		record, key, legionDaemonSessionOf(key), model.ScopeLegionStatus, model.ScopeLegionStatus)
}

func provenStepWriterText(key string) string {
	return fmt.Sprintf(
		"to write a daemon step record of %s, the credential must prove the daemon session and hold the %s scope. "+
			"Use a credential that proves %s, or a broker token that proves legion-daemon:<P> and names project P.",
		key, model.ScopeLegionStatus, legionDaemonSessionOf(key))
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

// credential must meet isIssueDaemon; the caller then requires proof (requireDaemonStepProof)
// before it checks for a no-change request or starts a write.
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
			"%s The issue's assignee can write only an acceptance run, with a credential that holds the %s scope.",
			provenStepWriterText(key), model.ScopePerson))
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
			"a person records an acceptance only of an issue it is the assignee of, and %s has %s; %s is not that person",
			key, held, actor.ID)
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

func (s *server) listIssueSteps(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key := r.PathValue("key")
	steps, err := workflowstore.IssueSteps(r.Context(), s.deps.Store.Pool, key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if len(steps) == 0 {
		var held bool
		if err := s.deps.Store.Pool.QueryRow(r.Context(),
			`select exists(select 1 from issues where key = $1)`, key).Scan(&held); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if !held {
			s.writeHandlerError(w, r, pgx.ErrNoRows)
			return
		}
	}
	plans, err := workflowstore.IssuesPlans(r.Context(), s.deps.Store.Pool, []string{key})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, issueStepTasks(key, plans[key].Versions, steps))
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
