package asks

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func eventsSource(ctx context.Context) (from, filter string) {
	if cut, atCut := asof.CutFrom(ctx); atCut {
		return asof.AskEventsAtCut("$1::text[]", cut.Literal()), `true`
	}
	return `events e`, `e.payload->>'id' = any($1::text[])`
}

// EditsStatementUnchecked selects each rewording of the asks whose ids $1 holds (text[]), the oldest of an
// ask first, for ScanEdit.
func EditsStatementUnchecked(ctx context.Context) string { return editsStatement(ctx, ``) }

func editsStatement(ctx context.Context, also string) string {
	from, filter := eventsSource(ctx)
	return `
		select e.payload->>'id', e.payload->'previous', e.payload->'edited_by', e.created_at` + also + `
		from ` + from + `
		where e.type = 'ask.edited' and ` + filter + `
		order by e.payload->>'id', e.id`
}

// ScanEdit reads the id of an ask and a rewording of it, and into extra the columns that follow.
func ScanEdit(row pgx.Row, extra ...any) (string, model.AskEdit, error) {
	var askID string
	var previous, editedBy []byte
	var at time.Time
	if err := row.Scan(append([]any{&askID, &previous, &editedBy, &at}, extra...)...); err != nil {
		return "", model.AskEdit{}, fmt.Errorf("scan ask edit: %w", err)
	}
	edit := model.AskEdit{At: *timestamp(&at)}
	if err := json.Unmarshal(previous, &edit.Previous); err != nil {
		return "", model.AskEdit{}, fmt.Errorf("decode ask edit previous: %w", err)
	}
	if err := json.Unmarshal(editedBy, &edit.EditedBy); err != nil {
		return "", model.AskEdit{}, fmt.Errorf("decode ask edit editor: %w", err)
	}
	return askID, edit, nil
}

func (r *Reads) scanEdit(ctx context.Context, row pgx.Row) (string, model.AskEdit, error) {
	var event int64
	var rewrite []byte
	id, edit, err := ScanEdit(row, &event, &rewrite)
	if err == nil && len(rewrite) > 0 {
		var record model.AskRewriteEdit
		if unread := json.Unmarshal(rewrite, &record); unread != nil {
			r.Unread(ctx, id, event, unread)
		}
	}
	return id, edit, err
}

// History is what happened to an ask since it was opened, and who works on its issue.
type History struct {
	Edits     []model.AskEdit
	Answers   []model.AskAnswer
	Followers []model.AskFollower
	Reach
}

// Reach is the session that claimed the ask's issue and the role that the issue is routed to, each
// nil where there is none.
type Reach struct{ Claimant, Route *string }

// ScanReach reads a row of rows.ReachesUnchecked: the id of an ask and its reach.
func ScanReach(row pgx.Row) (string, Reach, error) {
	var id string
	var reach Reach
	if err := row.Scan(&id, &reach.Claimant, &reach.Route); err != nil {
		return "", Reach{}, fmt.Errorf("scan ask reach: %w", err)
	}
	return id, reach, nil
}

// QueueHistoriesUnchecked adds to a batch the reads of what happened to each of the asks: how it was
// reworded, the oldest first; every answer that it was given, where answers asks for them, the first
// one first; the sessions that follow it, the first to follow first; and its reach. The function
// returned gives them once the batch has closed.
func (r *Reads) QueueHistoriesUnchecked(ctx context.Context, batch *pgx.Batch, ids []string, answers bool) func() map[string]History {
	edits := queueEach(batch, "ask edits", editsStatement(ctx, `, e.id, e.payload->'rewrite'`), ids, func(row pgx.Row) (string, model.AskEdit, error) {
		return r.scanEdit(ctx, row)
	})
	followers := queueEach(batch, "ask followers", followersOfEachStatement, ids, ScanFollower)
	given := func() map[string][]model.AskAnswer { return nil }
	if answers {
		given = QueueAnswersUnchecked(ctx, batch, ids)
	}
	reaches := queueEach(batch, "ask reach", rows.ReachesUnchecked, ids, ScanReach)
	return func() map[string]History {
		histories, answered := make(map[string]History, len(ids)), given()
		for _, id := range ids {
			history := History{Edits: edits[id], Answers: answered[id], Followers: followers[id]}
			if reach := reaches[id]; len(reach) > 0 {
				history.Reach = reach[0]
			}
			histories[id] = history
		}
		return histories
	}
}

// QueueAnswersUnchecked queues the read of the answers that each of the asks was ever given, the first
// one first. The function it returns gives them once the batch has run.
func QueueAnswersUnchecked(ctx context.Context, b *pgx.Batch, ids []string) func() map[string][]model.AskAnswer {
	const columns = `e.payload->>'id', e.payload->'answer', e.id`
	from, filter := eventsSource(ctx)
	statement := rows.AnswerEvents(columns, from, filter)
	if _, atCut := asof.CutFrom(ctx); !atCut {
		statement = `
		with answer_events as materialized (
			select e.id, e.type, e.payload, e.actor
			from events e
			where e.type = 'ask.answered' and ` + filter + `
		)
		` + rows.AnswerEvents(columns, `answer_events e`, `true`)
	}
	type answered struct {
		answer model.AskAnswer
		event  int64
	}
	given := queueEach(b, "ask answers", statement, ids, func(row pgx.Row) (string, answered, error) {
		var askID string
		var encoded []byte
		var given answered
		if err := row.Scan(&askID, &encoded, &given.event); err != nil {
			return "", answered{}, fmt.Errorf("scan ask answer: %w", err)
		}
		if err := json.Unmarshal(encoded, &given.answer); err != nil {
			return "", answered{}, fmt.Errorf("decode ask answer: %w", err)
		}
		return askID, given, nil
	})
	type answerKey struct {
		user string
		at   time.Time
	}
	type withdrawal struct {
		answerKey
		withdrawnAt time.Time
	}
	withdrawals := queueEach(b, "ask answer withdrawals", `
		select e.payload->>'id', e.payload->'withdrawn_answer'->>'user',
		       (e.payload->'withdrawn_answer'->>'at')::timestamptz, min(e.created_at)
		from `+from+`
		where e.type = 'ask.opened' and e.payload ? 'withdrawn_answer' and `+filter+`
		group by 1, 2, 3
	`, ids, func(row pgx.Row) (string, withdrawal, error) {
		var askID string
		var one withdrawal
		err := row.Scan(&askID, &one.user, &one.answerKey.at, &one.withdrawnAt)
		one.answerKey.at = one.answerKey.at.UTC()
		return askID, one, err
	})
	return func() map[string][]model.AskAnswer {
		answers := make(map[string][]model.AskAnswer, len(given))
		for askID, all := range given {
			marked := make(map[answerKey]time.Time, len(withdrawals[askID]))
			for _, one := range withdrawals[askID] {
				marked[one.answerKey] = one.withdrawnAt.UTC()
			}
			slices.SortFunc(all, func(a, b answered) int { return cmp.Compare(a.event, b.event) })
			answers[askID] = make([]model.AskAnswer, len(all))
			for index := range all {
				answer := all[index].answer
				if at, ok := marked[answerKey{user: answer.User, at: answer.At.UTC()}]; ok {
					answer.WithdrawnAt = &at
				}
				answers[askID][index] = answer
			}
		}
		return answers
	}
}

func queueEach[T any](b *pgx.Batch, what, statement string, ids []string, scan func(pgx.Row) (string, T, error)) map[string][]T {
	of := make(map[string][]T, len(ids))
	for _, id := range ids {
		of[id] = []T{}
	}
	if len(ids) == 0 {
		return of
	}
	b.Queue(statement, ids).Query(func(found pgx.Rows) error { return giveEach(found, what, scan, of) })
	return of
}

func giveEach[T any](found pgx.Rows, what string, scan func(pgx.Row) (string, T, error), of map[string][]T) error {
	for found.Next() {
		id, one, err := scan(found)
		if err != nil {
			return err
		}
		of[id] = append(of[id], one)
	}
	if err := found.Err(); err != nil {
		return fmt.Errorf("load %s: %w", what, err)
	}
	return nil
}

// Send sends a batch on what the reads run on, in one round trip. An empty one it does not send.
func (r *Reads) Send(ctx context.Context, b *pgx.Batch) error {
	if b.Len() == 0 {
		return nil
	}
	return r.sends(ctx, b)
}

// AnswerStands says that the ask holds the answer that it was given at a time.
func AnswerStands(ask Ask, at time.Time) bool {
	return ask.State == rows.StateAnswered && ask.Answer != nil && ask.Answer.At.Equal(at)
}
