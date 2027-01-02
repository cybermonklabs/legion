package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const recipientsUnmarkedVersion = 20270102102400

func TestTheMarksOfOlderPublishedEventsGoWithTheMigration(t *testing.T) {
	t.Parallel()
	before := migrationBefore(t, recipientsUnmarkedVersion)
	db := openMigratedTestStore(t, before)
	event := func(age string, published bool) int64 {
		t.Helper()
		var id int64
		if err := db.Pool.QueryRow(t.Context(), `
			with written as (
				insert into events (seq, type, actor, payload, notify, created_at)
				values (0, 'ask.answered', '{"kind": "user", "id": "alice"}', '{}', false, now() - $1::text::interval)
				returning id, created_at
			), delivery as (
				insert into event_delivery_state (id, published_at) select id, case when $2 then created_at end from written
			)
			insert into event_recipients_written (event_id) select id from written returning event_id`, age, published).Scan(&id); err != nil {
			t.Fatalf("write an event of %s ago with its mark: %v", age, err)
		}
		return id
	}
	gone := []int64{event("61 minutes", true), event("24 hours", true)}
	young, waits, held := event("50 minutes", true), event("24 hours", false), event("2 hours", true)

	holder, _ := beginRowSecurityTransaction(t, testwait.Context(t), db, pgx.TxOptions{})
	if _, err := holder.Exec(t.Context(), `select from event_recipients_written where event_id = $1 for update`, held); err != nil {
		t.Fatal(err)
	}
	migrateAbove(t, db, before, recipientsUnmarkedVersion)

	var left []int64
	if err := db.Pool.QueryRow(t.Context(), `select coalesce(array_agg(event_id order by event_id), '{}') from event_recipients_written`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if want := []int64{young, waits, held}; !slices.Equal(left, want) {
		t.Errorf("after the migration the marks of %v stand, want those of a young event, one that waits and one that another transaction holds, %v, and not %v",
			left, want, gone)
	}
}

func TestNoFunctionNamesTheMarkOfAnEventsRecipients(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	var names []string
	if err := db.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(p.oid::regprocedure::text order by 1), '{}')
		from pg_proc p where p.prosrc like '%event_recipients_written%'`).Scan(&names); err != nil {
		t.Fatal(err)
	}
	if len(names) != 0 {
		t.Errorf("the functions %v name event_recipients_written, want none: the table goes with a later release", names)
	}
}
