package store

import (
	"context"
	"slices"
	"testing"
)

// insertRecipientEvents appends n events of no owner straight into events, each with a mark in
// event_recipients_written and two rows in event_recipients, a session's and a role's, as a write
// of this build leaves them, and answers their ids in order.
func insertRecipientEvents(t *testing.T, store *Store, n int) []int64 {
	t.Helper()
	ctx := context.Background()
	ids := make([]int64, 0, n)
	for range n {
		var id int64
		if err := store.Pool.QueryRow(ctx, `
			insert into events (seq, type, actor, payload, notify)
			values (0, 'comment.created', '{"kind":"user","id":"alice"}', '{}', false)
			returning id
		`).Scan(&id); err != nil {
			t.Fatalf("append an event: %v", err)
		}
		if _, err := store.Pool.Exec(ctx, `insert into event_recipients_written (event_id) values ($1)`, id); err != nil {
			t.Fatalf("write the mark of event %d: %v", id, err)
		}
		if _, err := store.Pool.Exec(ctx, `
			insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
			select $1::bigint, kind, addressee, 'route', place, true, true, now()
			from (values ('session', 'ses-1', 0), ('role', 'reviewer', 1)) r(kind, addressee, place)
		`, id); err != nil {
			t.Fatalf("write the rows of event %d: %v", id, err)
		}
		ids = append(ids, id)
	}
	return ids
}

// recipientEventIDs answers the event ids that table holds, sorted, each once.
func recipientEventIDs(t *testing.T, store *Store, table string) []int64 {
	t.Helper()
	var ids []int64
	if err := store.Pool.QueryRow(context.Background(),
		`select coalesce(array_agg(distinct event_id order by event_id), '{}') from `+table).Scan(&ids); err != nil {
		t.Fatalf("read the event ids of %s: %v", table, err)
	}
	return ids
}

// The recipient tables hold event ids, and no foreign key reaches them, so a reset of the event log
// that restarts its ids would leave marks and rows that name the new log's events. A truncate of
// events empties all three (event_recipients_truncated), and a delete of events takes the marks and
// rows of those events alone (event_recipients_deleted).
func TestATruncateOfEventsEmptiesTheRecipientTables(t *testing.T) {
	t.Parallel()
	t.Run("truncate restart identity", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		store := openTestStore(t)
		ids := insertRecipientEvents(t, store, 2)
		if _, err := store.Pool.Exec(ctx,
			`insert into event_recipients_catch_up (published_at, event_id) values (now(), $1)`, ids[1]); err != nil {
			t.Fatalf("write the catch-up cursor: %v", err)
		}

		if _, err := store.Pool.Exec(ctx, `truncate events restart identity cascade`); err != nil {
			t.Fatalf("truncate events: %v", err)
		}

		for _, table := range []string{"event_recipients", "event_recipients_written", "event_recipients_catch_up"} {
			var rows int64
			if err := store.Pool.QueryRow(ctx, `select count(*) from `+table).Scan(&rows); err != nil {
				t.Fatalf("count the rows of %s: %v", table, err)
			}
			if rows != 0 {
				t.Errorf("after the truncate of events %s holds %d rows, want none", table, rows)
			}
		}
	})
	t.Run("delete some events", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		store := openTestStore(t)
		ids := insertRecipientEvents(t, store, 3)
		deleted, kept := []int64{ids[0], ids[2]}, []int64{ids[1]}

		if _, err := store.Pool.Exec(ctx, `delete from events where id = any($1)`, deleted); err != nil {
			t.Fatalf("delete events %v: %v", deleted, err)
		}

		for _, table := range []string{"event_recipients", "event_recipients_written"} {
			if got := recipientEventIDs(t, store, table); !slices.Equal(got, kept) {
				t.Errorf("after the delete of events %v %s holds the events %v, want %v", deleted, table, got, kept)
			}
		}
		var rows int64
		if err := store.Pool.QueryRow(ctx, `select count(*) from event_recipients where event_id = $1`, kept[0]).Scan(&rows); err != nil {
			t.Fatalf("count the rows of event %d: %v", kept[0], err)
		}
		if rows != 2 {
			t.Errorf("event %d, which no delete named, keeps %d rows, want its 2", kept[0], rows)
		}
	})
}
