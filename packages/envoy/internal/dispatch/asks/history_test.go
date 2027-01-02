//go:build testhooks

package asks

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestACallerReadsTheEditsAndAnswersOfAnAskThroughTheirIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssues(t, database)
	reworded, quiet := seedAsk(t, database, question("Who follows?")), seedAsk(t, database, question("Who leads?"))
	if _, err := database.Pool.Exec(t.Context(), `
		insert into events (issue_key, seq, type, actor, payload, notify)
		select 'FLOCK-1', 100 + n, kind, '{"kind":"user","id":"alice"}', jsonb_build_object('id', $1::text) || payload, false
		from (values
			(1, 'ask.edited', '{"previous":{"question":"Who follows first?"},"edited_by":{"kind":"user","id":"alice"}}'::jsonb),
			(2, 'ask.edited', '{"previous":{"question":"Who follows now?"},"edited_by":{"kind":"user","id":"alice"}}'),
			(3, 'ask.answered', '{"answer":{"user":"alice","text":"Nobody.","at":"2026-11-01T00:00:01Z"}}'),
			(4, 'ask.answered', '{"answer":{"user":"alice","text":"Everybody.","at":"2026-11-01T00:00:02Z"}}')) event(n, kind, payload)
	`, reworded); err != nil {
		t.Fatalf("seed the history of the ask: %v", err)
	}

	type history struct {
		Edits   map[string][]string
		Answers map[string][]string
	}
	read := func(ctx context.Context, pool *store.Pool) history {
		t.Helper()
		found := history{map[string][]string{}, map[string][]string{}}
		ids, batch := []string{reworded, quiet}, &pgx.Batch{}
		batch.Queue(EditsStatementUnchecked(ctx), ids).Query(func(rows pgx.Rows) error {
			for rows.Next() {
				id, edit, err := ScanEdit(rows)
				if err != nil {
					return err
				}
				found.Edits[id] = append(found.Edits[id], edit.Previous.Question)
			}
			return rows.Err()
		})
		answers := QueueAnswersUnchecked(ctx, batch, ids)
		if err := pool.SendBatchInOneTrip(ctx, batch).Close(); err != nil {
			t.Fatalf("read the histories: %v", err)
		}
		for id, given := range answers() {
			for _, answer := range given {
				found.Answers[id] = append(found.Answers[id], *answer.Text)
			}
		}
		return found
	}
	if got := read(t.Context(), database.Pool); len(got.Edits[reworded]) != 2 || len(got.Answers[reworded]) != 2 || len(got.Edits)+len(got.Answers) != 2 {
		t.Fatalf("the histories are %+v, want two edits and two answers of %s alone", got, reworded)
	}
	storetest.RequireSameReadByIndex(t, database, store.Viewer{Person: alice.ID, Sees: []string{"FLOCK"}}, read)
}
