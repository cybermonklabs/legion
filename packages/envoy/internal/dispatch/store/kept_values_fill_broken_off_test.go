package store

import (
	"context"
	"testing"
)

func TestAFillBrokenOffAndStartedAgainKeepsTheLiveValues(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database, exec := openActivityFillStore(t, latestVersion)
	exec("write an event of each of seven sessions", `insert into events (issue_key, seq, type, actor, payload, notify)
		select 'ACTFILL-1', n, 'comment.created', jsonb_build_object('kind', 'session', 'id', 'ses-' || n), '{}', false from generate_series(1, 7) n`)
	exec("write one to seven open asks of them", `insert into asks (issue_key, author, question)
		select 'ACTFILL-1', jsonb_build_object('kind', 'session', 'id', 'ses-' || n), 'Proceed?' from generate_series(1, 7) n, generate_series(1, n)`)
	exec("write a person's question to each of them", `insert into messages (author, target, body)
		select '{"kind":"user","id":"alice"}', 'session:ses-' || n, 'Done?' from generate_series(1, 7) n`)
	exec("write one to seven replies from them", `insert into messages (author, target, in_reply_to, body)
		select jsonb_build_object('kind', 'session', 'id', 'ses-' || n), 'session:ses-' || n, m.id, 'Done.'
		from generate_series(1, 7) n join messages m on m.target = 'session:ses-' || n, generate_series(1, n)`)
	read := func(what, query string) string {
		t.Helper()
		var found string
		if err := database.Pool.QueryRow(ctx, query).Scan(&found); err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		return found
	}

	for _, fill := range []struct {
		table, batch, owe, kept, live string
		run                           func(context.Context) (int64, error)
	}{
		{
			table: "agent_activity",
			batch: `select agent_activity_fill_batch(2)`,
			owe:   oweActivityFill,
			kept:  `select coalesce(string_agg(format('%s %s %s', session_id, open_asks, last_activity), ', ' order by session_id), '') from agent_activity`,
			live: `select string_agg(format('%s %s %s', id, agent_open_asks(id), agent_last_activity(id)), ', ' order by id)
				from (select distinct actor->>'id' as id from events) listed`,
			run: database.FillAgentProjection,
		},
		{
			table: "user_agent_unread",
			batch: `select user_agent_unread_fill_batch(2)`,
			owe:   `insert into user_agent_unread_fill default values on conflict (singleton) do update set login = '', session_id = ''`,
			kept:  `select coalesce(string_agg(format('%s %s %s', login, session_id, unread), ', ' order by login, session_id), '') from user_agent_unread`,
			live: `select string_agg(format('alice %s %s', id, user_agent_unread_count('alice', id)), ', ' order by id)
				from (select distinct actor->>'id' as id from events) listed`,
			run: database.FillUserAgentUnread,
		},
	} {
		live := read("the live values of "+fill.table, fill.live)
		for committed := range 4 {
			exec("drop the rows that the triggers kept", `delete from `+fill.table)
			exec("owe the fill every row", fill.owe)
			for range committed {
				exec("commit a batch", fill.batch)
			}
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, fill.batch); err != nil {
				t.Fatalf("%s: run the batch that is broken off: %v", fill.table, err)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if half := read("the values of the broken-off fill", fill.kept); half == live {
				t.Fatalf("%s: %d batches kept every value, so no fill was broken off", fill.table, committed)
			}
			if _, err := fill.run(ctx); err != nil {
				t.Fatalf("%s: start the fill again after %d batches: %v", fill.table, committed, err)
			}
			if kept := read("the kept values", fill.kept); kept != live {
				t.Errorf("%s: a fill broken off after %d batches and started again kept %q, want %q", fill.table, committed, kept, live)
			}
			if owed := read("the cursor", `select count(*)::text from `+fill.table+`_fill`); owed != "0" {
				t.Errorf("%s: the fill still owes rows after it was started again behind %d batches", fill.table, committed)
			}
		}
	}
}
