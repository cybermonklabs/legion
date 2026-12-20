package events

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// staticIntent is one row of event_recipients, as the write records an addressee of its event.
type staticIntent struct {
	kind, addressee, reason string
	place                   int64
	personWords, atCommit   bool
	eventAt                 time.Time
}

// staticIntentReader is a transaction or a pool, either of which reads an event's rows.
type staticIntentReader interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// readStaticIntents answers the rows event_recipients holds for the event id, in place order, and
// whether event_recipients_written marks it, as reader sees them.
func readStaticIntents(t *testing.T, reader staticIntentReader, id int64, when string) ([]staticIntent, bool) {
	t.Helper()
	ctx := context.Background()
	rows, err := reader.Query(ctx, `
		select addressee_kind, addressee, reason, place, person_words, at_commit, event_at
		from event_recipients where event_id = $1 order by place`, id)
	if err != nil {
		t.Fatalf("read the rows of event %d %s: %v", id, when, err)
	}
	intents, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (staticIntent, error) {
		var intent staticIntent
		err := row.Scan(&intent.kind, &intent.addressee, &intent.reason, &intent.place, &intent.personWords, &intent.atCommit, &intent.eventAt)
		return intent, err
	})
	if err != nil {
		t.Fatalf("read the rows of event %d %s: %v", id, when, err)
	}
	var marked bool
	if err := reader.QueryRow(ctx, `select exists (select 1 from event_recipients_written where event_id = $1)`, id).Scan(&marked); err != nil {
		t.Fatalf("read the mark of event %d %s: %v", id, when, err)
	}
	return intents, marked
}

// requireStaticIntents fails t unless the event's rows are want, each column the same, and its mark
// is there exactly where marked says.
func requireStaticIntents(t *testing.T, when string, got []staticIntent, gotMarked bool, want []staticIntent, marked bool) {
	t.Helper()
	if !slices.EqualFunc(got, want, func(a, b staticIntent) bool {
		return a.kind == b.kind && a.addressee == b.addressee && a.reason == b.reason && a.place == b.place &&
			a.personWords == b.personWords && a.atCommit == b.atCommit && a.eventAt.Equal(b.eventAt)
	}) {
		t.Errorf("%s the event's rows are %+v, want %+v", when, got, want)
	}
	if gotMarked != marked {
		t.Errorf("%s the event is marked: %t, want %t", when, gotMarked, marked)
	}
}

// The rows and the mark of an event are written by its append, in the append's own transaction:
// they are there, inside that transaction, before it commits, and stay once it commits; an append
// whose transaction rolls back leaves neither. The event is a person's comment.created on PP-1,
// which routes to one session and has no claimant, no credit that is a session and no thread, so
// its one row is that route's.
func TestTheStaticIntentsCommitAndRollBackWithTheirEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedEventOwners(t, database)
	const routed = "session-static-route"
	if _, err := database.Pool.Exec(ctx, `update issues set route = $1 where key = 'PP-1'`, "session:"+routed); err != nil {
		t.Fatalf("route PP-1 to %s: %v", routed, err)
	}
	broker := NewBroker()
	comment := func(id string) model.Event {
		return model.Event{
			IssueKey: new("PP-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: map[string]any{"id": id, "body": "The route reads this."},
		}
	}
	routeRow := func(event model.Event) []staticIntent {
		return []staticIntent{{kind: "session", addressee: routed, reason: "route", place: 1, personWords: true, atCommit: true, eventAt: event.CreatedAt}}
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	defer tx.Rollback(ctx)
	committed, err := broker.Append(ctx, tx, comment("00000000-0000-4000-8000-000000007341"))
	if err != nil {
		t.Fatalf("append the comment: %v", err)
	}
	intents, marked := readStaticIntents(t, tx, committed.ID, "inside its transaction")
	requireStaticIntents(t, "inside its transaction,", intents, marked, routeRow(committed), true)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the write: %v", err)
	}
	intents, marked = readStaticIntents(t, database.Pool, committed.ID, "after its commit")
	requireStaticIntents(t, "after its commit,", intents, marked, routeRow(committed), true)

	rolledBack, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write it rolls back: %v", err)
	}
	defer rolledBack.Rollback(ctx)
	abandoned, err := broker.Append(ctx, rolledBack, comment("00000000-0000-4000-8000-000000007342"))
	if err != nil {
		t.Fatalf("append the comment it rolls back: %v", err)
	}
	intents, marked = readStaticIntents(t, rolledBack, abandoned.ID, "inside the transaction it rolls back")
	requireStaticIntents(t, "inside the transaction it rolls back,", intents, marked, routeRow(abandoned), true)
	if err := rolledBack.Rollback(ctx); err != nil {
		t.Fatalf("roll the write back: %v", err)
	}
	intents, marked = readStaticIntents(t, database.Pool, abandoned.ID, "after its rollback")
	requireStaticIntents(t, "after its rollback,", intents, marked, nil, false)
}
