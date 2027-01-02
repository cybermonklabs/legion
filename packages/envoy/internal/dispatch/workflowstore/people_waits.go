package workflowstore

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// WorkflowWaitDeclaration names the exact revision of the issue ask that the architect read.
type WorkflowWaitDeclaration struct {
	AskID       string `json:"ask_id" required:"true" format:"uuid"`
	AskRevision int    `json:"ask_revision" required:"true" minimum:"1"`
}

// WorkflowWait keeps the original declaration, its matching decision and its exact receipt.
type WorkflowWait struct {
	WorkflowWaitDeclaration
	ID                  string                `json:"id"`
	Link                string                `json:"link"`
	Current             bool                  `json:"current"`
	Deadline            *time.Time            `json:"deadline,omitempty"`
	Declared            *WorkflowPeopleSource `json:"declared"`
	Answered            *WorkflowPeopleSource `json:"answered"`
	Answer              *model.AskAnswer      `json:"answer"`
	Resolution          *model.AskResolution  `json:"resolution"`
	Acknowledged        *WorkflowPeopleSource `json:"acknowledged"`
	AcknowledgedEventID *int64                `json:"acknowledged_event_id,omitempty"`
	Disposition         string                `json:"disposition,omitempty" enum:"received,superseded"`
	TaskKey             *string               `json:"task_key,omitempty"`
	Attempt             *string               `json:"attempt,omitempty"`
	TaskWait            *report.TaskWait      `json:"task_wait,omitempty"`
}

var workflowWaitsSQL = `
	with declarations as (
		select w.*, lead(w.declaration_event) over (partition by w.ask_id order by w.declaration_event) as next_declaration
		from workflow_people_waits w where w.issue_key = $1
	)
	select w.id::text, w.ask_id::text, w.ask_revision,
	       origin.id is not null and w.next_declaration is null and later_revision.seq is null,
	       (origin.payload->>'deadline')::timestamptz,
	       origin.id, origin.seq, origin.created_at, origin.actor,
	       decision.id, decision.seq, decision.created_at, decision.actor,
	       decision.payload->'answer', decision.payload->'resolution',
	       ack.id, ack.seq, ack.created_at, ack.actor, coalesce(ack.payload->>'disposition', '')
	from declarations w
	left join lateral ` + eventOf("w.declaration_event") + ` origin on origin.issue_key = $1
	  and origin.type = 'workflow.wait.declared' and origin.payload->>'wait_id' = w.id::text
	left join lateral (
		select e.seq from ` + askrows.EventsOf("w.ask_id", WorkflowAskRevisionEventsSQL) + `
		where e.issue_key = $1 and e.seq > w.ask_revision
		order by e.id limit 1
	) later_revision on true
	left join lateral (
		select matching.id, matching.seq, matching.created_at, matching.actor, matching.payload
		from (
			(select e.id, e.seq, e.created_at, e.actor, e.payload from ` + askrows.EventsOf("w.ask_id", "('ask.answered', 'ask.resolved')") + `
			 where e.issue_key = $1 and e.actor->>'kind' = 'user'
			   and (e.type = 'ask.resolved' or e.actor->>'id' = e.payload->'answer'->>'user')
			   and e.seq > w.ask_revision and (later_revision.seq is null or e.seq < later_revision.seq)
			   and (w.next_declaration is null or e.id < w.next_declaration)
			   and (origin.payload->>'deadline' is null or e.created_at <= (origin.payload->>'deadline')::timestamptz))
			union all
			(select e.id, e.seq, e.created_at, e.actor, e.payload from ` + askrows.PersonRepliesOf("w.ask_id") + `
			 where e.issue_key = $1 and e.payload->>'ask_id' = w.ask_id::text
			   and e.actor->>'kind' = 'user' and e.payload->>'ask_waiting_on' = 'agent'
			   and e.seq > w.ask_revision and (later_revision.seq is null or e.seq < later_revision.seq)
			   and (w.next_declaration is null or e.id < w.next_declaration)
			   and (origin.payload->>'deadline' is null or e.created_at <= (origin.payload->>'deadline')::timestamptz))
		) matching
		order by case when origin.payload->>'deadline' is not null then matching.seq end, matching.seq desc limit 1
	) decision on true
	left join lateral ` + eventOf("w.acknowledged_event") + ` ack on ack.issue_key = $1
	  and ack.type = 'workflow.wait.acknowledged' and ack.payload->>'wait_id' = w.id::text
	  and (ack.payload->>'answer_event_id' = decision.id::text
	       or (decision.id is null and ack.payload->>'deadline_event_id' = origin.id::text))
	where ($2::uuid is null or w.id = $2)
	order by w.declaration_event`

func eventOf(id string) string {
	return `(
		select e.id, e.seq, e.issue_key, e.type, e.created_at, e.actor, e.payload from events e
		where e.id = ` + id + ` offset 0
	)`
}

func workflowWaitsOf(ctx context.Context, q store.Queryer, issue string, id *string) ([]WorkflowWait, error) {
	rows, err := q.Query(ctx, workflowWaitsSQL, issue, id)
	if err != nil {
		return nil, fmt.Errorf("read declared waits of %s: %w", issue, err)
	}
	defer rows.Close()
	waits := []WorkflowWait{}
	for rows.Next() {
		var wait WorkflowWait
		var answer json.RawMessage
		var originID, answerID, ackID *int64
		var originSeq, answerSeq, ackSeq *int
		var originAt, answerAt, ackAt *time.Time
		var origin, responder, acknowledger *model.Actor
		if err := rows.Scan(&wait.ID, &wait.AskID, &wait.AskRevision, &wait.Current,
			&wait.Deadline,
			&originID, &originSeq, &originAt, &origin, &answerID, &answerSeq, &answerAt, &responder,
			&answer, &wait.Resolution, &ackID, &ackSeq, &ackAt, &acknowledger, &wait.Disposition); err != nil {
			return nil, fmt.Errorf("read a declared wait of %s: %w", issue, err)
		}
		wait.Link = WorkflowAskLink(issue, wait.AskID)
		wait.Declared = NewWorkflowPeopleSource(originID, originSeq, originAt, origin)
		wait.Answered = NewWorkflowPeopleSource(answerID, answerSeq, answerAt, responder)
		wait.Acknowledged = NewWorkflowPeopleSource(ackID, ackSeq, ackAt, acknowledger)
		wait.AcknowledgedEventID = ackID
		if wait.Answer, err = workflowAnswerFromEvent(answer); err != nil {
			return nil, fmt.Errorf("read the answer of wait %s: %w", wait.ID, err)
		}
		if wait.Resolution != nil {
			wait.Resolution.Actor = WorkflowPublicActor(wait.Resolution.Actor)
		}
		waits = append(waits, wait)
	}
	return waits, rows.Err()
}

// ReadWorkflowWait returns a declared wait of this issue or pgx.ErrNoRows.
func ReadWorkflowWait(ctx context.Context, q store.Queryer, issue, id string) (WorkflowWait, error) {
	waits, err := workflowWaitsOf(ctx, q, issue, &id)
	if err != nil {
		return WorkflowWait{}, err
	}
	if len(waits) == 0 {
		return WorkflowWait{}, pgx.ErrNoRows
	}
	return waits[0], nil
}

// InsertWorkflowWait binds one issue's declared wait to the actual declaration event.
// The caller holds the issue's owner lock.
func InsertWorkflowWait(ctx context.Context, tx pgx.Tx, issue, id string, in WorkflowWaitDeclaration, event int64) (bool, error) {
	tag, err := tx.Exec(ctx, `
		insert into workflow_people_waits (issue_key, id, ask_id, ask_revision, declaration_event)
		values ($1, $2, $3, $4, $5)
		on conflict (issue_key, ask_id, ask_revision) do nothing
	`, issue, id, in.AskID, in.AskRevision, event)
	return tag.RowsAffected() != 0, err
}

// AcknowledgeWorkflowWait records the receipt of this wait's checked answer.
// The caller holds the issue's owner lock.
func AcknowledgeWorkflowWait(ctx context.Context, tx pgx.Tx, issue, id string, event int64) error {
	_, err := tx.Exec(ctx, `
		update workflow_people_waits set acknowledged_event = $3
		where issue_key = $1 and id = $2
	`, issue, id, event)
	return err
}
