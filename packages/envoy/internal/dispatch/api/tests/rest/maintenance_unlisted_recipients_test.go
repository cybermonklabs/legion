//go:build testhooks

package rest_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The cutoffs use the process clock. The margin exceeds call-start delay but stays below
// an hour, so omitting a cutoff term deletes a row that the pass keeps.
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
				values ('issue.updated', '{"kind":"session","id":"session-writer"}', '{}', false, $1::timestamptz, 0)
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
			values ($1, 'session', 'session-reader', 'route', 1, false, true, $2), ($1, 'role', 'reviewer', 'route', 2, false, true, $2)
		`, id, createdAt); err != nil {
			t.Fatalf("write the rows of event %d: %v", id, err)
		}
		return id
	}
	now := time.Now()
	// Event ids must follow creation order: newestEventBeforeSQL uses an id cutoff.
	over := published(now.Add(-window - contracts.DeliveryDuplicateWindow - margin))
	past := published(now.Add(-window - margin))
	inside := published(now.Add(-window + margin))

	usecases.DeleteUnlistedRecipientsForTest(ctx, database.Pool)

	for _, event := range []struct {
		what                           string
		id                             int64
		wantMarks, wantRows, wantRoles int
	}{
		{"the event created " + margin.String() + " inside the window", inside, 1, 1, 1},
		{"the event created " + margin.String() + " past the window", past, 0, 0, 1},
		{"the event created " + margin.String() + " past the window and the role service's keep", over, 0, 0, 0},
	} {
		var marks, rows, roles int
		if err := database.Pool.QueryRow(ctx, `
			select (select count(*) from event_recipients_written where event_id = $1),
			       (select count(*) from event_recipients where event_id = $1 and addressee_kind = 'session'),
			       (select count(*) from event_recipients where event_id = $1 and addressee_kind = 'role')
		`, event.id).Scan(&marks, &rows, &roles); err != nil {
			t.Fatalf("read the mark and the rows of %s: %v", event.what, err)
		}
		if marks != event.wantMarks || rows != event.wantRows || roles != event.wantRoles {
			t.Errorf("%s holds %d marks, %d rows of its session and %d of its role, want %d, %d and %d",
				event.what, marks, rows, roles, event.wantMarks, event.wantRows, event.wantRoles)
		}
	}
}
