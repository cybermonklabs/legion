//go:build testhooks

package rest_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The cutoff uses the process clock. The margin exceeds call-start delay but stays below
// an hour, so omitting either cutoff term deletes the inside event.
func TestTheMaintenancePassDeletesUnlistedRecipientsOnlyPastTheReplayWindow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	const margin = 10 * time.Minute
	window := contracts.IdempotencyKeyTTL + time.Hour
	published := func(createdAt time.Time) int64 {
		t.Helper()
		var id int64
		if err := database.Pool.QueryRow(ctx, `
			with written as (
				insert into events (type, actor, payload, notify, created_at, seq)
				values ('comment.created', '{"kind":"user","id":"alice"}', '{}', false, $1::timestamptz, 0)
				returning id
			), delivered as (
				insert into event_delivery_state (id, published_at) select id, $1::timestamptz + interval '1 second' from written
			)
			select id from written
		`, createdAt).Scan(&id); err != nil {
			t.Fatalf("write a published event created at %s: %v", createdAt, err)
		}
		if _, err := database.Pool.Exec(ctx, `insert into event_recipients_written (event_id) values ($1)`, id); err != nil {
			t.Fatalf("write the mark of event %d: %v", id, err)
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
			values ($1, 'role', 'reviewer', 'route', 1, true, true, $2)
		`, id, createdAt); err != nil {
			t.Fatalf("write the role's row of event %d: %v", id, err)
		}
		return id
	}
	now := time.Now()
	// Event ids must follow creation order: newestEventBeforeSQL uses an id cutoff.
	over := published(now.Add(-store.RoleRecipientRetention - margin))
	past := published(now.Add(-window - margin))
	inside := published(now.Add(-window + margin))

	usecases.DeleteUnlistedRecipientsForTest(ctx, database.Pool)

	for _, event := range []struct {
		what                string
		id                  int64
		wantMarks, wantRows int
	}{
		{"the event created " + margin.String() + " inside the window", inside, 1, 1},
		{"the event created " + margin.String() + " past the window", past, 0, 1},
		{"the event created " + margin.String() + " past the retention of a role's row", over, 0, 0},
	} {
		var marks, rows int
		if err := database.Pool.QueryRow(ctx, `
			select (select count(*) from event_recipients_written where event_id = $1),
			       (select count(*) from event_recipients where event_id = $1)
		`, event.id).Scan(&marks, &rows); err != nil {
			t.Fatalf("read the mark and the rows of %s: %v", event.what, err)
		}
		if marks != event.wantMarks || rows != event.wantRows {
			t.Errorf("%s holds %d marks and %d rows of its role, want %d and %d", event.what, marks, rows, event.wantMarks, event.wantRows)
		}
	}
}
