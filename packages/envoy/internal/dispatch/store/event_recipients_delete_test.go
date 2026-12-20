package store

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// deleteUnlistedRecipients is the deletion pass of the rows the answers view can never list
// (DeleteUnlistedRecipients) over pool, for the events created before before. It is nil until a
// test file of the package sets it, and a test that needs it fails while it is nil.
var deleteUnlistedRecipients func(ctx context.Context, pool *Pool, before time.Time) (int64, error)

// deletionRow is a row of event_recipients, by the event it belongs to, or, where kind is "", the
// mark of that event in event_recipients_written.
type deletionRow struct {
	event, kind, addressee string
}

func (r deletionRow) String() string {
	if r.kind == "" {
		return "the mark of " + r.event
	}
	return "(" + r.kind + ", " + r.addressee + ") of " + r.event
}

// The deletion pass deletes a row the answers view can never list, a role's or one of an event
// that is no person's words, once its event is published and was created before the replay
// window of the write's recipients answer, and the mark of each such event. It keeps the session
// row of a person's words of that same event, each row and the mark of an event still unpublished,
// and each row and the mark of an event created inside the window.
func TestTheDeletionPassKeepsEveryRowThatAReaderNeeds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	var now time.Time
	if err := store.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	before := now.Add(-25 * time.Hour)
	old, inside := now.Add(-48*time.Hour), now.Add(-time.Hour)
	const person, agent = `{"kind":"user","id":"alice"}`, `{"kind":"session","id":"session-writer"}`
	ids := map[int64]string{}
	event := func(name, actor string, createdAt time.Time, published bool) int64 {
		t.Helper()
		var publishedAt *time.Time
		if published {
			publishedAt = new(createdAt.Add(time.Second))
		}
		var id int64
		if err := store.Pool.QueryRow(ctx, `
			insert into events (type, actor, payload, notify, created_at, published_at, seq)
			values ('comment.created', $1::jsonb, '{}', false, $2, $3, 0) returning id
		`, actor, createdAt, publishedAt).Scan(&id); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		ids[id] = name
		return id
	}
	const (
		personsOld  = "a person's event published before the window"
		agentsOld   = "an agent's event published before the window"
		unpublished = "an agent's event still unpublished, created before the window"
		recent      = "an agent's event published inside the window"
	)
	events := map[string]int64{
		personsOld:  event(personsOld, person, old, true),
		agentsOld:   event(agentsOld, agent, old, true),
		unpublished: event(unpublished, agent, old, false),
		recent:      event(recent, agent, inside, true),
	}
	written := []deletionRow{
		{personsOld, "role", "reviewer"},
		{personsOld, "session", "session-reader"},
		{agentsOld, "session", "session-reader"},
		{unpublished, "role", "reviewer"},
		{unpublished, "session", "session-reader"},
		{recent, "role", "reviewer"},
		{recent, "session", "session-reader"},
	}
	for place, row := range written {
		if _, err := store.Pool.Exec(ctx, `
			insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
			select e.id, $2, $3, 'route', $4, e.actor->>'kind' = 'user' and e.type = 'comment.created', true, e.created_at
			from events e where e.id = $1
		`, events[row.event], row.kind, row.addressee, place+1); err != nil {
			t.Fatalf("write %s: %v", row, err)
		}
	}
	for name, id := range events {
		if _, err := store.Pool.Exec(ctx, `insert into event_recipients_written (event_id) values ($1)`, id); err != nil {
			t.Fatalf("write the mark of %s: %v", name, err)
		}
	}

	if deleteUnlistedRecipients == nil {
		t.Fatal("deleteUnlistedRecipients is nil: no test file of the package sets the deletion pass")
	}
	deleted, err := deleteUnlistedRecipients(ctx, store.Pool, before)
	if err != nil {
		t.Fatalf("run the deletion pass for the events created before %s: %v", before, err)
	}
	t.Logf("the deletion pass answered %d rows deleted", deleted)

	want := map[deletionRow]bool{
		{personsOld, "session", "session-reader"}:  true,
		{unpublished, "role", "reviewer"}:          true,
		{unpublished, "session", "session-reader"}: true,
		{recent, "role", "reviewer"}:               true,
		{recent, "session", "session-reader"}:      true,
		{unpublished, "", ""}:                      true,
		{recent, "", ""}:                           true,
	}
	rows, err := store.Pool.Query(ctx, `
		select event_id, addressee_kind, addressee from event_recipients
		union all
		select event_id, '', '' from event_recipients_written`)
	if err != nil {
		t.Fatalf("read the rows and the marks the pass left: %v", err)
	}
	defer rows.Close()
	got := map[deletionRow]bool{}
	for rows.Next() {
		var id int64
		var row deletionRow
		if err := rows.Scan(&id, &row.kind, &row.addressee); err != nil {
			t.Fatalf("read the rows and the marks the pass left: %v", err)
		}
		row.event = ids[id]
		got[row] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the rows and the marks the pass left: %v", err)
	}
	for _, row := range slices.SortedFunc(maps.Keys(want), compareDeletionRows) {
		if !got[row] {
			t.Errorf("the pass deleted %s, which a reader needs", row)
		}
	}
	for _, row := range slices.SortedFunc(maps.Keys(got), compareDeletionRows) {
		if !want[row] {
			t.Errorf("the pass kept %s, which no reader lists", row)
		}
	}
}

func compareDeletionRows(a, b deletionRow) int {
	return strings.Compare(a.String(), b.String())
}
