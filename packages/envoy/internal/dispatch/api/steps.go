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

// An issue's step records are the record of each run of each step of its workflow, which the
// Legion daemon writes twice, at the run's start and at its end, under one
// id it derives for the run (PUT /api/v1/issues/{key}/steps/{id}, and PUT
// /api/v2/issues/{key}/steps/{id}), and which every reader of the project reads (GET
// /api/v1/issues/{key}/steps, GET /api/v2/issues/{key}/step-tasks for each task with its needs
// and planned steps, and GET /api/v2/issues/{key}/steps for the flattened runs). A retro's record
// also takes the rating the agent that did the retro gave the plan, and its reason, through a route of its own
// (PUT /api/v1/issues/{key}/steps/{id}/rating, and PUT /api/v2/issues/{key}/steps/{id}/rating),
// the record of a run of an issue that a draw put in an experiment takes the experiment and
// the variant drawn through another (PUT /api/v1/issues/{key}/steps/{id}/experiment, and PUT
// /api/v2/issues/{key}/steps/{id}/experiment), and a run's record takes the commits its task's
// head was at when it started and when it ended, with the CI check a fix run fixes, through a
// third, one row both versions serve (PUT /api/v1/issues/{key}/steps/{id}/commit-set, and PUT
// /api/v2/issues/{key}/steps/{id}/commit-set): decodeJSON ignores a member a body's route does not
// declare, so a rating, a variant or a commit sent as a member of the step write to a Dispatch
// older than its route would be dropped in silence, where a route that Dispatch does not serve
// answers its router's NOT_FOUND, which the daemon sends again until Dispatch serves it. All of
// them live in internal/dispatch/workflowstore, the one writer of the nodes and tuples that hold
// them.
//
// The step, commits and experiment writes require a credential that proves the daemon's
// session and holds legion-status, even when the request changes nothing. A token for another
// project's daemon must also name that project (isIssueDaemon). Naming the session in the body
// is not proof. Rating keeps the issue project's daemon path without session proof, but adding
// or changing repo or pull_request on an existing run made by a proven daemon requires proof of
// that same session, whichever route sets the fields (workflowstore.PutStep).
//
// A write that sets a field appends one step.recorded in the write's own transaction,
// carrying the record the read of the issue's steps answers, but for its
// plan_document, which is null since the write does not read the plan, and the fields that write
// set (model.StepRecordedEventPayload); a write that sets no field appends none. The
// event is a row no issue owns, which the outbox publishes on the record family alone
// (contracts.DispatchRecordSubject): it never moves the issue's last_seq, so no expected_sequence
// fence and no unread mark sees it, no issue event list holds it, and no Legion daemon receives
// it. It is quiet and notifies nobody. The writes read the issue with no open check, because the
// merge that closes an issue ends a step of it.
//
// The step write and the commits write take one more writer, for a run of role acceptance alone:
// the issue's assignee, on a credential that holds the person scope, a session acting with the
// assignee's personal token among them (requireStepWriter, actingPerson), records that it accepted
// a pull request, on any issue, Legion's included. Dispatch's check tells that acceptance from the
// daemon's run of the architect's by the run's maker (workflowstore.Step.MadeBy): a person here, a
// legion-daemon session there. Such a writer makes its run under an id of its own and writes only a
// run it made, so it never sets a field of the daemon's run (workflowstore.PutOwnAcceptance); the
// claim of the issue confers nothing. Another person, an issue with no assignee, a run another
// writer made, a run of a role other than acceptance or a kind other than step, and the rating and
// experiment routes are 403 STEP_WRITER.

// The refusals of a step write, beside the package's own decode error and 404 ISSUE_NOT_FOUND,
// are each the code contracts gives it, which the Legion daemon reads to end a row on:
// apicode.StepInput, a value outside its form, or a first write of a run that does not name its
// identity, the message naming the field (workflowstore.ErrStepInput); apicode.StepWriter, a
// writer who does not meet the route's authorization or the run's pull-request field protection; and
// apicode.StepOtherIssue, an id whose record is a run of another issue. /api/v2 answers the write
// that names no identity to an id no record has 404 STEP_NOT_FOUND instead (putIssueStepV2,
// putIssueStepRatingV2, putIssueStepExperimentV2), and so does the commits write at both of its
// paths (putIssueStepCommits).

// stepIdentityInput is what every step body names of its run beside its own fields: the writer,
// and the run's identity, its task, step, kind, role, type, agent and generation, which a first
// write of the run names to make its record. A field the body leaves out, or sends null or "",
// states nothing. The kind's enum tag is the words of contracts' STEP_KINDS, which a tag cannot
// name; TestTheStepRouteNamesContractsWords holds it to those.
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

// identityWrite is the write of the identity input states, each field as the body sent it, which
// the write of each step body adds its own fields to.
func (input stepIdentityInput) identityWrite() workflowstore.StepWrite {
	return workflowstore.StepWrite{
		Task: input.Task, Kind: input.Kind, Role: input.Role, Type: input.Type, Agent: input.Agent,
		Generation: input.Generation, Place: input.Step,
	}
}

// stepRecordInput is the body the step write, the rating write and the experiment write share
// (stepWriteInput, stepRatingInput, stepExperimentInput): the writer and the run's identity
// (stepIdentityInput), and each other field of the run the write states. A field the body leaves
// out, or sends null or "", states nothing, so the write leaves it to the write that knows it. A
// first write of a run names its task, step, kind, role and generation. returned_to 0 is place 0
// and states it, and answers [] states a run whose agent made no call (workflowstore.StepWrite).
// repo and pull_request are the pull request the run worked on, stated together
// (workflowstore.StepPullRequest): a Dispatch of the release before ignores both, as decodeJSON
// ignores a member a body's route does not declare, and a daemon of the release before sends
// neither, which states none. The result's enum tag is the words of contracts' STEP_RESULTS, which a
// tag cannot name; TestTheStepRouteNamesContractsWords holds it to those.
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

// stepWriteInput is the body PUT /api/v1/issues/{key}/steps/{id} and its /api/v2 route take: the
// shared body (stepRecordInput) and end_commit, the head a person's acceptance accepts, which it
// names in the write that makes it, so its acceptance id (workflowstore.AcceptanceStepID) is judged
// against it there. The daemon's write takes none (putIssueStepFrom): the commits write sets a
// run's commits, and the rating and experiment writes, which the daemon alone makes, declare no
// end_commit.
type stepWriteInput struct {
	stepRecordInput
	EndCommit *string `json:"end_commit"`
}

// stepAnswerInput is one entry of a step write's answers: a model that answered the run's agent
// and its count of calls. It has the fields of workflowstore.StepAnswer and model.StepAnswer, so
// an entry converts between the three. A field added to one of them alone fails the build rather
// than being dropped on the way.
type stepAnswerInput struct {
	Model string `json:"model" required:"true"`
	Calls int64  `json:"calls" required:"true"`
}

// write is the step write input states, each field as the body sent it: the fields the record
// shares with the rating route's body, which adds the rating and its reason to it, and with the
// experiment route's body, which adds the experiment and the variant. A body that states either
// half of the pull request states the pair, the half it leaves out "" or 0, which the store
// refuses (workflowstore.StepPullRequest); a repo sent "" states nothing, as any empty text does.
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

// stepRatingInput is the body PUT /api/v1/issues/{key}/steps/{id}/rating and its /api/v2 route
// take: the step write's body, which makes the retro's record where its start and end have not
// landed yet, and the rating with its reason, both required.
type stepRatingInput struct {
	stepRecordInput
	Rating       *int    `json:"rating" required:"true"`
	RatingReason *string `json:"rating_reason" required:"true"`
}

// stepExperimentInput is the body PUT /api/v1/issues/{key}/steps/{id}/experiment and its /api/v2
// route take: the step write's body, which makes the run's record where its start and end have not
// landed yet, and the experiment and the variant of the run's issue, both required.
type stepExperimentInput struct {
	stepRecordInput
	Experiment *string `json:"experiment" required:"true"`
	Variant    *string `json:"variant" required:"true"`
}

// stepCommitsInput is the body PUT /issues/{key}/steps/{id}/commit-set takes at /api/v1 and at
// /api/v2: the writer and the run's identity (stepIdentityInput), which makes the record where its
// start and end have not landed yet, and the commits the run's task's head was at when the run
// started and when it ended, with the block id of the CI check a fix run fixes. A field the body
// leaves out, or sends null or "", states nothing.
type stepCommitsInput struct {
	stepIdentityInput
	StartCommit *string `json:"start_commit"`
	EndCommit   *string `json:"end_commit"`
	FixCheck    *string `json:"fix_check"`
}

// putIssueStep writes one run of one step of an issue and answers its record as it stands after
// the write, with the attempt the read gives it. A write sets each field the record does not hold
// yet and leaves every field it holds, so a start and an end land in either order and a write
// sent again changes nothing; no write is refused for its order. returned_to is set only with the
// result, by the end that reports both (workflowstore.PutStep).
func (s *server) putIssueStep(w http.ResponseWriter, r *http.Request) {
	var input stepWriteInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.putIssueStepFrom(w, r, input, apicode.StepInput, nil)
}

// putIssueStepFrom is the write both versions make of one run of one step, input its body: the
// writer held to a proven daemon session or, for an acceptance, to the issue's assignee
// (requireStepWriter, requireDaemonStepProof). The write answers the record (writeIssueStep).
// /api/v1 passes 400 STEP_INPUT and no no-op rule; /api/v2 passes 404 STEP_NOT_FOUND and
// its no-op rule (putIssueStepV2). The body's end_commit is taken from a person's acceptance
// alone, which names the head it accepts in the write that makes it; the daemon's write leaves it
// to the commits route, which sets a run's commits, as it leaves start_commit and fix_check.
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

// putIssueStepRating writes the rating of a retro's run, with every field of the run the body
// states, as putIssueStep writes them: the rating and its reason are set once, and the record is
// made where the retro's start and end have not landed yet. The record must be a retro's.
func (s *server) putIssueStepRating(w http.ResponseWriter, r *http.Request) {
	var input stepRatingInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.putIssueStepRatingFrom(w, r, input, apicode.StepInput, nil)
}

// putIssueStepRatingFrom is the rating write both versions make, input its body, as
// putIssueStepFrom makes a step write. A body that names no rating is refused once its writer is
// checked, before the transaction and the issue's lock, as the package refuses a required field it
// lacks: the store takes a step write with no rating, so this route alone holds one required. A
// reason the body leaves out is "", which the store refuses as a rating_reason left out, after it
// has checked the write's other fields and the rating. /api/v2 refuses either the same way: its
// decoder holds no member required, so putIssueStepRatingV2 reaches this check with the body as
// sent.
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
		// Stored with line feeds alone (pmdoc.LineFeeds), as every text a write stores is.
		write.Rating.Reason = pmdoc.LineFeeds(*input.RatingReason)
	}
	s.writeIssueStep(w, r, write, actor, key, false, unmade, unchanged)
}

// putIssueStepExperiment writes the experiment and the variant of a run's issue, with every field
// of the run the body states, as putIssueStep writes them: the two are set once, and the record is
// made where the run's start and end have not landed yet.
func (s *server) putIssueStepExperiment(w http.ResponseWriter, r *http.Request) {
	var input stepExperimentInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.putIssueStepExperimentFrom(w, r, input, apicode.StepInput, nil)
}

// putIssueStepExperimentFrom is the experiment write both versions make, input its body, as
// putIssueStepFrom makes a step write. A body that names neither is refused once its writer is
// checked, before the transaction and the issue's lock, as the package refuses a required field it
// lacks: the store takes a step write with no experiment, so this route alone holds the pair
// required. The one of the two the body leaves out is "", which the store refuses as one stated
// without the other, after it has checked the write's other fields.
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

// putIssueStepCommits answers PUT /issues/{key}/steps/{id}/commit-set, one row that /api/v1 and
// /api/v2 serve and answer alike (a row a later change adds is served in both versions by one
// declaration): the commits of a run, and the check a fix run fixes, with the run's identity the
// body states, written as putIssueStep writes its fields: each is set once, by the first write
// that names it, and the record is made where the run's start and end have not landed yet. Any run
// takes its commits, and only a run of kind step a fix_check (workflowstore.PutStep). The issue is
// held to exist first (404 ISSUE_NOT_FOUND), the writer to a proven daemon session or, for an
// acceptance, to the issue's assignee. A write that names no identity to an id no record has
// is 404 STEP_NOT_FOUND; a body every member of which the record holds as sent answers
// the record and writes nothing (commitsHeld).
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

// writeIssueStep is the one write of a step record, by actor to the issue
// key, each of which the route has checked (requireIssueDaemon, requireStepWriter): the issue is
// read, write (its ID, Issue and Project filled here from the path and the issue row) is written,
// its step.recorded is appended in the same transaction where the write set a field, and the
// record is answered as the read lists it. assignee is a person's write of an acceptance
// (requireStepWriter): the transaction holds actor to the issue's assignee under the issue's lock
// and writes only a run of role acceptance that actor made (workflowstore.PutOwnAcceptance). A
// write of an id no record has that names no identity to make one is refused unmade: 400
// STEP_INPUT on the routes of the /api/v1 table, as any other value outside its form, and 404
// STEP_NOT_FOUND on /api/v2 and on both paths of the commits row. unchanged is /api/v2's no-op
// rule, asked of the record the issue already holds under the id, read on the pool before the
// write: where it answers true, the record is answered as it stands and nothing is written. The
// routes of the /api/v1 table pass nil, and write. An assignee's write never takes the no-op rule:
// it reaches the transaction that holds it to the assignee and to a run it made, so another
// person's or the daemon's run is refused even where the body changes nothing, and a write that
// sets nothing appends nothing there.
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
	// The attempt is the run's place among the issue's runs, which no write stores, so the
	// answer reads the issue's runs in the write's own transaction, as GET would after it. That
	// read lists the run: the write made it part of the issue, or found it part of the issue.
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

// commitRecordWrite is the tail of a write of a Legion record (writeIssueStep, putIssuePlanFrom):
// where the write set a field its record carries, it appends eventType, the payload payloadOf
// builds from those fields (workflowstore.RecordFields of set), in tx, as an event no issue owns:
// the payload names its issue (events.eventOwnerKey's record case), so the append draws no
// sequence of the issue and writes no row of it. Then it commits tx, publishes the event and
// answers record. The append is in the write's own transaction, so the write and its event cannot
// part: a transaction that rolls back takes both with it.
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

// issueDaemonText names the writer isIssueDaemon admits of record of the issue key, and the
// credential it writes with, for a refusal's words.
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

// stepAssigneeText is what the step write's and the commits write's descriptions say of their
// second writer (requireStepWriter), each sentence ending in a space.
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

// requireStepWriter is the prelude of the step write and the commits write. A credential that
// holds the person scope writes as the person it acts for (actingPerson), the session it acted
// through recorded beside it, the body's actor naming that session where the credential proves
// none (actSessionFromBody), and only an acceptance of an issue whose assignee that person is,
// which the write's transaction holds it to (writeIssueStep): assignee answers true. Any other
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
// actor, the person, is the issue's assignee, read under the issue's lock in tx: 403 STEP_WRITER
// for an issue with no assignee and for any other person.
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

// lockRecordedIssue takes the owner lock of the issue key a record is written to, shared, then
// reads the issue in a statement of its own and answers its project: a record write waits for the
// issue's writer that holds the owner and holds off the next one, and two record writes do not
// wait on each other. The shared lock is enough because no part of a record write writes the
// issue's row: its event is a row no issue owns (commitRecordWrite), so it draws no sequence of
// the issue. The store's write (workflowstore's putNode) then locks the record's own row,
// which only it writes, so the two are always taken in this order. The read has no open check, so
// the merge that closes an issue still records its step. An issue Dispatch does not hold is
// refused with a code of its own rather than loadIssue's NOT_FOUND: the daemon must tell a
// Dispatch that holds no such issue from one that does not serve the route, whose router answers
// NOT_FOUND.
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

// listIssueSteps is GET /api/v1/issues/{key}/steps: the tasks of the issue's newest plan
// (workflowstore.IssuesPlans), in the plan's order, each with the needs its node records (null
// where the node recorded none), the steps the plan gives it and every run of them ([] where none
// ran); then every other task with a run, in the order of each such task's first run. It reads the
// plan nodes and the runs alone, and no document. A closed issue's runs read as an open one's, and a
// key no issue carries answers as GET /api/v1/issues/{key} does, 404 NOT_FOUND, so a mistyped key
// never reads as an issue Legion never ran. Only a read that finds no run looks for the issue: the
// write reads the issue before it records a run (404 ISSUE_NOT_FOUND), and no issue is ever
// deleted, so a read that finds a run has found its issue.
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

// issueStepTasks is what GET /api/v1/issues/{key}/steps answers of issue: the tasks of its newest
// plan first, the last of plans as IssuesPlans orders them, in the plan's order and each with its
// planned steps and needs, then each other task a run names, in the order of its first run, each
// task with its runs in the order they ran. GET
// /api/v2/issues/{key}/step-tasks pages its Tasks, and GET /api/v2/issues/{key}/steps lists the
// runs in that order (readIssueStepTasksV2).
func issueStepTasks(issue string, plans []workflowstore.MadePlan, steps []workflowstore.StepRead) model.IssueSteps {
	read := model.IssueSteps{Issue: issue, Tasks: []model.StepTask{}}
	tasks := map[string]int{}
	var plan *workflowstore.Plan
	if len(plans) > 0 {
		plan = &plans[len(plans)-1].Plan
	}
	if plan != nil {
		// A planned step stands where the newest run of it stands among the records of the plan's
		// own run of the issue (its generation): the runs come in the order they happened. A run is
		// of the step only where it stands at the step's place with the step's role: a later version
		// of the plan in force can put another step at a place where an earlier step already ran.
		// A run names no agent key, so a step `role:key` is matched by its role, which this release
		// names at most once in a task. A word that joins steps that run together
		// (`tester+reviewer`, workflowstore.JoinedSteps) is each of its steps, each at a place of
		// its own and named by its own word, as the runs of those steps are placed. Its state is a
		// word of contracts' PLANNED_STEP_STATES, which PlannedStep.State's enum tag holds
		// (TestTheStepRouteNamesContractsWords).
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

// planInForce finds the newest version of a run's generation that was made by its start. A run
// without a start takes the newest version of its generation. A matching plan with no document
// does not fall back to an older plan.
func planInForce(plans []workflowstore.MadePlan, step workflowstore.StepRead) *workflowstore.PlanDocument {
	for index := len(plans) - 1; index >= 0; index-- {
		plan := &plans[index]
		if plan.Plan.Generation == step.Generation && (step.StartedAt == nil || !plan.Made.After(*step.StartedAt)) {
			document := plan.Plan.Document
			// Version 0 is the default plan's version.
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
