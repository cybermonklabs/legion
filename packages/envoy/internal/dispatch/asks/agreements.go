package asks

import (
	"context"
	"encoding/json"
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

// Agreed is an agreement as it is stored, with the name of its token. Changed says that Agree wrote it.
type Agreed struct {
	At                          time.Time
	TokenID, Session, TokenName *string
	Changed                     bool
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
			select agreed_at, token_id, session, true as changed from marked
			union all
			select agreed_at, token_id, session, false from answer_agreements where login = $1 and answer_event_id = $3
			limit 1
		)
		select agreed_at, token_id, session, changed from mark
	`, mark.Login, mark.AskID, mark.AnswerEvent, mark.AnsweredAt, mark.TokenID, mark.Session).Scan(
		&agreed.At, &agreed.TokenID, &agreed.Session, &agreed.Changed); err != nil {
		return Agreed{}, fmt.Errorf("mark the answer event %d records: %w", mark.AnswerEvent, err)
	}
	if agreed.TokenID != nil {
		agreed.TokenName = mark.TokenName
	}
	return agreed, nil
}

// WithdrawAgreement takes the mark off, and says whether there was one to take. An agent cannot take off
// the person's own mark: then it stays, and WithdrawAgreement returns its time.
func WithdrawAgreement(ctx context.Context, tx pgx.Tx, mark Agreement) (kept *time.Time, removed bool, err error) {
	if err := tx.QueryRow(ctx, `
		with removed as (
			delete from answer_agreements
			where login = $1 and answer_event_id = $2 and ask_id = $3
			  and ($4::boolean or token_id is not null or session is not null)
			returning login
		)
		select (select agreed_at from answer_agreements
			where login = $1 and answer_event_id = $2 and ask_id = $3
			  and not $4::boolean and token_id is null and session is null),
			exists (select from removed)
	`, mark.Login, mark.AnswerEvent, mark.AskID, mark.TokenID == nil && mark.Session == nil).Scan(&kept, &removed); err != nil {
		return nil, false, fmt.Errorf("take the mark off the answer event %d records: %w", mark.AnswerEvent, err)
	}
	return kept, removed, nil
}

// Marked is an answer that a person marks, beside the ask as it is now.
type Marked struct {
	Ask Ask
	// Answer is what the event recorded, or nil where it records no answer of the ask, and At its
	// time as the event holds it.
	Answer *model.AskAnswer
	At     string
}

var markedStatement = `
	select x.answer, x.answer->>'at', a.state, a.answer, ` + rows.NodeAnswerColumn("a") + `
	from asks a
	left join (
		` + rows.AnswerEvents(`e.id as event_id, e.payload->'answer' as answer`, `events e`, `e.payload->>'id' = $2`) + `
	) x on x.event_id = $3
	where a.id = $1`

// HoldMarked locks the owner of the ask, and in the same round trip reads the answer that the event
// records. It fails with pgx.ErrNoRows where there is no ask.
func HoldMarked(ctx context.Context, tx pgx.Tx, owner store.Owner, askID string, event int64) (Marked, error) {
	return readMarked(askID, event, func(dest ...any) error {
		return store.LockOwnerAndRead(ctx, tx, owner, markedStatement, []any{askID, askID, event}, dest...)
	})
}

// ReadMarked is HoldMarked for a transaction that holds the owner of the ask already.
func ReadMarked(ctx context.Context, tx pgx.Tx, askID string, event int64) (Marked, error) {
	return readMarked(askID, event, tx.QueryRow(ctx, markedStatement, askID, askID, event).Scan)
}

func readMarked(askID string, event int64, scan func(dest ...any) error) (Marked, error) {
	var state string
	var at *string
	var recorded, answer, nodeAnswer []byte
	if err := scan(&recorded, &at, &state, &answer, &nodeAnswer); err != nil {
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

// NamedAnswer is an answer of an ask. Event is the event that Agree marks it under, the first that
// recorded it, and Named the event that the caller named it by.
type NamedAnswer struct {
	Named, Event         int64
	AskID                string
	At                   time.Time
	IssueKey, ArtifactID *string
}

// NamedAnswers are the answers that the events record, of the asks that viewer reads, by the event
// that names each.
func NamedAnswers(ctx context.Context, q store.Queryer, viewer model.Viewer, events []int64) (map[int64]NamedAnswer, error) {
	statement, args := namedAnswersOf(rows.Judged(rows.ID, rows.IssueKey, rows.ArtifactID)), []any{events}
	if !access.SeesEveryRow(viewer) {
		statement = namedAnswersOf(rows.Seen("$2", rows.ID, rows.IssueKey, rows.ArtifactID))
		args = append(args, access.VisibilityArgument(viewer))
	}
	found, err := q.Query(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("read the answers that events record: %w", err)
	}
	named := map[int64]NamedAnswer{}
	var answer NamedAnswer
	if _, err := pgx.ForEachRow(found, []any{&answer.Named, &answer.Event, &answer.At, &answer.AskID, &answer.IssueKey, &answer.ArtifactID}, func() error {
		named[answer.Named] = answer
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the answers that events record: %w", err)
	}
	return named, nil
}

func namedAnswersOf(seen string) string {
	return `
	select n.id, x.event_id, x.at, a.id::text, a.issue_key, a.artifact_id::text
	from events n
	cross join lateral (
		` + rows.AnswerEvents(`e.id as event_id, (e.payload->'answer'->>'at')::timestamptz as at`, `events e`,
		`e.payload->>'id' = n.payload->>'id' and e.payload->'answer'->>'at' = n.payload->'answer'->>'at'`) + `
	) x
	join ` + seen + ` a on a.id = (n.payload->>'id')::uuid
	where n.id = any($1::bigint[]) and n.type = 'ask.answered'`
}

// AgreedAnswer is a mark that a person put on an answer, with the token through which an agent did. Current says
// that the ask still holds that answer.
type AgreedAnswer struct {
	AskID        string
	Event        int64
	AnswerAt, At time.Time
	Current      bool
	Token        *model.MyAgreementToken
}

// AgreedAnswers are the marks that Agreements lists, in its order, on any answer or, where events is not nil, on the
// answers that Agree marks under those events, with how many there are beside the page.
func (r *Reads) AgreedAnswers(ctx context.Context, login string, viewer model.Viewer, events []int64, page Page) (marks []AgreedAnswer, total int, err error) {
	args, match := []any{login, page.Limit, page.Offset}, ""
	if events != nil {
		args, match = append(args, events), ` and g.answer_event_id = any($4)`
	}
	if !access.SeesEveryRow(viewer) {
		args = append(args, access.VisibilityArgument(viewer))
		match += agreementSeen(fmt.Sprintf("$%d", len(args)))
	}
	found, err := r.db.Query(ctx, agreedAnswersOf(match), args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list the agreed answers: %w", err)
	}
	defer found.Close()
	made := map[int]string{}
	var tokens []*model.MyAgreementToken
	for found.Next() {
		if found.RawValues()[1] == nil {
			if err := found.Scan(append([]any{&total}, make([]any, len(found.RawValues())-1)...)...); err != nil {
				return nil, 0, fmt.Errorf("count the agreed answers: %w", err)
			}
			continue
		}
		var mark AgreedAnswer
		var agreed Agreed
		var ask agreedAsk
		if err := found.Scan(&total, &mark.AskID, &mark.Event, &mark.AnswerAt, &mark.At, &agreed.TokenID, &agreed.Session,
			&ask.marked, &ask.state, &ask.answer, &ask.nodeAnswer); err != nil {
			return nil, 0, fmt.Errorf("scan an agreed answer: %w", err)
		}
		if mark.Current, err = ask.holds(mark.AskID, mark.Event, mark.AnswerAt); err != nil {
			return nil, 0, err
		}
		mark.Token = agreed.Token()
		if agreed.TokenID != nil {
			made[len(tokens)] = *agreed.TokenID
		}
		marks, tokens = append(marks, mark), append(tokens, mark.Token)
	}
	if err := found.Err(); err != nil {
		return nil, 0, fmt.Errorf("list the agreed answers: %w", err)
	}
	return marks, total, r.nameTokens(ctx, login, tokens, made)
}

func agreedAnswersOf(match string) string {
	return `
	with agreed as (
		select g.ask_id, g.answer_event_id, g.answer_at, g.agreed_at, g.token_id, g.session
		from answer_agreements g
		where g.login = $1` + match + `
	)
	select counted.total, g.ask_id::text, g.answer_event_id, g.answer_at, g.agreed_at, g.token_id, g.session, ` + agreedAskColumns + `
	from (select count(*)::int as total from agreed) counted
	left join (select * from agreed g` + agreementOrder + ` limit $2 offset $3) g on true
	left join asks a on a.id = g.ask_id
	left join events marked on marked.id = g.answer_event_id` + agreementOrder
}

var agreedAskColumns = `marked.payload->'answer', a.state, a.answer, ` + rows.NodeAnswerColumn("a")

type agreedAsk struct {
	marked, answer, nodeAnswer []byte
	state                      string
}

func (a agreedAsk) holds(askID string, event int64, at time.Time) (bool, error) {
	if a.marked != nil {
		var marked model.AskAnswer
		if err := json.Unmarshal(a.marked, &marked); err != nil {
			return false, fmt.Errorf("decode the answer event %d records: %w", event, err)
		}
		at = marked.At
	}
	ask, err := ReadAnswer(askID, a.state, a.answer, a.nodeAnswer)
	return err == nil && AnswerStands(ask, at), err
}

const agreementOrder = `
	order by g.agreed_at desc, g.answer_event_id desc`

func agreementSeen(viewer string) string {
	return ` and exists (select from ` + rows.Sight(viewer) + ` seen where seen.id = g.ask_id and seen.sees)`
}

// Agreements are the marks that a person put on the answers of asks that viewer reads, the newest
// first, on the asks with the ids or, where ids is nil, on any, with how many there are beside the page.
func (r *Reads) Agreements(ctx context.Context, login string, viewer model.Viewer, ids []string, page Page) (marks []model.MyAgreementRow, total int, err error) {
	marks = []model.MyAgreementRow{}
	statement, args := agreementsOf(""), []any{login, ids, page.Limit, page.Offset}
	if !access.SeesEveryRow(viewer) {
		statement = agreementsOf(agreementSeen("$5"))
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
		var ask agreedAsk
		var changedBy []byte
		var changeID *int64
		var changeAt *time.Time
		var agreed Agreed
		if err := found.Scan(&row.AskID, &row.AnswerEventID, &row.AnswerAt, &row.AgreedAt, &ask.marked,
			&ask.state, &ask.answer, &ask.nodeAnswer, &changeID, &changeAt, &changedBy, &agreed.TokenID, &agreed.Session, &total); err != nil {
			return nil, 0, fmt.Errorf("scan my agreement: %w", err)
		}
		row.ThroughToken = agreed.Token()
		if agreed.TokenID != nil {
			made[len(marks)] = *agreed.TokenID
		}
		if row.Current, err = ask.holds(row.AskID, row.AnswerEventID, row.AnswerAt); err != nil {
			return nil, 0, err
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
	tokens := make([]*model.MyAgreementToken, len(marks))
	for index, mark := range marks {
		tokens[index] = mark.ThroughToken
	}
	return marks, total, r.nameTokens(ctx, login, tokens, made)
}

func (r *Reads) nameTokens(ctx context.Context, login string, tokens []*model.MyAgreementToken, made map[int]string) error {
	if len(made) == 0 {
		return nil
	}
	names, err := access.TokenNames(ctx, r.db, login, slices.Collect(maps.Values(made)))
	if err != nil {
		return err
	}
	for index, id := range made {
		tokens[index].TokenName = names[id]
	}
	return nil
}

func agreementsOf(seen string) string {
	return `
	with page as (
		select g.ask_id, g.answer_event_id, g.answer_at, g.agreed_at, g.token_id, g.session, count(*) over () as total
		from answer_agreements g
		where g.login = $1 and ($2::uuid[] is null or g.ask_id = any($2::uuid[]))` + seen + agreementOrder + `
		limit $3 offset $4
	)
	select g.ask_id::text, g.answer_event_id, g.answer_at, g.agreed_at, ` + agreedAskColumns + `,
	       change.event_id, change.at, change.actor, g.token_id, g.session, g.total
	from page g
	join asks a on a.id = g.ask_id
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
	) change on true` + agreementOrder
}
