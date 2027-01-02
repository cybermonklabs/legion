package store

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/explaintest"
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
	for _, test := range []struct {
		name      string
		owed      bool
		stateOnly bool
	}{
		{"with its index", false, false},
		{"with its index owed", true, false},
		{"once the events' own delivery columns are no longer written", false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			store := openTestStore(t)
			execFixture(t, t.Context(), store, "drop the trigger that keeps a comment's rows", `drop trigger event_recipients_kept on event_recipients`)
			if test.owed {
				execFixture(t, t.Context(), store, "drop the deletion's index", `drop index if exists event_recipients_deletable`)
			}
			if test.stateOnly {
				execFixture(t, t.Context(), store, "end the writes of the events' own delivery columns", `update event_delivery_rollout set legacy_writes = false where seeded`)
			}
			requireTheDeletionPassKeepsWhatReadersNeed(t, store)
		})
	}
}

func requireTheDeletionPassKeepsWhatReadersNeed(t *testing.T, store *Store) {
	t.Helper()
	ctx := t.Context()
	var now time.Time
	if err := store.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	before := now.Add(-25 * time.Hour)
	longAgo, old, inside := now.Add(-98*time.Hour), now.Add(-96*time.Hour), now.Add(-time.Hour)
	const (
		keptOver       = "an agent's event published before the window and the role service's keep"
		keptAgain      = "an agent's event published before the window and the role service's keep, and kept again for a role since"
		personsOld     = "a person's event published before the window"
		agentsOld      = "an agent's event published before the window"
		unpublished    = "an agent's event still unpublished, created before the window"
		publishing     = "an agent's event created before the window and published while the pass runs"
		recent         = "an agent's event published inside the window"
		late           = "an agent's event created before the window and published inside it"
		personsComment = "a person's comment published before the window"
		agentsEdited   = "an agent's edit of a comment published before the window"
	)
	ids := map[int64]string{}
	events := map[string]int64{}
	for _, event := range []struct {
		name, kind, actor, payload string
		createdAt, publishedAt     time.Time
	}{
		{keptOver, "issue.updated", recipientsAgent, `{}`, longAgo, longAgo},
		{keptAgain, "issue.updated", recipientsAgent, `{}`, longAgo, longAgo},
		{personsOld, "ask.answered", recipientsPerson, `{}`, old, old},
		{agentsOld, "issue.updated", recipientsAgent, `{}`, old, old},
		{unpublished, "issue.updated", recipientsAgent, `{}`, old, time.Time{}},
		{publishing, "issue.updated", recipientsAgent, `{}`, old, time.Time{}},
		{recent, "issue.updated", recipientsAgent, `{}`, inside, inside},
		{late, "issue.updated", recipientsAgent, `{}`, old, inside},
		{personsComment, "comment.created", recipientsPerson, `{"id": "` + uuid.NewString() + `"}`, old, old},
		{agentsEdited, "comment.edited", recipientsAgent, `{"id": "` + uuid.NewString() + `"}`, old, old},
	} {
		id := appendRecipientsEvent(t, store, event.kind, event.actor, event.payload, event.createdAt)
		if !event.publishedAt.IsZero() {
			execFixture(t, ctx, store, "publish "+event.name, `update event_delivery_state set published_at = $2 where id = $1`, id, event.publishedAt)
		}
		ids[id], events[event.name] = event.name, id
	}
	written := []deletionRow{
		{keptOver, "role", "reviewer"},
		{keptOver, "session", "session-reader"},
		{personsOld, "role", "reviewer"},
		{personsOld, "session", "session-reader"},
		{agentsOld, "role", "reviewer"},
		{agentsOld, "session", "session-reader"},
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
		{personsComment, "role", "reviewer"},
		{personsComment, "session", "session-reader"},
		{agentsEdited, "role", "reviewer"},
		{agentsEdited, "session", "session-reader"},
	}
	for place, row := range written {
		if _, err := store.Pool.Exec(ctx, `
			insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
			select e.id, $2, $3, 'route', $4, e.actor->>'kind' = 'user', true, e.created_at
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

	for role, settled := range map[string]time.Time{"reviewer": inside, "planner": longAgo} {
		if _, err := store.Pool.Exec(ctx, `
			insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, settled_at, outcome)
			values ($1, $2, 1, 1, 'a-key', $3, $3, $3, 'kept')
		`, events[keptAgain], role, settled); err != nil {
			t.Fatalf("write when the event was last kept again for %s: %v", role, err)
		}
	}

	if deleted, err := DeleteUnlistedRecipients(ctx, store.Pool, before, func() bool { return true }); err != nil || deleted != 0 {
		t.Fatalf("a pass stopped before its first statement deleted %d rows and answered %v; want none and no error", deleted, err)
	}
	stops := 0
	if _, err := DeleteUnlistedRecipients(ctx, store.Pool, before, func() bool { stops++; return stops > 1 }); err != nil {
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
	deleted, err := DeleteUnlistedRecipients(ctx, store.Pool, before, func() bool {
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
		{keptAgain, "role", "reviewer"}:               true,
		{personsOld, "role", "reviewer"}:              true,
		{personsOld, "session", "session-reader"}:     true,
		{agentsOld, "role", "reviewer"}:               true,
		{late, "role", "reviewer"}:                    true,
		{unpublished, "role", "reviewer"}:             true,
		{unpublished, "session", "session-reader"}:    true,
		{publishing, "role", "reviewer"}:              true,
		{publishing, "session", "session-reader"}:     true,
		{recent, "role", "reviewer"}:                  true,
		{recent, "session", "session-reader"}:         true,
		{personsComment, "role", "reviewer"}:          true,
		{personsComment, "session", "session-reader"}: true,
		{agentsEdited, "role", "reviewer"}:            true,
		{agentsEdited, "session", "session-reader"}:   true,
		{unpublished, "", ""}:                         true,
		{publishing, "", ""}:                          true,
		{recent, "", ""}:                              true,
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

func appendAgentsComments(t *testing.T, store *Store, count int) {
	t.Helper()
	execFixture(t, t.Context(), store, fmt.Sprintf("write %d comments of agents, each to three sessions and a role", count), `
		with appended as (
			insert into events (type, actor, payload, notify, created_at, seq)
			select 'comment.created', $2::jsonb, jsonb_build_object('id', gen_random_uuid()), false, now() - interval '2 days', 0
			from generate_series(1, $1) returning id, created_at
		), published as (
			insert into event_delivery_state (id, published_at) select id, created_at from appended
		)
		insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
		select a.id, case n when 4 then 'role' else 'session' end, 'reader-' || n, 'route', n, false, true, a.created_at
		from appended a cross join generate_series(1, 4) n
	`, count, recipientsAgent)
	for _, table := range []string{"events", "event_recipients"} {
		execFixture(t, t.Context(), store, "vacuum "+table, `vacuum analyze `+table)
	}
}

func TestTheDeletionPassReadsNoRowThatStays(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	deletions := []struct{ name, statement string }{
		{"the rows of sessions", deleteUnlistedRowsSQL},
		{"the rows of roles", deleteRoleRowsSQL},
	}
	plan := func(t *testing.T, statement string, settings ...string) json.RawMessage {
		t.Helper()
		return explaintest.AnalyzedGenericPlan(t, t.Context(), store.Pool, "deletion", statement,
			[]string{"timestamptz", "bigint"}, []string{"now() - interval '25 hours'", "1000"}, settings...)
	}
	rowsRead := func(t testing.TB, plan json.RawMessage) map[string]float64 {
		t.Helper()
		read := map[string]float64{}
		for _, scan := range explaintest.ScanReads(t, plan) {
			read[scan.Relation] += scan.RowsRead
		}
		return read
	}

	appendAgentsComments(t, store, 5_000)
	fewer := map[string]map[string]float64{}
	for _, deletion := range deletions {
		fewer[deletion.name] = rowsRead(t, plan(t, deletion.statement))
	}
	appendAgentsComments(t, store, 15_000)
	for _, deletion := range deletions {
		t.Run(deletion.name, func(t *testing.T) {
			fewer := fewer[deletion.name]
			requireNoMore := func(t testing.TB, plan json.RawMessage) {
				t.Helper()
				read := rowsRead(t, plan)
				if rows := read["event_recipients"]; rows != 0 {
					t.Errorf("beside 80,000 rows that stay the deletion read %.0f rows of event_recipients, want none:\n%s", rows, plan)
				}
				if rows := read["event_delivery_state"]; rows != 0 {
					t.Errorf("beside 20,000 events of comments the deletion read %.0f rows of event_delivery_state, want none:\n%s", rows, plan)
				}
				if rows := read["events"]; rows != fewer["events"] {
					t.Errorf("beside 20,000 events of comments the deletion read %.0f rows of events, want the %.0f it read beside 5,000:\n%s", rows, fewer["events"], plan)
				}
			}
			if rows := fewer["event_recipients"]; rows != 0 {
				t.Errorf("beside 20,000 rows that stay the deletion read %.0f rows of event_recipients, want none", rows)
			}
			full := plan(t, deletion.statement)
			explaintest.LogPlan(t, "the deletion beside 80,000 rows that stay", full)
			requireNoMore(t, full)

			unindexed := plan(t, deletion.statement, `drop index if exists event_recipients_deletable`)
			explaintest.RequireControlFails(t, "the deletion without event_recipients_deletable", "which reads each row that stays",
				"a read of the rows that stay", unindexed, func(t testing.TB) { requireNoMore(t, unindexed) })
		})
	}
}
