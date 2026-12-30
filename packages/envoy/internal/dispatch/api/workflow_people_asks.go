package api

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var workflowAsksSQL = `
	select a.id::text, a.kind, a.row_state, a.author, a.question, a.options, a.multiple, a.row_answer, a.row_resolution,
	       a.approval, a.person, a.turn,
	       coalesce(revision.seq, 0), origin.id, origin.seq, origin.created_at, origin.actor,
	       a.node_answer,
	       answered.id, answered.seq, answered.created_at, answered.actor
	from ` + askrows.Judged(
	askrows.ID, askrows.IssueKey, askrows.CreatedAt, askrows.Kind, askrows.RowState, askrows.Author, askrows.Question,
	askrows.Options, askrows.Multiple, askrows.RowAnswer, askrows.RowResolution, askrows.Approval, askrows.Person,
	askrows.Turn, askrows.NodeAnswer, askrows.AnsweredAtText,
) + ` a
	left join lateral (
		select e.id, e.seq, e.created_at, e.actor from events e
		where e.payload->>'id' = a.id::text and e.issue_key = $1 and e.type = 'ask.opened' and e.created_at is not null
		order by e.id limit 1
	) origin on true
	left join lateral (
		select e.seq from events e
		where e.payload->>'id' = a.id::text and e.issue_key = $1 and e.type in ` + workflowstore.WorkflowAskRevisionEventsSQL + ` and e.created_at is not null
		order by e.id desc limit 1
	) revision on true
	left join lateral (
		select e.id, e.seq, e.created_at, e.actor from events e
		where e.payload->>'id' = a.id::text and e.issue_key = $1 and e.type = 'ask.answered' and e.created_at is not null
		  and e.payload->'answer'->>'at' = a.answered_at_text
		  and e.actor->>'kind' = 'user' and e.actor->>'id' = e.payload->'answer'->>'user'
		order by e.id limit 1
	) answered on true
	where a.issue_key = $1 and ($2::uuid is null or a.id = $2)
	order by a.created_at, a.id`

func workflowAsksOf(ctx context.Context, q core.Queryer, issue string, id *string) ([]workflowstore.WorkflowAsk, error) {
	rows, err := q.Query(ctx, workflowAsksSQL, issue, id)
	if err != nil {
		return nil, fmt.Errorf("read the asks of %s: %w", issue, err)
	}
	defer rows.Close()
	out := []workflowstore.WorkflowAsk{}
	for rows.Next() {
		var fact workflowstore.WorkflowAsk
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
		fact.Author = workflowstore.WorkflowPublicActor(fact.Author)
		fact.Link = workflowstore.WorkflowAskLink(issue, fact.ID)
		fact.Opened = workflowstore.NewWorkflowPeopleSource(openedID, openedSeq, openedAt, opener)
		if fact.Answer != nil {
			if answerer != nil && answerer.ID == fact.Answer.User {
				fact.Answered = workflowstore.NewWorkflowPeopleSource(answeredID, answeredSeq, answeredAt, answerer)
			}
			fact.Answer.Act = workflowstore.WorkflowPublicActor(model.Actor{Act: fact.Answer.Act}).Act
		}
		if fact.Resolution != nil {
			fact.Resolution.Actor = workflowstore.WorkflowPublicActor(fact.Resolution.Actor)
		}
		if fact.Approval != nil {
			if fact.Approval.Approved != nil {
				fact.Approval.Approved.By = workflowstore.WorkflowPublicActor(fact.Approval.Approved.By)
			}
		}
		if fact.State != asks.StateOpen {
			fact.WaitingOn = ""
		}
		out = append(out, fact)
	}
	return out, rows.Err()
}

func readWorkflowAsk(ctx context.Context, q core.Queryer, issue, id string) (workflowstore.WorkflowAsk, error) {
	asks, err := workflowAsksOf(ctx, q, issue, &id)
	if err != nil {
		return workflowstore.WorkflowAsk{}, err
	}
	if len(asks) == 0 {
		return workflowstore.WorkflowAsk{}, pgx.ErrNoRows
	}
	return asks[0], nil
}
