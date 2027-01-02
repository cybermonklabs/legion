package asks

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Decision is a person's answer to an ask or their decline of it, as its event holds it.
type Decision struct {
	Event int64
	// Recorded is the time of the transaction that wrote the event, which the reviews of the same act have too.
	Recorded time.Time
	// Answer is nil for a decline, and Decline is nil for an answer.
	Answer  *model.AskAnswer
	Decline *model.AskResolution
}

// ID is the id under which the answers of Dispatch list the decision.
func (d Decision) ID() string { return strconv.FormatInt(d.Event, 10) }

// At is the time that the ask itself keeps of the decision.
func (d Decision) At() time.Time {
	if d.Answer != nil {
		return d.Answer.At
	}
	return d.Decline.At
}

// By is the login of the person who decided.
func (d Decision) By() string {
	if d.Answer != nil {
		return d.Answer.User
	}
	return d.Decline.Actor.ID
}

var decisionsStatement = `
	with decided as materialized (
		select e.id, e.type, e.payload, e.actor, e.created_at
		from events e
		where e.type in ('ask.opened', 'ask.edited', 'ask.answered', 'ask.resolved') and e.payload->>'id' = $1
	)
	select given.* from (` + rows.AnswerEvents(`e.id, e.created_at, e.payload->'answer' as answer, null::jsonb as decline`, `decided e`, `true`) + `) given
	union all
	select e.id, e.created_at, null::jsonb, e.payload->'resolution'
	from decided e
	where e.type = 'ask.resolved' and e.payload->'resolution'->>'kind' = '` + model.AskResolutionDeclined + `'
	order by 1`

// DecisionsUnchecked reads what people decided of an ask, the oldest first.
//
// It names every type of events_ask_payload_id, since for fewer of them Postgres also reads all of events_issue_ask_turns.
func DecisionsUnchecked(ctx context.Context, q store.Queryer, askID string) ([]Decision, error) {
	found, err := q.Query(ctx, decisionsStatement, askID)
	if err != nil {
		return nil, fmt.Errorf("read the decisions of ask %s: %w", askID, err)
	}
	defer found.Close()
	var decisions []Decision
	for found.Next() {
		var decision Decision
		var answer, decline []byte
		if err := found.Scan(&decision.Event, &decision.Recorded, &answer, &decline); err != nil {
			return nil, fmt.Errorf("scan a decision of ask %s: %w", askID, err)
		}
		stored, into := answer, any(&decision.Answer)
		if answer == nil {
			stored, into = decline, &decision.Decline
		}
		if err := json.Unmarshal(stored, into); err != nil {
			return nil, fmt.Errorf("decode the decision of event %d: %w", decision.Event, err)
		}
		decisions = append(decisions, decision)
	}
	if err := found.Err(); err != nil {
		return nil, fmt.Errorf("read the decisions of ask %s: %w", askID, err)
	}
	return decisions, nil
}
