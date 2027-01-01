//go:build testhooks

package rest_test

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/usecases"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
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
			values ($1, 'session', 'session-reader', 'route', 1, false, true, $2)
		`, id, createdAt); err != nil {
			t.Fatalf("write the session's row of event %d: %v", id, err)
		}
		return id
	}
	now := time.Now()
	// Event ids must follow creation order: newestEventBeforeSQL uses an id cutoff.
	past := published(now.Add(-window - margin))
	inside := published(now.Add(-window + margin))

	usecases.DeleteUnlistedRecipientsForTest(ctx, database.Pool)

	for _, event := range []struct {
		what string
		id   int64
		kept bool
	}{
		{"the event created " + margin.String() + " inside the window", inside, true},
		{"the event created " + margin.String() + " past the window", past, false},
	} {
		var marks, rows int
		if err := database.Pool.QueryRow(ctx, `
			select (select count(*) from event_recipients_written where event_id = $1),
			       (select count(*) from event_recipients where event_id = $1)
		`, event.id).Scan(&marks, &rows); err != nil {
			t.Fatalf("read the mark and the rows of %s: %v", event.what, err)
		}
		switch {
		case event.kept && (marks != 1 || rows != 1):
			t.Errorf("%s holds %d marks and %d rows; want its mark and its session's row kept, which a replay of its write reads", event.what, marks, rows)
		case !event.kept && (marks != 0 || rows != 0):
			t.Errorf("%s holds %d marks and %d rows; want its mark and its session's row deleted, which no reader lists any more", event.what, marks, rows)
		}
	}
}
