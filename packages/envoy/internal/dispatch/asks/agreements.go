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

// Agreement is the mark that a person puts on an answer. AnswerEvents holds its equivalent events
// in chronological order, beginning with the original event. TokenID, TokenName and Session name
// the agent that made the mark for the person, and are nil where the person did.
type Agreement struct {
	Login, AskID                string
	AnswerEvents                []int64
	AnsweredAt                  time.Time
	TokenID, TokenName, Session *string
	SessionProven               bool
}

// Agreed is an agreement as it is stored, with the name of its token.
type Agreed struct {
	At                          time.Time
	TokenID, Session, TokenName *string
	SessionProven               bool
}

// Token is the token or the session through which an agent put the mark on, or nil for the person.
func (a Agreed) Token() *model.MyAgreementToken {
	if a.TokenID == nil && a.Session == nil {
		return nil
	}
	token := &model.MyAgreementToken{}
	if a.TokenID != nil {
		token.TokenID = *a.TokenID
	}
	if a.Session != nil {
		token.Session = *a.Session
		token.SessionProven = a.SessionProven
	}
	if a.TokenName != nil {
		token.TokenName = *a.TokenName
	}
	return token
}

// Agree marks the answer. A person's own mark stands against a later one of an agent.
func Agree(ctx context.Context, tx pgx.Tx, mark Agreement) (Agreed, error) {
	answerEvent := mark.AnswerEvents[0]
	if len(mark.AnswerEvents) > 1 {
		if err := foldAgreementAliases(ctx, tx, mark); err != nil {
			return Agreed{}, fmt.Errorf("move the mark to original answer event %d: %w", answerEvent, err)
		}
	}
	var agreed Agreed
	if err := tx.QueryRow(ctx, `
		with marked as (
			insert into answer_agreements as g (login, ask_id, answer_event_id, answer_at, token_id, session, proved_maker)
			values ($1, $2, $3, $4::timestamptz, $5::text, $6::text,
			        case when $7::boolean then array[$5::text, $6::text] end)
			on conflict (login, answer_event_id) do update
				set token_id = excluded.token_id,
				    session = excluded.session,
				    proved_maker = excluded.proved_maker,
				    agreed_at = case when excluded.token_id is null and excluded.session is null
				                     then excluded.agreed_at else g.agreed_at end
				where (g.token_id is not null or g.session is not null)
				  and (g.token_id, g.session, g.proved_maker)
				      is distinct from (excluded.token_id, excluded.session, excluded.proved_maker)
			returning g.agreed_at, g.token_id, g.session, g.proved_maker
		), mark as (
			select agreed_at, token_id, session, proved_maker from marked
			union all
			select agreed_at, token_id, session, proved_maker from answer_agreements where login = $1 and answer_event_id = $3
			limit 1
		)
		select agreed_at, token_id, session, proved_maker is not null from mark
	`, mark.Login, mark.AskID, answerEvent, mark.AnsweredAt, mark.TokenID, mark.Session, mark.SessionProven).Scan(
		&agreed.At, &agreed.TokenID, &agreed.Session, &agreed.SessionProven); err != nil {
		return Agreed{}, fmt.Errorf("mark the answer event %d records: %w", answerEvent, err)
	}
	if agreed.TokenID != nil && mark.TokenID != nil && *agreed.TokenID == *mark.TokenID {
		agreed.TokenName = mark.TokenName
	}
	return agreed, nil
}

func foldAgreementAliases(ctx context.Context, tx pgx.Tx, mark Agreement) error {
	_, err := tx.Exec(ctx, `
		with aliases as (
			delete from answer_agreements
			where login = $1 and ask_id = $2 and answer_event_id = any($3::bigint[]) and answer_event_id <> $4
			returning token_id, session, agreed_at, proved_maker
		)
		insert into answer_agreements as g (login, ask_id, answer_event_id, answer_at, token_id, session, agreed_at, proved_maker)
		select $1, $2, $4, $5, token_id, session, agreed_at, proved_maker from aliases
		order by (token_id is not null or session is not null), agreed_at
		limit 1
		on conflict (login, answer_event_id) do update
		set token_id = excluded.token_id, session = excluded.session, agreed_at = excluded.agreed_at, proved_maker = excluded.proved_maker
		where ((excluded.token_id is not null or excluded.session is not null), excluded.agreed_at)
		    < ((g.token_id is not null or g.session is not null), g.agreed_at)
	`, mark.Login, mark.AskID, mark.AnswerEvents, mark.AnswerEvents[0], mark.AnsweredAt)
	return err
}

// WithdrawAgreement takes the mark off. An agent cannot take off the person's own mark: then it
// stays, and WithdrawAgreement returns its time.
func WithdrawAgreement(ctx context.Context, tx pgx.Tx, mark Agreement) (kept *time.Time, err error) {
	var at time.Time
	err = tx.QueryRow(ctx, `
		with removed as (
			delete from answer_agreements
			where login = $1 and answer_event_id = any($2::bigint[]) and ask_id = $3
			  and ($4::boolean or token_id is not null or session is not null)
		)
		select agreed_at from answer_agreements
		where login = $1 and answer_event_id = any($2::bigint[]) and ask_id = $3
		  and not $4::boolean and token_id is null and session is null
		order by agreed_at
		limit 1
	`, mark.Login, mark.AnswerEvents, mark.AskID, mark.TokenID == nil && mark.Session == nil).Scan(&at)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("take the mark off the answer event %d records: %w", mark.AnswerEvents[0], err)
	}
	return &at, nil
}

const agreementBlankChars = `U&'\0009\000A\000B\000C\000D\0020\00A0\1680\2000\2001\2002\2003\2004\2005\2006\2007\2008\2009\200A\2028\2029\202F\205F\3000\FEFF'`

const agreementSameValue = `
	e.payload->'previous_answer'->>'at' is not null
	and coalesce(nullif(e.payload#>'{answer,selected}', 'null'::jsonb), '[]'::jsonb)
	    @> coalesce(nullif(e.payload#>'{previous_answer,selected}', 'null'::jsonb), '[]'::jsonb)
	and coalesce(nullif(e.payload#>'{previous_answer,selected}', 'null'::jsonb), '[]'::jsonb)
	    @> coalesce(nullif(e.payload#>'{answer,selected}', 'null'::jsonb), '[]'::jsonb)
	and (case when btrim(e.payload#>>'{answer,text}', ` + agreementBlankChars + `) <> ''
	          then e.payload#>>'{answer,text}' end)
	    is not distinct from
	    (case when btrim(e.payload#>>'{previous_answer,text}', ` + agreementBlankChars + `) <> ''
	          then e.payload#>>'{previous_answer,text}' end)`

func agreementAnswerLineage(filter string) string {
	history := rows.AnswerEvents(`e.payload->>'id' as ask_id, e.id as event_id,
		(e.payload#>>'{answer,at}')::timestamptz as at, e.actor, e.payload#>>'{answer,user}' as login,
		(e.payload#>>'{previous_answer,at}')::timestamptz as previous_at,
		e.payload#>>'{previous_answer,user}' as previous_login,
		(`+agreementSameValue+`) as same_value`, `events e`, filter)
	return `
		with ordered as (
			select history.*, row_number() over chronology as step,
			       not same_value or previous_at is distinct from (lag(at) over chronology)
			           or previous_login is distinct from (lag(login) over chronology) as starts_answer
			from (` + history + `) history
			window chronology as (partition by ask_id order by at, event_id)
		), lineage as (
			select ordered.*,
			       max(step) filter (where starts_answer) over
			           (partition by ask_id order by step rows unbounded preceding) as original_step,
			       min(step) filter (where starts_answer) over
			           (partition by ask_id order by step rows between 1 following and unbounded following) as change_step
			from ordered
		)
		select l.ask_id, l.event_id, l.at, l.login, original.event_id as original_event_id, original.at as original_at,
		       change.event_id as change_id, change.at as change_at, change.actor as change_actor
		from lineage l
		join ordered original on original.ask_id = l.ask_id and original.step = l.original_step
		left join ordered change on change.ask_id = l.ask_id and change.step = l.change_step`
}

var agreementLineage = `
	with lineage as materialized (
		` + agreementAnswerLineage(`e.payload->>'id' = $1`) + `
	)
	select array_agg(l.event_id order by l.at, l.event_id), min(l.at)
	from lineage l join lineage current_answer using (original_event_id)
	where current_answer.at = $2 and current_answer.login = $3 and l.at <= current_answer.at`

// Marked identifies an answer event and gives the chronological events of the current same-value answer.
type Marked struct {
	Found      bool
	Current    []int64
	OriginalAt *time.Time
}

// HoldMarked locks the ask's owner before checking the named event and the current answer's lineage.
func HoldMarked(ctx context.Context, tx pgx.Tx, owner store.Owner, askID string, event int64) (Marked, error) {
	var state string
	var found *int64
	var answer, nodeAnswer []byte
	err := store.LockOwnerAndRead(ctx, tx, owner, `
		select x.event_id, a.state, a.answer, `+rows.NodeAnswerColumn("a")+`
		from asks a
		left join (
			`+rows.AnswerEvents(`e.id as event_id`, `events e`, `e.payload->>'id' = $2`)+`
		) x on x.event_id = $3
		where a.id = $1
	`, []any{askID, askID, event}, &found, &state, &answer, &nodeAnswer)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Marked{}, ErrNone
	case err != nil:
		return Marked{}, err
	case found == nil:
		return Marked{}, nil
	}
	marked := Marked{Found: true}
	ask, err := ReadAnswer(askID, state, answer, nodeAnswer)
	if err != nil || ask.State != StateAnswered || ask.Answer == nil {
		return marked, err
	}
	if err := tx.QueryRow(ctx, agreementLineage, askID, ask.Answer.At, ask.Answer.User).Scan(&marked.Current, &marked.OriginalAt); err != nil {
		return Marked{}, fmt.Errorf("read the answer lineage of ask %s: %w", askID, err)
	}
	return marked, nil
}

// Agreements reads the person's marks on visible asks, newest first, with the total before paging.
// If ids is supplied, it restricts the list to those asks.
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
		var row model.MyAgreementRow
		var markedAnswer, askAnswer, nodeAnswer, changedBy []byte
		var askState string
		var changeID *int64
		var changeAt *time.Time
		var agreed Agreed
		if err := found.Scan(&row.AskID, &row.AnswerEventID, &row.AnswerAt, &row.AgreedAt, &markedAnswer,
			&askState, &askAnswer, &nodeAnswer, &changeID, &changeAt, &changedBy, &agreed.TokenID, &agreed.Session,
			&agreed.SessionProven, &total); err != nil {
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
		if !row.Current && markedAnswer != nil && ask.State == StateAnswered && ask.Answer != nil {
			row.Current = ask.Answer.At.After(markedAt) && (changeAt == nil || changeAt.After(ask.Answer.At))
		}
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
	with marks as materialized (
		select g.*
		from answer_agreements g
		where g.login = $1 and ($2::uuid[] is null or g.ask_id = any($2::uuid[]))` + seen + `
	), lineage as (
		` + agreementAnswerLineage(`e.payload->>'id' in (select ask_id::text from marks)`) + `
	), canonical as (
		select distinct on (m.ask_id, coalesce(l.original_event_id, m.answer_event_id))
		       m.ask_id, coalesce(l.original_event_id, m.answer_event_id) as answer_event_id,
		       coalesce(l.original_at, m.answer_at) as answer_at, m.agreed_at, m.token_id, m.session, m.proved_maker,
		       l.change_id, l.change_at, l.change_actor
		from marks m
		left join lineage l on l.ask_id = m.ask_id::text and l.event_id = m.answer_event_id
		order by m.ask_id, coalesce(l.original_event_id, m.answer_event_id),
		         (m.token_id is not null or m.session is not null), m.agreed_at, m.answer_event_id
	), page as (
		select *, count(*) over () as total from canonical
		order by agreed_at desc, answer_event_id desc
		limit $3 offset $4
	)
	select g.ask_id::text, g.answer_event_id, g.answer_at, g.agreed_at, marked.payload->'answer',
	       a.state, a.answer, ` + rows.NodeAnswerColumn("a") + `,
	       g.change_id, g.change_at, g.change_actor, g.token_id, g.session, g.proved_maker is not null, g.total
	from page g
	join asks a on a.id = g.ask_id
	left join events marked on marked.id = g.answer_event_id
	order by g.agreed_at desc, g.answer_event_id desc`
}
