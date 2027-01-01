package store

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

type deletionRow struct {
	event, kind, addressee string
}

func (r deletionRow) String() string {
	if r.kind == "" {
		return "the mark of " + r.event
	}
	return "(" + r.kind + ", " + r.addressee + ") of " + r.event
}

func TestTheDeletionPassKeepsEveryRowThatAReaderNeeds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	var now time.Time
	if err := store.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	before := now.Add(-25 * time.Hour)
	old, between, inside := now.Add(-RoleRecipientRetention-time.Hour), now.Add(-RoleRecipientRetention+time.Hour), now.Add(-time.Hour)
	const person, agent = `{"kind":"user","id":"alice"}`, `{"kind":"session","id":"session-writer"}`
	ids := map[int64]string{}
	event := func(name, actor string, createdAt time.Time, publishedAt *time.Time) int64 {
		t.Helper()
		var id int64
		if err := store.Pool.QueryRow(ctx, `
			with written as (
				insert into events (type, actor, payload, notify, created_at, seq)
				values ('comment.created', $1::jsonb, '{}', false, $2, 0)
				returning id
			), delivered as (
				insert into event_delivery_state (id, published_at) select id, $3::timestamptz from written
			)
			select id from written
		`, actor, createdAt, publishedAt).Scan(&id); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		ids[id] = name
		return id
	}
	const (
		personsOld  = "a person's event published before the window"
		agentsOld   = "an agent's event published before the window"
		notYetOver  = "an agent's event published before the window, and inside the retention of a role's row"
		keptAgain   = "an agent's event published before the window, and kept again for the role since"
		unpublished = "an agent's event still unpublished, created before the window"
		publishing  = "an agent's event created before the window and published while the pass runs"
		recent      = "an agent's event published inside the window"
		late        = "an agent's event created before the window and published inside it"
	)
	soon := func(createdAt time.Time) *time.Time { return new(createdAt.Add(time.Second)) }
	events := map[string]int64{
		personsOld:  event(personsOld, person, old, soon(old)),
		agentsOld:   event(agentsOld, agent, old, soon(old)),
		keptAgain:   event(keptAgain, agent, old, soon(old)),
		unpublished: event(unpublished, agent, old, nil),
		late:        event(late, agent, old, &inside),
		publishing:  event(publishing, agent, old, nil),
		notYetOver:  event(notYetOver, agent, between, soon(between)),
		recent:      event(recent, agent, inside, soon(inside)),
	}
	written := []deletionRow{
		{personsOld, "role", "reviewer"},
		{personsOld, "session", "session-reader"},
		{agentsOld, "role", "reviewer"},
		{agentsOld, "session", "session-reader"},
		{notYetOver, "role", "reviewer"},
		{notYetOver, "session", "session-reader"},
		{keptAgain, "role", "reviewer"},
		{keptAgain, "role", "planner"},
		{keptAgain, "session", "session-reader"},
		{late, "role", "reviewer"},
		{late, "session", "session-reader"},
		{unpublished, "role", "reviewer"},
		{unpublished, "session", "session-reader"},
		{publishing, "role", "reviewer"},
		{publishing, "session", "session-reader"},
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

	for role, settled := range map[string]time.Time{"reviewer": inside, "planner": old} {
		if _, err := store.Pool.Exec(ctx, `
			insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, settled_at, outcome)
			values ($1, $2, 1, 1, 'a-key', $3, $3, $3, 'kept')
		`, events[keptAgain], role, settled); err != nil {
			t.Fatalf("write when the event was last kept again for %s: %v", role, err)
		}
	}

	rolesBefore := now.Add(-RoleRecipientRetention)
	if deleted, err := DeleteUnlistedRecipients(ctx, store.Pool, before, rolesBefore, func() bool { return true }); err != nil || deleted != 0 {
		t.Fatalf("a pass stopped before its first statement deleted %d rows and answered %v; want none and no error", deleted, err)
	}
	stops := 0
	if _, err := DeleteUnlistedRecipients(ctx, store.Pool, before, rolesBefore, func() bool { stops++; return stops > 1 }); err != nil {
		t.Fatalf("run a pass that stops before its second statement: %v", err)
	}
	var bare int
	if err := store.Pool.QueryRow(ctx, `
		select count(*) from event_recipients_written w
		where not exists (select from event_recipients r where r.event_id = w.event_id)`).Scan(&bare); err != nil {
		t.Fatalf("read the marks that have no row: %v", err)
	}
	if bare != 0 {
		t.Errorf("the pass that stopped before its second statement left %d marks without a row; such an event reads as one that goes to nobody", bare)
	}
	statements := 0
	deleted, err := DeleteUnlistedRecipients(ctx, store.Pool, before, rolesBefore, func() bool {
		if statements++; statements == 2 {
			if _, err := store.Pool.Exec(ctx, `update event_delivery_state set published_at = now() where id = $1`, events[publishing]); err != nil {
				t.Errorf("publish an event between the pass's two statements: %v", err)
			}
		}
		return false
	})
	if err != nil {
		t.Fatalf("run the deletion pass for the events created before %s: %v", before, err)
	}
	t.Logf("the deletion pass answered %d rows deleted", deleted)

	want := map[deletionRow]bool{
		{personsOld, "session", "session-reader"}:  true,
		{notYetOver, "role", "reviewer"}:           true,
		{keptAgain, "role", "reviewer"}:            true,
		{late, "role", "reviewer"}:                 true,
		{unpublished, "role", "reviewer"}:          true,
		{unpublished, "session", "session-reader"}: true,
		{publishing, "role", "reviewer"}:           true,
		{publishing, "session", "session-reader"}:  true,
		{recent, "role", "reviewer"}:               true,
		{recent, "session", "session-reader"}:      true,
		{unpublished, "", ""}:                      true,
		{publishing, "", ""}:                       true,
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
