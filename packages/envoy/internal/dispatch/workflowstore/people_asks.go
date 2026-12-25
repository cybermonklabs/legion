package workflowstore

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// WorkflowAsk holds the current question, answer and approval basis of one issue-owned ask.
type WorkflowAsk struct {
	ID              string                `json:"id"`
	Link            string                `json:"link"`
	Kind            string                `json:"kind"`
	State           string                `json:"state" enum:"open,answered,resolved"`
	Revision        int                   `json:"revision"`
	Author          model.Actor           `json:"author"`
	Question        string                `json:"question"`
	Options         []model.AskOption     `json:"options" nullable:"false"`
	Multiple        bool                  `json:"multiple"`
	WaitingOn       string                `json:"waiting_on,omitempty" enum:"human,agent"`
	WaitingOnPerson string                `json:"waiting_on_person,omitempty"`
	Opened          *WorkflowPeopleSource `json:"opened"`
	Answered        *WorkflowPeopleSource `json:"answered"`
	Answer          *model.AskAnswer      `json:"answer"`
	Resolution      *model.AskResolution  `json:"resolution"`
	Approval        *model.AskApproval    `json:"approval"`
}

const workflowAskRevisions = `('ask.opened', 'ask.edited', 'ask.handed_back', 'ask.asked_of')`

func workflowAskLink(issue, id string) string {
	return "dispatch://" + issue + "/ask/" + id
}

var workflowAsksSQL = `
	select a.id::text, a.kind, a.state, a.author, a.question, a.options, a.multiple, a.answer, a.resolution,
	       a.approval, coalesce(a.asked_of, i.assignee, p.default_assignee),
	       case when latest.id = a.handed_back_reply_id then 'human' else coalesce(latest.turn, 'human') end,
	       coalesce(revision.seq, 0), origin.id, origin.seq, origin.created_at, origin.actor,
	       ` + asks.NodeAnswerColumn("a") + `,
	       answered.id, answered.seq, answered.created_at, answered.actor
	from asks a
	join issues i on i.key = a.issue_key
	join projects p on p.key = i.project_key
	left join lateral (
		select c.id, c.turn from comments c where c.ask_id = a.id
		order by c.created_at desc, c.id desc limit 1
	) latest on true
	left join lateral (
		select e.id, e.seq, e.created_at, e.actor from events e
		where e.payload->>'id' = a.id::text and e.issue_key = $1 and e.type = 'ask.opened' and e.created_at is not null
		order by e.id limit 1
	) origin on true
	left join lateral (
		select e.seq from events e
		where e.payload->>'id' = a.id::text and e.issue_key = $1 and e.type in ` + workflowAskRevisions + ` and e.created_at is not null
		order by e.id desc limit 1
	) revision on true
	left join lateral (
		select e.id, e.seq, e.created_at, e.actor from events e
		where e.payload->>'id' = a.id::text and e.issue_key = $1 and e.type = 'ask.answered' and e.created_at is not null
		  and e.payload->'answer'->>'at' = ` + asks.NodeAnsweredAtTextOf("a") + `
		  and e.actor->>'kind' = 'user' and e.actor->>'id' = e.payload->'answer'->>'user'
		order by e.id limit 1
	) answered on true
	where a.issue_key = $1 and ($2::uuid is null or a.id = $2)
	order by a.created_at, a.id`

func workflowAsksOf(ctx context.Context, q store.Queryer, issue string, id *string) ([]WorkflowAsk, error) {
	rows, err := q.Query(ctx, workflowAsksSQL, issue, id)
	if err != nil {
		return nil, fmt.Errorf("read the asks of %s: %w", issue, err)
	}
	defer rows.Close()
	out := []WorkflowAsk{}
	for rows.Next() {
		var fact WorkflowAsk
		var answer, nodeAnswer []byte
		var openedID, answeredID *int64
		var openedSeq, answeredSeq *int
		var openedAt, answeredAt *time.Time
		var opener, answerer *model.Actor
		if err := rows.Scan(&fact.ID, &fact.Kind, &fact.State, &fact.Author, &fact.Question, &fact.Options, &fact.Multiple,
			&answer, &fact.Resolution, &fact.Approval, &fact.WaitingOnPerson, &fact.WaitingOn, &fact.Revision,
			&openedID, &openedSeq, &openedAt, &opener, &nodeAnswer, &answeredID, &answeredSeq, &answeredAt, &answerer); err != nil {
			return nil, fmt.Errorf("read an ask of %s: %w", issue, err)
		}
		ask, err := asks.ReadAnswer(fact.ID, fact.State, answer, nodeAnswer)
		if err != nil {
			return nil, err
		}
		if nodeAnswer != nil {
			fact.Resolution = ask.Resolution
		}
		fact.State, fact.Answer = ask.State, ask.Answer
		fact.Author = workflowPublicActor(fact.Author)
		fact.Link = workflowAskLink(issue, fact.ID)
		fact.Opened = workflowSource(openedID, openedSeq, openedAt, opener)
		if fact.Answer != nil {
			if answerer != nil && answerer.ID == fact.Answer.User {
				fact.Answered = workflowSource(answeredID, answeredSeq, answeredAt, answerer)
			}
			fact.Answer.Act = workflowPublicActor(model.Actor{Act: fact.Answer.Act}).Act
		}
		if fact.Resolution != nil {
			fact.Resolution.Actor = workflowPublicActor(fact.Resolution.Actor)
		}
		if fact.Approval != nil {
			if fact.Approval.Approved != nil {
				fact.Approval.Approved.By = workflowPublicActor(fact.Approval.Approved.By)
			}
			for _, document := range fact.Approval.Documents {
				if document.RequestedVersion < document.Version {
					fact.WaitingOn = "agent"
					break
				}
			}
		}
		if fact.State != asks.StateOpen {
			fact.WaitingOn = ""
		}
		out = append(out, fact)
	}
	return out, rows.Err()
}

func workflowAnswerFromEvent(raw json.RawMessage) (*model.AskAnswer, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var answer model.AskAnswer
	if err := json.Unmarshal(raw, &answer); err != nil {
		return nil, err
	}
	answer.Act = workflowPublicActor(model.Actor{Act: answer.Act}).Act
	return &answer, nil
}
