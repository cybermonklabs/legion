package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type workflowIssueAsk struct {
	workflowstore.WorkflowAsk
	Wait *workflowIssueWait `json:"wait"`
}

type workflowIssueWait struct {
	ID                  string                              `json:"id"`
	AskRevision         int                                 `json:"ask_revision"`
	Deadline            *time.Time                          `json:"deadline,omitempty"`
	TaskKey             *string                             `json:"task_key"`
	Attempt             *string                             `json:"attempt" format:"uuid"`
	Declared            workflowstore.WorkflowPeopleSource  `json:"declared"`
	Answered            *workflowstore.WorkflowPeopleSource `json:"answered"`
	Answer              *model.AskAnswer                    `json:"answer"`
	AcknowledgedEventID *int64                              `json:"acknowledged_event_id"`
}

func workflowIssueAsks(people workflowstore.WorkflowPeople) []workflowIssueAsk {
	current := make(map[string]workflowstore.WorkflowWait)
	for _, wait := range people.Waits {
		if wait.Current && wait.Declared != nil {
			current[wait.AskID] = wait
		}
	}
	asks := make([]workflowIssueAsk, 0, len(people.Asks))
	for _, ask := range people.Asks {
		row := workflowIssueAsk{WorkflowAsk: ask}
		if wait, ok := current[ask.ID]; ok && wait.AskRevision == ask.Revision {
			row.Wait = &workflowIssueWait{
				ID: wait.ID, AskRevision: wait.AskRevision, Declared: *wait.Declared, Deadline: wait.Deadline,
				Answered: wait.Answered, Answer: wait.Answer, AcknowledgedEventID: wait.AcknowledgedEventID,
			}
		}
		asks = append(asks, row)
	}
	return asks
}

type workflowAskRead struct {
	workflowstore.WorkflowAsk
	QuestionTree displaymodel.DisplayTree            `json:"question_tree,omitempty"`
	Options      []askOptionRead                     `json:"options" nullable:"false"`
	Answer       *displaymodel.AskAnswerWithTree     `json:"answer"`
	Resolution   *displaymodel.AskResolutionWithTree `json:"resolution"`
}

func (a *workflowAskRead) shape(ask workflowstore.WorkflowAsk, reader *displayTreeReader) {
	a.WorkflowAsk = ask
	a.Options = askOptionReads(ask.Options)
	registerAskTexts(reader, texttrees.AskContent{Question: ask.Question, Options: ask.Options}, func(text texttrees.AskText) *displaymodel.DisplayTree {
		return askWordingTreeField(&a.QuestionTree, a.Options, text)
	})
	a.Answer = newAskAnswerWithTree(ask.Answer, reader)
	a.Resolution = newAskResolutionWithTree(ask.Resolution, reader)
}

type workflowIssueAskRead struct {
	workflowAskRead
	Wait *workflowIssueWaitRead `json:"wait"`
}

type workflowIssueWaitRead struct {
	workflowIssueWait
	Answer *displaymodel.AskAnswerWithTree `json:"answer"`
}

type workflowPeopleRead struct {
	workflowstore.WorkflowPeople
	Approvals []workflowApprovalRead `json:"approvals" nullable:"false"`
	Asks      []workflowAskRead      `json:"asks" nullable:"false"`
	Waits     []workflowWaitRead     `json:"waits" nullable:"false"`
}

type workflowApprovalRead struct {
	workflowstore.WorkflowApproval
	Review *artifactReviewRead `json:"review"`
}

type workflowWaitRead struct {
	workflowstore.WorkflowWait
	Answer     *displaymodel.AskAnswerWithTree     `json:"answer"`
	Resolution *displaymodel.AskResolutionWithTree `json:"resolution"`
}

func newWorkflowPeopleRead(people workflowstore.WorkflowPeople, reader *displayTreeReader) workflowPeopleRead {
	read := workflowPeopleRead{
		WorkflowPeople: people,
		Approvals:      make([]workflowApprovalRead, len(people.Approvals)),
		Asks:           make([]workflowAskRead, len(people.Asks)),
		Waits:          make([]workflowWaitRead, len(people.Waits)),
	}
	for index, approval := range people.Approvals {
		line := &read.Approvals[index]
		line.WorkflowApproval = approval
		if review := approval.Review; review != nil {
			line.Review = &artifactReviewRead{ArtifactReview: *review}
			line.Review.shape(reader)
		}
	}
	for index, ask := range people.Asks {
		read.Asks[index].shape(ask, reader)
	}
	for index, wait := range people.Waits {
		read.Waits[index] = workflowWaitRead{
			WorkflowWait: wait,
			Answer:       newAskAnswerWithTree(wait.Answer, reader),
			Resolution:   newAskResolutionWithTree(wait.Resolution, reader),
		}
	}
	return read
}

func readWorkflowPeopleFor(ctx context.Context, q queryer, issue string, caller model.Actor) (workflowstore.WorkflowPeople, error) {
	people, err := workflowstore.WorkflowPeopleOf(ctx, q, issue, func() ([]workflowstore.WorkflowAsk, error) {
		return workflowAsksOf(ctx, q, issue, nil)
	})
	if err != nil {
		return workflowstore.WorkflowPeople{}, err
	}
	var person string
	if caller.Credential.IsPerson() {
		person = directPersonLogin(caller)
	}
	session := workflowPeopleSession(caller)
	var issueRoleRoute string
	var architect bool
	if session != "" {
		role, err := readIssueActorRole(ctx, q, issue, caller)
		if err != nil {
			return workflowstore.WorkflowPeople{}, err
		}
		architect = role.daemonProven && role.role == specWriterArchitectRole
		if role.daemonProven && role.role != "" {
			issueRoleRoute = "role:" + legionRoleTokenOf(issue, role.role)
		}
	}
	return people.ForRecipient(person, session, issueRoleRoute, architect), nil
}

func workflowPeopleSession(caller model.Actor) string {
	if caller.Credential != nil && !caller.Credential.Delegated && caller.Proven &&
		credentialProvesSession(caller) && caller.Credential.Session == caller.ID {
		return caller.ID
	}
	return ""
}

type workflowWaitAcknowledgement struct {
	AnswerEvent    int64                      `json:"answer_event_id,omitempty" minimum:"1"`
	DeadlineEvent  int64                      `json:"deadline_event_id,omitempty" minimum:"1"`
	Disposition    string                     `json:"disposition,omitempty" enum:"received,superseded"`
	TaskWait       *report.TaskWaitProof      `json:"task_wait,omitempty"`
	IssueCheckWait *report.IssueCheckWaitWake `json:"issue_check_wait,omitempty"`
}

var errWorkflowWaitAuthority = errorf(apicode.RoleHolderForbidden, "writing this wait requires the issue's current architect with a proven session and a daemon-proven assignment")

type workflowWaitWriter struct {
	ctx    context.Context
	tx     pgx.Tx
	issue  string
	id     string
	status string
	actor  model.Actor
}

func (s *server) writeWorkflowWait(w http.ResponseWriter, r *http.Request, write func(workflowWaitWriter) (workflowstore.WorkflowWait, *model.Event, error)) {
	issue := r.PathValue("key")
	if !s.requireIssueV2(w, r, issue) {
		return
	}
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil || id == uuid.Nil {
		writeError(w, r, apicode.InvalidAsk, "wait id must be a nonzero UUID")
		return
	}
	writer, err := s.requestWriter(r, nil)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if session := workflowPeopleSession(writer.caller); session == "" || session != writer.actor.ID {
		s.writeHandlerError(w, r, errWorkflowWaitAuthority)
		return
	}
	ctx := r.Context()
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	status, err := s.lockIssue(ctx, tx, issue)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	role, err := readIssueActorRole(ctx, tx, issue, writer.actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !role.daemonProven || role.role != specWriterArchitectRole {
		s.writeHandlerError(w, r, errWorkflowWaitAuthority)
		return
	}
	answer, event, err := write(workflowWaitWriter{ctx: ctx, tx: tx, issue: issue, id: id.String(), status: status, actor: writer.actor})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if event != nil {
		s.publish(ctx, *event)
	}
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) putWorkflowWait(w http.ResponseWriter, r *http.Request) {
	request := v2Body[workflowWaitRequest](r)
	if request.IssueCheckWait != nil {
		if request.TaskWait != nil || request.AskID != "" || request.AskRevision != 0 || request.Deadline != nil {
			writeError(w, r, apicode.InvalidAsk, "declare only the issue check wait, the task wait or the ask wait")
			return
		}
		s.writeIssueCheckWait(w, r, request.IssueCheckWait, nil)
		return
	}
	if request.TaskWait != nil {
		if request.AskID != "" || request.AskRevision != 0 || request.Deadline != nil {
			writeError(w, r, apicode.InvalidAsk, "declare a task wait or an ask wait")
			return
		}
		s.writeTaskWorkflowWait(w, r, request.TaskWait.TaskWaitProof, request.TaskWait)
		return
	}
	input := workflowstore.WorkflowWaitDeclaration{AskID: request.AskID, AskRevision: request.AskRevision}
	ask, err := uuid.Parse(input.AskID)
	if err != nil || ask == uuid.Nil || input.AskRevision <= 0 {
		writeError(w, r, apicode.InvalidAsk, "the wait needs a nonzero ask UUID and a positive ask revision from this issue's workflow")
		return
	}
	input.AskID = ask.String()
	if request.Deadline != nil {
		if request.Deadline.IsZero() {
			writeError(w, r, apicode.InvalidAsk, "the deadline must name a time")
			return
		}
		request.Deadline = new(request.Deadline.UTC().Truncate(time.Microsecond))
	}
	s.writeWorkflowWait(w, r, func(writer workflowWaitWriter) (workflowstore.WorkflowWait, *model.Event, error) {
		return s.declareWorkflowWait(writer, input, request.Deadline)
	})
}

func (s *server) declareWorkflowWait(writer workflowWaitWriter, input workflowstore.WorkflowWaitDeclaration, deadline *time.Time) (workflowstore.WorkflowWait, *model.Event, error) {
	ctx, tx := writer.ctx, writer.tx
	held, err := workflowstore.ReadWorkflowWait(ctx, tx, writer.issue, writer.id)
	if err == nil {
		sameTime := held.Deadline == nil && deadline == nil || held.Deadline != nil && deadline != nil && held.Deadline.Equal(*deadline)
		if held.AskID == input.AskID && held.AskRevision == input.AskRevision && sameTime {
			return held, nil, nil
		}
		return workflowstore.WorkflowWait{}, nil, errorf(apicode.IssueChanged, "the wait id already declares another ask revision or deadline")
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return workflowstore.WorkflowWait{}, nil, err
	}
	if writer.status == "done" {
		return workflowstore.WorkflowWait{}, nil, errorf(apicode.IssueClosed, "a closed issue takes no new wait")
	}
	ask, err := readWorkflowAsk(ctx, tx, writer.issue, input.AskID)
	if errors.Is(err, pgx.ErrNoRows) {
		err = askNotFoundV2(input.AskID)
	}
	if err != nil {
		return workflowstore.WorkflowWait{}, nil, err
	}
	if ask.Revision != input.AskRevision {
		return workflowstore.WorkflowWait{}, nil, errorf(apicode.AskEdited, "the ask is at another revision")
	}
	if ask.State == "resolved" {
		return workflowstore.WorkflowWait{}, nil, errorf(apicode.AskNotOpen, "the ask was closed before the declaration")
	}
	payload := map[string]any{"wait_id": writer.id, "ask_id": input.AskID, "ask_revision": input.AskRevision}
	if deadline != nil {
		payload["deadline"] = deadline
	}
	event, err := s.appendEvent(ctx, tx, issueOwner(writer.issue).event("workflow.wait.declared", writer.actor, payload))
	if err != nil {
		return workflowstore.WorkflowWait{}, nil, err
	}
	created, err := workflowstore.InsertWorkflowWait(ctx, tx, writer.issue, writer.id, input, event.ID)
	if err != nil {
		return workflowstore.WorkflowWait{}, nil, err
	}
	if !created {
		return workflowstore.WorkflowWait{}, nil, errorf(apicode.IssueChanged, "another wait already declares this ask revision")
	}
	held, err = workflowstore.ReadWorkflowWait(ctx, tx, writer.issue, writer.id)
	if err != nil {
		return workflowstore.WorkflowWait{}, nil, err
	}
	if held.Answered == nil && (ask.State != "open" || ask.WaitingOn != "human") {
		return workflowstore.WorkflowWait{}, nil, errorf(apicode.AskNotOpen, "this ask is neither with a person nor answered by a person at the declared revision")
	}
	return held, &event, nil
}

func (s *server) putWorkflowWaitAcknowledgement(w http.ResponseWriter, r *http.Request) {
	input := v2Body[workflowWaitAcknowledgement](r)
	if input.IssueCheckWait != nil {
		if input.TaskWait != nil || input.AnswerEvent != 0 || input.DeadlineEvent != 0 || input.Disposition != "" {
			writeError(w, r, apicode.InvalidAsk, "acknowledge only the issue check wait, the task wait or the ask wait")
			return
		}
		s.writeIssueCheckWait(w, r, nil, input.IssueCheckWait)
		return
	}
	if input.TaskWait != nil {
		if input.AnswerEvent != 0 || input.DeadlineEvent != 0 || input.Disposition != "" {
			writeError(w, r, apicode.InvalidAsk, "settle a task wait or acknowledge an ask answer")
			return
		}
		s.writeTaskWorkflowWait(w, r, *input.TaskWait, nil)
		return
	}
	if (input.AnswerEvent > 0) == (input.DeadlineEvent > 0) || (input.Disposition != "received" && input.Disposition != "superseded") {
		writeError(w, r, apicode.InvalidAsk, "name either the answer event or the deadline declaration and a received or superseded disposition")
		return
	}
	s.writeWorkflowWait(w, r, func(writer workflowWaitWriter) (workflowstore.WorkflowWait, *model.Event, error) {
		return s.acknowledgeWorkflowWait(writer, input)
	})
}

func (s *server) acknowledgeWorkflowWait(writer workflowWaitWriter, input workflowWaitAcknowledgement) (workflowstore.WorkflowWait, *model.Event, error) {
	ctx, tx := writer.ctx, writer.tx
	held, err := workflowstore.ReadWorkflowWait(ctx, tx, writer.issue, writer.id)
	if errors.Is(err, pgx.ErrNoRows) {
		err = errorf(apicode.WorkflowWaitMissing, "the issue has no wait with that id")
	}
	if err != nil {
		return workflowstore.WorkflowWait{}, nil, err
	}
	payload := map[string]any{"wait_id": writer.id, "disposition": input.Disposition}
	if input.DeadlineEvent > 0 {
		if held.Declared == nil || held.Declared.ID != input.DeadlineEvent || held.Deadline == nil || held.Answered != nil || s.clock().Now().Before(*held.Deadline) {
			return workflowstore.WorkflowWait{}, nil, errorf(apicode.IssueChanged, "the declaration does not match a due deadline for this wait")
		}
		payload["deadline_event_id"] = input.DeadlineEvent
	} else {
		if held.Answered == nil || held.Answered.ID != input.AnswerEvent {
			return workflowstore.WorkflowWait{}, nil, errorf(apicode.IssueChanged, "the answer event does not match the event owed by this wait")
		}
		payload["answer_event_id"] = input.AnswerEvent
	}
	if held.AcknowledgedEventID != nil {
		if held.Disposition == input.Disposition {
			return held, nil, nil
		}
		return workflowstore.WorkflowWait{}, nil, errorf(apicode.IssueChanged, "the wait answer already has another disposition")
	}
	if !held.Current && input.Disposition != "superseded" {
		return workflowstore.WorkflowWait{}, nil, errorf(apicode.IssueChanged, "the declaration is no longer current")
	}
	event, err := s.appendEvent(ctx, tx, issueOwner(writer.issue).event("workflow.wait.acknowledged", writer.actor, payload))
	if err != nil {
		return workflowstore.WorkflowWait{}, nil, err
	}
	if err := workflowstore.AcknowledgeWorkflowWait(ctx, tx, writer.issue, writer.id, event.ID); err != nil {
		return workflowstore.WorkflowWait{}, nil, err
	}
	held, err = workflowstore.ReadWorkflowWait(ctx, tx, writer.issue, writer.id)
	return held, &event, err
}
