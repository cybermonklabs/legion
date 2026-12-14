package asks

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// OrderAnswer is one answered question ask, read for a reader that may not import the model (the
// merge bot reads a person's order this way): the ask's own words and the answer's choice, and
// Dispatch's judgement of who gave the answer and under which scope.
type OrderAnswer struct {
	AskID, IssueKey, Question string
	// Options are the ask's option labels, in order.
	Options []string
	// Answered is that the ask holds an answer; Selected, Text and AnsweredAt are that answer's.
	Answered   bool
	Selected   []string
	Text       *string
	AnsweredAt time.Time
	// AnswerEventID is the ask.answered event that recorded this answer, 0 where none matches it.
	AnswerEventID int64
	// ProvenPerson is that the event's actor is the proven person the answer names
	// (model.CanonicalLogin of both).
	ProvenPerson bool
	// ApproveScope is that the event's act is the answer's and holds the approve scope
	// (model.ActorAct.Holds, under which a person at a browser holds every scope), the scope an
	// approval request's answer needs.
	ApproveScope bool
	// ReadError names a part of the row that could not be decoded; the judgements are then false.
	ReadError string
}

// OrderAnswers reads every answered question ask whose question starts with prefix, oldest ask id
// first, with the ask.answered event that recorded its stored answer: the earliest one whose
// answer is the stored one, a restored event excluded.
func OrderAnswers(ctx context.Context, pool *store.Pool, prefix string) ([]OrderAnswer, error) {
	rows, err := pool.Query(ctx, `
		select a.id::text, coalesce(a.issue_key, ''), a.question, a.options, a.answer, e.actor, coalesce(e.id, 0)
		from asks a
		left join lateral (
			select e.id, e.actor from events e
			where e.type = 'ask.answered' and e.payload->>'id' = a.id::text
			  and coalesce(e.payload->>'restored', 'false') <> 'true'
			  and case when jsonb_typeof(e.payload->'answer') = 'object'
			                 and jsonb_typeof(a.answer) = 'object'
			           then ((e.payload->'answer') - 'id'::text) = (a.answer - 'id'::text)
			           else false end
			order by e.id asc limit 1
		) e on true
		where a.kind = 'question' and a.state = 'answered' and starts_with(a.question, $1)
		order by a.id`, prefix)
	if err != nil {
		return nil, fmt.Errorf("read order asks: %w", err)
	}
	defer rows.Close()
	var answers []OrderAnswer
	for rows.Next() {
		var answer OrderAnswer
		var options, stored, actor []byte
		if err := rows.Scan(&answer.AskID, &answer.IssueKey, &answer.Question, &options, &stored, &actor, &answer.AnswerEventID); err != nil {
			return nil, fmt.Errorf("scan order ask: %w", err)
		}
		judgeOrderAnswer(&answer, options, stored, actor)
		answers = append(answers, answer)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read order asks: %w", err)
	}
	return answers, nil
}

// judgeOrderAnswer decodes an order ask's options, stored answer and answering actor into answer,
// and judges who answered.
func judgeOrderAnswer(answer *OrderAnswer, options, stored, actor []byte) {
	var labels []model.AskOption
	var given *model.AskAnswer
	var by model.Actor
	for _, field := range []struct {
		name  string
		data  []byte
		value any
	}{
		{"options", options, &labels},
		{"answer", stored, &given},
		{"answer actor", actor, &by},
	} {
		if len(field.data) == 0 {
			continue
		}
		if err := json.Unmarshal(field.data, field.value); err != nil {
			answer.ReadError = fmt.Sprintf("%s: %v", field.name, err)
			return
		}
	}
	for _, option := range labels {
		answer.Options = append(answer.Options, option.Label)
	}
	if given == nil {
		return
	}
	answer.Answered, answer.Selected, answer.Text, answer.AnsweredAt = true, given.Selected, given.Text, given.At
	answer.ProvenPerson = given.User != "" && by.Kind == "user" && by.Proven && model.CanonicalLogin(by.ID) == model.CanonicalLogin(given.User)
	answer.ApproveScope = reflect.DeepEqual(by.Act, given.Act) && given.Act.Holds(model.ScopeApprove)
}
