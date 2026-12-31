package asks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Agreement is the mark that a person puts on an answer. TokenID and Session name the agent that
// puts it on for the person, and are nil where the person does. TokenName is the name of that token.
type Agreement struct {
	Login, AskID                string
	AnswerEvent                 int64
	AnsweredAt                  string
	TokenID, TokenName, Session *string
}

// Agreed is an agreement as it is stored, with the name of its token.
type Agreed struct {
	At                          time.Time
	TokenID, Session, TokenName *string
}

// Token is the token or the session through which an agent put the mark on, or nil for the person.
func (a Agreed) Token() *model.MyAgreementToken {
	if a.TokenID == nil && a.Session == nil {
		return nil
	}
	token := &model.MyAgreementToken{}
	if a.Session != nil {
		token.Session = *a.Session
	}
	if a.TokenName != nil {
		token.TokenName = *a.TokenName
	}
	return token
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
		select agreed_at, token_id, session from mark
	`, mark.Login, mark.AskID, mark.AnswerEvent, mark.AnsweredAt, mark.TokenID, mark.Session).Scan(
		&agreed.At, &agreed.TokenID, &agreed.Session); err != nil {
		return Agreed{}, fmt.Errorf("mark the answer event %d records: %w", mark.AnswerEvent, err)
	}
	if agreed.TokenID != nil {
		agreed.TokenName = mark.TokenName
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

// Marked is an answer that a person marks, beside the ask as it is now.
type Marked struct {
	Ask Ask
	// Answer is what the event recorded, or nil where it records no answer of the ask, and At its
	// time as the event holds it.
	Answer *model.AskAnswer
	At     string
}

// HoldMarked locks the owner of the ask, and in the same round trip reads the answer that the event
// records. It fails with pgx.ErrNoRows where there is no ask.
func HoldMarked(ctx context.Context, tx pgx.Tx, owner store.Owner, askID string, event int64) (Marked, error) {
	var state string
	var at *string
	var recorded, answer, nodeAnswer []byte
	if err := store.LockOwnerAndRead(ctx, tx, owner, `
		select x.answer, x.answer->>'at', a.state, a.answer, `+rows.NodeAnswerColumn("a")+`
		from asks a
		left join (
			`+rows.AnswerEvents(`e.id as event_id, e.payload->'answer' as answer`, `events e`, `e.payload->>'id' = $2`)+`
		) x on x.event_id = $3
		where a.id = $1
	`, []any{askID, askID, event}, &recorded, &at, &state, &answer, &nodeAnswer); err != nil {
		return Marked{}, err
	}
	if recorded == nil || at == nil {
		return Marked{}, nil
	}
	marked := Marked{Answer: new(model.AskAnswer), At: *at}
	if err := json.Unmarshal(recorded, marked.Answer); err != nil {
		return Marked{}, fmt.Errorf("decode the answer event %d records: %w", event, err)
	}
	var err error
	marked.Ask, err = ReadAnswer(askID, state, answer, nodeAnswer)
	return marked, err
}

// Agreements are the marks that a person put on the answers of asks that viewer reads, the newest
// first, on the asks with the ids or, where ids is nil, on any, with how many there are beside the page.
func (r *Reads) Agreements(ctx context.Context, login string, viewer model.Viewer, ids []string, page Page) (marks []model.MyAgreementRow, total int, err error) {
	marks = []model.MyAgreementRow{}
	statement, args := agreementsOf(""), []any{login, ids, page.Limit, page.Offset}
	if !access.SeesEveryRow(viewer) {
		statement = agreementsOf(` and exists (select from ` + rows.Sight("$5") + ` seen where seen.id = g.ask_id and seen.sees)`)
		args = append(args, access.VisibilityArgument(viewer))
	}
	found, err := r.db.Query(ctx, statement, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list my agreements: %w", err)
	}
	defer found.Close()
	made := map[int]string{}
	for found.Next() {
		if values := found.RawValues(); values[0] == nil {
			dest := make([]any, len(values))
			dest[len(values)-1] = &total
			if err := found.Scan(dest...); err != nil {
				return nil, 0, fmt.Errorf("scan how many my agreements are: %w", err)
			}
			continue
		}
		var row model.MyAgreementRow
		var markedAnswer, askAnswer, nodeAnswer, changedBy []byte
		var askState string
		var changeID *int64
		var changeAt *time.Time
		var agreed Agreed
		if err := found.Scan(&row.AskID, &row.AnswerEventID, &row.AnswerAt, &row.AgreedAt, &markedAnswer,
			&askState, &askAnswer, &nodeAnswer, &changeID, &changeAt, &changedBy, &agreed.TokenID, &agreed.Session, &total); err != nil {
			return nil, 0, fmt.Errorf("scan my agreement: %w", err)
		}
		row.ThroughToken = agreed.Token()
		if agreed.TokenID != nil {
			made[len(marks)] = *agreed.TokenID
		}
		markedAt := row.AnswerAt
		if markedAnswer != nil {
			var marked model.AskAnswer
			if err := json.Unmarshal(markedAnswer, &marked); err != nil {
				return nil, 0, fmt.Errorf("decode the answer event %d records: %w", row.AnswerEventID, err)
			}
			markedAt = marked.At
		}
		ask, err := ReadAnswer(row.AskID, askState, askAnswer, nodeAnswer)
		if err != nil {
			return nil, 0, err
		}
		row.Current = AnswerStands(ask, markedAt)
		if changeID != nil {
			change := &model.MyAgreementChange{AnswerEventID: *changeID, At: *changeAt}
			if err := json.Unmarshal(changedBy, &change.By); err != nil {
				return nil, 0, fmt.Errorf("decode the actor of answer event %d: %w", *changeID, err)
			}
			row.Change = change
		}
		marks = append(marks, row)
	}
	if err := found.Err(); err != nil {
		return nil, 0, fmt.Errorf("list my agreements: %w", err)
	}
	return marks, total, r.nameTokens(ctx, login, marks, made)
}

func (r *Reads) nameTokens(ctx context.Context, login string, marks []model.MyAgreementRow, made map[int]string) error {
	if len(made) == 0 {
		return nil
	}
	names, err := access.TokenNames(ctx, r.db, login, slices.Collect(maps.Values(made)))
	if err != nil {
		return err
	}
	for index, id := range made {
		marks[index].ThroughToken.TokenName = names[id]
	}
	return nil
}

func agreementsOf(seen string) string {
	return `
	with mine as (
		select g.ask_id, g.answer_event_id, g.answer_at, g.agreed_at, g.token_id, g.session
		from answer_agreements g
		where g.login = $1 and ($2::uuid[] is null or g.ask_id = any($2::uuid[]))` + seen + `
	), counted as (
		select count(*) as total from mine
	), page as (
		select mine.* from mine
		order by mine.agreed_at desc, mine.answer_event_id desc
		limit $3 offset $4
	)
	select g.ask_id::text, g.answer_event_id, g.answer_at, g.agreed_at, marked.payload->'answer',
	       a.state, a.answer, ` + rows.NodeAnswerColumn("a") + `,
	       change.event_id, change.at, change.actor, g.token_id, g.session, counted.total
	from counted
	left join (page g join asks a on a.id = g.ask_id) on true
	left join events marked on marked.id = g.answer_event_id
	left join lateral (
		select x.event_id, x.at, x.actor
		from (
			` + rows.AnswerEvents(`e.id as event_id, (e.payload->'answer'->>'at')::timestamptz as at, e.actor as actor`,
		`events e`, `e.payload->>'id' = g.ask_id::text`) + `
		) x
		where x.at > g.answer_at
		order by x.at, x.event_id
		limit 1
	) change on true
	order by g.agreed_at desc, g.answer_event_id desc`
}
