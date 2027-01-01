// Package askstest settles an ask at once and with no event, for the seed of a test database and for
// a test of an ask in a state that the server's own endings (asks.Settle) do not reach.
package askstest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SettleAtOnce writes change into the row and the node of an ask, under the lock of the ask's row
// alone. The facts of the answer name change.Event as their cause. Where change.Held is set, it
// takes those facts instead, for a caller that appends the event (graphstore.Caused).
func SettleAtOnce(ctx context.Context, tx pgx.Tx, askID string, change asks.Change) (asks.Ask, error) {
	var state string
	var answer *model.AskAnswer
	var resolution *model.AskResolution
	var node []struct {
		Kind   string `json:"kind"`
		ToKind string `json:"to_kind"`
		ToID   string `json:"to_id"`
	}
	err := tx.QueryRow(ctx, `
		select k.state, k.answer, k.resolution, `+rows.NodeAnswerColumn("k")+`
		from asks k where k.id = $1::uuid for no key update of k
	`, askID).Scan(&state, &answer, &resolution, &node)
	if errors.Is(err, pgx.ErrNoRows) {
		return asks.Ask{}, fmt.Errorf("settle ask %s: no such ask", askID)
	}
	if err != nil {
		return asks.Ask{}, fmt.Errorf("read what ask %s holds of its answer: %w", askID, err)
	}
	if change.From != "" && state != change.From {
		return asks.Ask{}, fmt.Errorf("settle ask %s from %s: it is %s", askID, change.From, state)
	}

	var stated graphstore.Uncaused
	// The column is null where the ask's row names no node.
	if node != nil {
		values, relations := map[string]string{}, map[string][]string{}
		for _, fact := range node {
			if fact.ToKind == graphstore.KindValue {
				values[fact.Kind] = fact.ToID
			} else {
				relations[fact.Kind] = append(relations[fact.Kind], fact.ToID)
			}
		}
		people, facts, err := asks.AnswerFacts(askID, change, values, relations)
		if err != nil {
			return asks.Ask{}, err
		}
		for index := range facts {
			facts[index].Changes = true
		}
		stated = graphstore.PlanUncaused(people, facts)
	}
	if change.Held != nil {
		*change.Held = stated
	}

	settled := asks.Ask{ID: askID, State: change.State, Answer: change.Answer, Resolution: change.Resolution}
	if change.KeepAnswer {
		settled.Answer = answer
	}
	if change.KeepResolution {
		settled.Resolution = resolution
	}
	newAnswer, err := encodedAnswer(change.Answer)
	if err != nil {
		return asks.Ask{}, fmt.Errorf("encode the answer of ask %s: %w", askID, err)
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, stated)
		if change.Held == nil {
			graphstore.QueueCaused(b, stated, change.Event)
		}
		b.Queue("write the answer state of ask "+askID, `
			update asks
			set state = $2,
			    answer = case when $3 then answer else $4::jsonb end,
			    resolution = case when $5 then resolution else $6::jsonb end
			where id = $1::uuid
		`, askID, change.State, change.KeepAnswer, newAnswer, change.KeepResolution, change.Resolution).Exec(func(tag pgconn.CommandTag) error {
			if tag.RowsAffected() != 1 {
				return fmt.Errorf("settle ask %s: the update changed %d rows", askID, tag.RowsAffected())
			}
			return nil
		})
		return nil
	}); err != nil {
		return asks.Ask{}, err
	}
	return settled, nil
}

// encodedAnswer stores an answer that chose no option with an empty list, as the server does.
func encodedAnswer(answer *model.AskAnswer) ([]byte, error) {
	if answer == nil {
		return nil, nil
	}
	stored := *answer
	if stored.Selected == nil {
		stored.Selected = []string{}
	}
	return json.Marshal(stored)
}
