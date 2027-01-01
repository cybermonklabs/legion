package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestTheMigrationEndsTheStoredVersionsOfAMessageAndOfItsCommentAsOneItems(t *testing.T) {
	t.Parallel()
	const functions, repair = 20270101105524, 20270101113000
	store := openMigratedTestStore(t, functions-1)
	execFixture(t, t.Context(), store, "store versions by the functions of the release before", `
		insert into search_text_versions (kind, id, project_key, event_id, event_seq, started_at, body, body_from, search)
		select kind, id, 'CORE', seq, seq, '2026-11-01T10:00:00Z'::timestamptz + minute * interval '1 minute', 'Text ' || seq, 'event', to_tsvector('english', 'Text ' || seq)
		  from (values (1, 'message', 'became a comment', 10, 10), (2, 'message', 'became a comment', 20, 20),
		               (3, 'comment', 'became a comment', 30, 30), (4, 'comment', 'became a comment', 40, 40),
		               (5, 'comment', 'an event with a row of each kind', 10, 10), (6, 'comment', 'an event with a row of each kind', 20, 20),
		               (7, 'message', 'an event with a row of each kind', 20, 20),
		               (8, 'message', 'a message', 10, 10), (9, 'message', 'a message', 20, 20),
		               (10, 'comment', 'a comment', 10, 10), (11, 'issue', 'a comment', 20, 20),
		               (12, 'message', 'starts out of order', 10, 50), (13, 'comment', 'starts out of order', 20, 40), (14, 'comment', 'starts out of order', 30, 30)) v(place, kind, id, seq, minute)
		 order by place`)
	stored := func() (ends, rows string) {
		t.Helper()
		if err := store.Pool.QueryRow(t.Context(), `
			select string_agg(id || ', ' || kind || ' ' || event_seq || ': ' || coalesce(to_char(nullif(ended_at, 'infinity') at time zone 'UTC', 'MI'), 'open'), E'\n' order by id, event_seq, kind),
			       string_agg(ctid::text || ' ' || xmin::text, ' ' order by id, event_seq, kind)
			  from search_text_versions`).Scan(&ends, &rows); err != nil {
			t.Fatal(err)
		}
		return ends, rows
	}
	requireEnds := func(when, want string) {
		t.Helper()
		if ends, _ := stored(); ends != want {
			t.Errorf("%s the stored versions end at the minutes\n%s\nwant\n%s", when, ends, want)
		}
	}
	const byKind = `a comment, comment 10: open
a comment, issue 20: open
a message, message 10: 20
a message, message 20: open
an event with a row of each kind, comment 10: 20
an event with a row of each kind, comment 20: open
an event with a row of each kind, message 20: open
became a comment, message 10: 20
became a comment, message 20: open
became a comment, comment 30: 40
became a comment, comment 40: open
starts out of order, message 10: open
starts out of order, comment 20: 30
starts out of order, comment 30: open`
	requireEnds("before the migrations", byKind)
	if err := store.migrate(t.Context(), migrationsThrough(t, repair)); err != nil {
		t.Fatalf("migrate to %d: %v", repair, err)
	}
	requireEnds("after them", strings.NewReplacer(
		"became a comment, message 20: open", "became a comment, message 20: 30",
		"starts out of order, message 10: open", "starts out of order, message 10: 30",
	).Replace(byKind))

	_, before := stored()
	sql, err := migrationFiles.ReadFile("migrations/20270101113000_search_text_versions_both_kinds_ends.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	operator, err := pgx.ConnectConfig(t.Context(), store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { operator.Close(context.Background()) })
	if _, err := operator.Exec(t.Context(), string(sql)); err != nil {
		t.Fatalf("run the repair again: %v", err)
	}
	if _, after := stored(); after != before {
		t.Errorf("the repair wrote rows whose ends were right: their places and xmins were %q, and are %q", before, after)
	}
}
