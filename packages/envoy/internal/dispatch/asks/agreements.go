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
	"github.com/sjawhar/envoy/internal/dispatch/agreements"
	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ThroughToken is the token or the session through which an agent agreed for the person, or nil where the person did. name
// is the name of the token, or empty.
func ThroughToken(maker agreements.Maker, name string) *model.MyAgreementToken {
	if maker.TokenID == nil && maker.Session == nil {
		return nil
	}
	token := &model.MyAgreementToken{TokenName: name}
	if maker.Session != nil {
		token.Session = *maker.Session
	}
	return token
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
// A viewer that does not see every row reads a mark while both rules of its ask pass (agreementSeen).
func (r *Reads) Agreements(ctx context.Context, login string, viewer model.Viewer, ids []string, page Page) (marks []model.MyAgreementRow, total int, err error) {
	if access.SeesEveryRow(viewer) {
		return r.readAgreements(ctx, "", agreementsPage(""), login, ids, page.Limit, page.Offset)
	}
	return r.readAgreements(ctx, "", agreementsPage(agreementSeen("$5")), login, ids, page.Limit, page.Offset, access.VisibilityArgument(viewer))
}

// markViewer is the visibility argument of a read of marks for a credential, which its mark_visibility holds.
const markViewer = `(select arg from mark_visibility)`

// agreementsOn are the marks that a person put on the answer events, by event, that the credential
// (access.CredentialArgument) reads, resolved in the read's own snapshot: both rules of each mark's
// ask hold it (agreementSeen).
func (r *Reads) agreementsOn(ctx context.Context, login string, events []int64, credential []byte) (map[int64]model.MyAgreementRow, error) {
	if len(events) == 0 {
		return nil, nil
	}
	listed, _, err := r.readAgreements(ctx, `mark_visibility as materialized (select `+access.ResolveArgumentSQL("$3")+` as arg), `,
		agreementsByEvent(agreementSeen(markViewer)), login, events, credential)
	if err != nil {
		return nil, err
	}
	marks := make(map[int64]model.MyAgreementRow, len(listed))
	for _, mark := range listed {
		marks[mark.AnswerEventID] = mark
	}
	return marks, nil
}

// agreementSeen holds a mark, the agreements.OnAnswers row g, to two rules of its ask, so that it is never
// wider than either: the ask's sight (rows.Sight) and its owner (access.ItemClause), for the viewer
// that viewer binds.
func agreementSeen(viewer string) string {
	return ` and exists (select from ` + rows.Sight(viewer) + ` seen where seen.id = g.ask_id and seen.sees)` +
		` and exists (select from asks owner_ask where owner_ask.id = g.ask_id and ` + access.ItemClause("owner_ask", viewer) + `)`
}

func (r *Reads) readAgreements(ctx context.Context, visibility, page, login string, args ...any) (marks []model.MyAgreementRow, total int, err error) {
	marks = []model.MyAgreementRow{}
	found, err := r.db.Query(ctx, `with `+visibility+`page as (`+page+`)`+agreementsRead, append([]any{login}, args...)...)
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
		var maker agreements.Maker
		if err := found.Scan(&row.AskID, &row.AnswerEventID, &row.AnswerAt, &row.AgreedAt, &markedAnswer,
			&askState, &askAnswer, &nodeAnswer, &changeID, &changeAt, &changedBy, &maker.TokenID, &maker.Session, &total); err != nil {
			return nil, 0, fmt.Errorf("scan my agreement: %w", err)
		}
		row.ThroughToken = ThroughToken(maker, "")
		if maker.TokenID != nil {
			made[len(marks)] = *maker.TokenID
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

func agreementsPage(seen string) string {
	return `
	select g.ask_id, g.answer_event_id, g.answer_at, g.agreed_at, g.token_id, g.session, count(*) over () as total
	from ` + agreements.OnAnswers + ` g
	where g.login = $1 and ($2::uuid[] is null or g.ask_id = any($2::uuid[]))` + seen + `
	order by g.agreed_at desc, g.answer_event_id desc
	limit $3 offset $4`
}

func agreementsByEvent(seen string) string {
	return `
	select g.ask_id, g.answer_event_id, g.answer_at, g.agreed_at, g.token_id, g.session, 0::bigint as total
	from ` + agreements.OnAnswers + ` g
	where g.login = $1 and g.answer_event_id = any($2::bigint[])` + seen
}

var agreementsRead = `
	select g.ask_id::text, g.answer_event_id, g.answer_at, g.agreed_at, marked.payload->'answer',
	       a.state, a.answer, ` + rows.NodeAnswerColumn("a") + `,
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
	) change on true
	order by g.agreed_at desc, g.answer_event_id desc`
