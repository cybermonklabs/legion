package store

import (
	"context"
	"slices"
	"testing"
)

func insertRecipientEvents(t *testing.T, store *Store, n int) []int64 {
	t.Helper()
	ctx := context.Background()
	ids := make([]int64, 0, n)
	for range n {
		var id int64
		if err := store.Pool.QueryRow(ctx, `
			insert into events (seq, type, actor, payload, notify)
			values (0, 'comment.created', '{"kind":"user","id":"alice"}', jsonb_build_object('id', gen_random_uuid()), false)
			returning id
		`).Scan(&id); err != nil {
			t.Fatalf("append an event: %v", err)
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

func recipientEventIDs(t *testing.T, store *Store) []int64 {
	t.Helper()
	var ids []int64
	if err := store.Pool.QueryRow(context.Background(),
		`select coalesce(array_agg(distinct event_id order by event_id), '{}') from event_recipients`).Scan(&ids); err != nil {
		t.Fatalf("read the event ids of event_recipients: %v", err)
	}
	return ids
}

func dropTheTablesOfMarks(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.Pool.Exec(t.Context(), `drop table event_recipients_catch_up, event_recipients_written`); err != nil {
		t.Fatalf("drop the two tables that no write reaches: %v", err)
	}
}

func TestTheRecipientsOfAnEventGoWithIt(t *testing.T) {
	t.Parallel()
	t.Run("truncate restart identity", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		store := openTestStore(t)
		insertRecipientEvents(t, store, 2)
		dropTheTablesOfMarks(t, store)

		if _, err := store.Pool.Exec(ctx, `truncate events restart identity cascade`); err != nil {
			t.Fatalf("truncate events: %v", err)
		}

		if got := recipientEventIDs(t, store); len(got) != 0 {
			t.Errorf("after the truncate of events event_recipients holds the events %v, want none", got)
		}
	})
	t.Run("delete some events", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		store := openTestStore(t)
		ids := insertRecipientEvents(t, store, 3)
		dropTheTablesOfMarks(t, store)
		deleted, kept := []int64{ids[0], ids[2]}, []int64{ids[1]}

		if _, err := store.Pool.Exec(ctx, `delete from events where id = any($1)`, deleted); err != nil {
			t.Fatalf("delete events %v: %v", deleted, err)
		}

		if got := recipientEventIDs(t, store); !slices.Equal(got, kept) {
			t.Errorf("after the delete of events %v event_recipients holds the events %v, want %v", deleted, got, kept)
		}
		var rows int64
		if err := store.Pool.QueryRow(ctx, `select count(*) from event_recipients where event_id = $1`, kept[0]).Scan(&rows); err != nil {
			t.Fatalf("count the rows of event %d: %v", kept[0], err)
		}
		if rows != 2 {
			t.Errorf("event %d, which no delete named, keeps %d rows, want its 2", kept[0], rows)
		}
	})
	t.Run("delete the events and their rows in one statement", func(t *testing.T) {
		t.Parallel()
		store := openTestStore(t)
		insertRecipientEvents(t, store, 2)

		if _, err := store.Pool.Exec(t.Context(), `
			with recipients as (delete from event_recipients), gone as (delete from events)
			select 1
		`); err != nil {
			t.Fatalf("delete the events and their rows: %v", err)
		}

		if got := recipientEventIDs(t, store); len(got) != 0 {
			t.Errorf("after the delete of every event event_recipients holds the events %v, want none", got)
		}
	})
}
