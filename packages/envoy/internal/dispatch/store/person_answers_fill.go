package store

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	"github.com/jackc/pgx/v5"
)

// PersonAnswersFillBatch is the most answers or replies that one transaction of the fill writes.
const PersonAnswersFillBatch = 1000

const (
	personAnswersMissingEvents = `
		select e.id from events e
		where e.type = 'ask.answered' and e.actor->>'kind' = 'user'
		  and not exists (select from person_answers kept where kept.event_id = e.id)
		order by e.id`
	personAnswersMissingReplies = `
		select c.id::text from comments c
		where c.ask_id is not null and c.author->>'kind' = 'user'
		  and not exists (select from person_answers kept where kept.reply_id = c.id)
		order by c.ask_id, c.id`
)

// FillPersonAnswers writes the rows of person_answers of the answers and replies stored before that
// table's triggers, and returns how many it wrote. Each batch commits by itself and a later run
// starts from what is missing, so a run that stops halfway loses at most one batch. The triggers
// keep every write beside it, and an answer that both write keeps its lowest event id. It ends with
// a vacuum, because the read of a person's list can count in the table's index alone only where
// the table's pages are marked visible.
func FillPersonAnswers(ctx context.Context, pool *Pool) (int64, error) {
	events, err := fillPersonAnswers[int64](ctx, pool, "answers", personAnswersMissingEvents, `select person_answers_keep_events($1::bigint[])`)
	if err != nil {
		return events, err
	}
	replies, err := fillPersonAnswers[string](ctx, pool, "replies", personAnswersMissingReplies, `select person_answers_keep_replies($1::uuid[])`)
	filled := events + replies
	if err != nil {
		return filled, err
	}
	if _, err := pool.Exec(ctx, `vacuum (analyze) person_answers`); err != nil {
		return filled, fmt.Errorf("vacuum person_answers: %w", err)
	}
	return filled, nil
}

func fillPersonAnswers[ID any](ctx context.Context, pool *Pool, what, missing, keep string) (int64, error) {
	rows, err := pool.Query(ctx, missing)
	if err != nil {
		return 0, fmt.Errorf("read the %s with no row of person_answers: %w", what, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[ID])
	if err != nil {
		return 0, fmt.Errorf("read the %s with no row of person_answers: %w", what, err)
	}
	var filled int64
	for batch := range slices.Chunk(ids, PersonAnswersFillBatch) {
		var written int64
		err := pool.QueryRow(ctx, keep, batch).Scan(&written)
		for isDeadlock(err) {
			slog.Info("dispatch: a person_answers fill batch was ended by a deadlock with a write of two answers, running the batch again", "source", what)
			err = pool.QueryRow(ctx, keep, batch).Scan(&written)
		}
		if err != nil {
			return filled, fmt.Errorf("fill a batch of person_answers from %s: %w", what, err)
		}
		filled += written
	}
	return filled, nil
}
