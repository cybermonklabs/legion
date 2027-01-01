package storetest

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/jackc/pgx/v5"
)

// RecipientRow is one event_recipients row of an event, as a test reads and writes it.
type RecipientRow struct {
	Kind, Addressee, Reason string
	Place                   int64
	PersonWords, AtCommit   bool
	FollowsThread           bool
}

// ReadRecipientRows reads the event_recipients rows of ids, each event's in place order.
func ReadRecipientRows(t testing.TB, database *store.Store, ids []int64) map[int64][]RecipientRow {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select event_id, addressee_kind, addressee, reason, place, person_words, at_commit, follows_thread
		from event_recipients where event_id = any($1::bigint[])
		order by event_id, place
	`, ids)
	if err != nil {
		t.Fatalf("read the event_recipients rows of %d events: %v", len(ids), err)
	}
	defer rows.Close()
	recorded := map[int64][]RecipientRow{}
	for rows.Next() {
		var eventID int64
		var row RecipientRow
		if err := rows.Scan(&eventID, &row.Kind, &row.Addressee, &row.Reason, &row.Place, &row.PersonWords, &row.AtCommit, &row.FollowsThread); err != nil {
			t.Fatalf("read an event_recipients row: %v", err)
		}
		recorded[eventID] = append(recorded[eventID], row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the event_recipients rows of %d events: %v", len(ids), err)
	}
	return recorded
}

// WaitPastTheCatchUpMargin waits until the database's clock passes at by
// store.RecipientsCatchUpMargin and a tenth of it more, so a catch-up pass that starts after it
// returns reads an event published at at.
func WaitPastTheCatchUpMargin(t testing.TB, database *store.Store, at time.Time) {
	t.Helper()
	past := at.Add(store.RecipientsCatchUpMargin * 11 / 10)
	testwait.Until(t, "the database's clock to pass "+past.Format(time.RFC3339Nano)+" (its time last read)", func() (time.Time, bool) {
		var now time.Time
		if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
			t.Fatalf("read the database's clock: %v", err)
		}
		return now, now.After(past)
	})
}

// MarkWithRows writes eventID's mark and rows as a write records them at its commit: each row
// written at the commit, with its event's time and whether its event is a person's of the types
// personWordsTypesSQL lists (model.PersonWordsEventTypesSQL, which storetest may not import). A
// row's own PersonWords and AtCommit are not read.
func MarkWithRows(t testing.TB, database *store.Store, eventID int64, personWordsTypesSQL string, rows []RecipientRow) {
	t.Helper()
	if err := markWithRows(t.Context(), database.Pool, eventID, personWordsTypesSQL, rows, true); err != nil {
		t.Fatal(err)
	}
}

// SettleWithRows writes eventID's mark and rows as MarkWithRows does, but as an outbox records them
// after the commit, under the event's row lock.
func SettleWithRows(t testing.TB, database *store.Store, eventID int64, personWordsTypesSQL string, rows []RecipientRow) {
	t.Helper()
	if err := SettleRowsIn(t.Context(), database.Pool, eventID, personWordsTypesSQL, rows); err != nil {
		t.Fatal(err)
	}
}

// SettleRowsIn is SettleWithRows on db, for a test's callback, which runs on another goroutine. A
// transaction holds the event's row lock until it ends.
func SettleRowsIn(ctx context.Context, db batchSender, eventID int64, personWordsTypesSQL string, rows []RecipientRow) error {
	return markWithRows(ctx, db, eventID, personWordsTypesSQL, rows, false)
}

// ForgetRecipients deletes the marks and the event_recipients rows of ids, as if no write had
// recorded them. It clears a row's comment_id first, since the trigger event_recipients_kept keeps
// a row that has one. The marks and the rows go in one transaction, because an outbox sends a
// marked event with no rows to nobody.
func ForgetRecipients(t testing.TB, database *store.Store, ids ...int64) {
	t.Helper()
	batch := &pgx.Batch{}
	for _, statement := range []string{
		`delete from event_recipients_written where event_id = any($1::bigint[])`,
		`update event_recipients set comment_id = null where event_id = any($1::bigint[])`,
		`delete from event_recipients where event_id = any($1::bigint[])`,
	} {
		batch.Queue(statement, ids)
	}
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		return tx.SendBatch(t.Context(), batch).Close()
	}); err != nil {
		t.Fatalf("forget the recipients of events %v: %v", ids, err)
	}
}

type batchSender interface {
	SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults
}

func markWithRows(ctx context.Context, db batchSender, eventID int64, personWordsTypesSQL string, rows []RecipientRow, atCommit bool) error {
	batch := &pgx.Batch{}
	if !atCommit {
		batch.Queue(`select from events where id = $1 for no key update`, eventID)
	}
	batch.Queue(`insert into event_recipients_written (event_id) values ($1)`, eventID)
	for _, row := range rows {
		batch.Queue(`
			insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at, first_try_unknown, follows_thread)
			select id, $2, $3, $4, $5, actor->>'kind' = 'user' and type in `+personWordsTypesSQL+`, $7, created_at, false, $6
			from events where id = $1
		`, eventID, row.Kind, row.Addressee, row.Reason, row.Place, row.FollowsThread, atCommit)
	}
	if err := db.SendBatch(ctx, batch).Close(); err != nil {
		return fmt.Errorf("write the mark and the rows of event %d: %w", eventID, err)
	}
	return nil
}
