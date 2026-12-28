package asks

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Agreement is the mark that a person puts on an answer. TokenID and Session name the agent that
// puts it on for the person, and are nil where the person does.
type Agreement struct {
	Login, AskID     string
	AnswerEvent      int64
	AnsweredAt       string
	TokenID, Session *string
}

// Agreed is an agreement as it is stored, with the name of its token.
type Agreed struct {
	At                          time.Time
	TokenID, Session, TokenName *string
}

// Agree marks the answer. A person's own mark stands against a later one of an agent.
func Agree(ctx context.Context, tx pgx.Tx, mark Agreement) (Agreed, error) {
	var agreed Agreed
	if err := tx.QueryRow(ctx, `
		with marked as (
			insert into answer_agreements as g (login, ask_id, answer_event_id, answer_at, token_id, session)
			values ($1, $2, $3, $4::timestamptz, $5::text, $6::text)
			on conflict (login, answer_event_id) do update
				set token_id = excluded.token_id,
				    session = excluded.session,
				    agreed_at = case when excluded.token_id is null and excluded.session is null
				                     then excluded.agreed_at else g.agreed_at end
				where (g.token_id is not null or g.session is not null)
				  and (g.token_id, g.session) is distinct from (excluded.token_id, excluded.session)
			returning g.agreed_at, g.token_id, g.session
		), mark as (
			select agreed_at, token_id, session from marked
			union all
			select agreed_at, token_id, session from answer_agreements where login = $1 and answer_event_id = $3
			limit 1
		)
		select m.agreed_at, m.token_id, m.session, t.name
		from mark m
		left join agent_tokens t on t.id::text = m.token_id
	`, mark.Login, mark.AskID, mark.AnswerEvent, mark.AnsweredAt, mark.TokenID, mark.Session).Scan(
		&agreed.At, &agreed.TokenID, &agreed.Session, &agreed.TokenName); err != nil {
		return Agreed{}, fmt.Errorf("mark the answer event %d records: %w", mark.AnswerEvent, err)
	}
	return agreed, nil
}

// WithdrawAgreement takes the mark off. An agent cannot take off the person's own mark: then it
// stays, and WithdrawAgreement returns its time.
func WithdrawAgreement(ctx context.Context, tx pgx.Tx, mark Agreement) (kept *time.Time, err error) {
	var at time.Time
	err = tx.QueryRow(ctx, `
		with removed as (
			delete from answer_agreements
			where login = $1 and answer_event_id = $2 and ask_id = $3
			  and ($4::boolean or token_id is not null or session is not null)
		)
		select agreed_at from answer_agreements
		where login = $1 and answer_event_id = $2 and ask_id = $3
		  and not $4::boolean and token_id is null and session is null
	`, mark.Login, mark.AnswerEvent, mark.AskID, mark.TokenID == nil && mark.Session == nil).Scan(&at)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("take the mark off the answer event %d records: %w", mark.AnswerEvent, err)
	}
	return &at, nil
}
