//go:build testhooks

package messagedrop_test

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/messagedrop"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const stateOfTheFill = `select concat_ws(E'\n', (select string_agg(step::text, E'\n' order by step.table_name) from key_fills step),
	(select control::text from key_fill_control control), (select string_agg(note::text, E'\n' order by note.event_id) from outbox_role_undelivered_notes note))`

func TestTheMigrationRefusesInThreeStates(t *testing.T) {
	t.Parallel()
	migration, err := store.MigrationText(theMigration)
	if err != nil {
		t.Fatal(err)
	}
	if states := strings.TrimSuffix(strings.TrimSpace(messagedrop.RefusalsSQL), ";"); !strings.Contains(migration, states) {
		t.Error("the migration does not refuse by refusals.sql")
	}
	for name, state := range map[string]struct{ change, says string }{
		"the copy has not ended":        {`update moved_posts_copy set done = false`, "the copy of the messages into comments has not ended. First ends: the release directly before this one"},
		"the facts have not been taken": {`delete from release_pass_receipts where pass = 'moved-post-writers-copy'`, "the pass over what the messages say of their writers has not ended. First ends: the release directly before this one"},
		"the facts were taken before the messages were comments": {`update release_pass_receipts receipt set completed_at = applied_at - interval '1 minute'
			from schema_migrations where version = 20261230200110 and receipt.pass = 'moved-post-writers-copy'`, "the pass over what the messages say of their writers has not ended. First ends: the release directly before this one"},
		"the fill stands between a message and its comment": {`with held as (update key_fill_control set paused = true)
			insert into key_fills (table_name, started_at) values ('messages', now()), ('comments', now())
			on conflict (table_name) do update set started_at = now(), done_at = null`, "the key fill stands between the messages and their comments. First ends: the key fill, which waits until somebody starts it"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := released(t, "release_one_rows.sql")
			run(t, database, state.change)
			before := read[string](t, database, stateOfTheFill)
			if err := database.Migrate(t.Context()); err == nil || !strings.Contains(err.Error(), state.says) {
				t.Errorf("the migration ends with %v, want %q", err, state.says)
			}
			if after := read[string](t, database, stateOfTheFill); after != before {
				t.Errorf("the refused migration left\n%s\nwant\n%s", after, before)
			}
		})
	}
	t.Run("the file of the direct posts has paused the fill between them", func(t *testing.T) {
		t.Parallel()
		database := released(t, "release_one_rows.sql")
		run(t, database, `update key_fill_control set paused = false`)
		run(t, database, `insert into key_fills (table_name, started_at, done_at) values ('comments', now(), now()), ('messages', now(), null)`)
		beginCommentsAgain(t, database)
		before := read[string](t, database, stateOfTheFill)
		const says = "First ends: the key fill, which waits until somebody starts it"
		if err := database.Migrate(t.Context()); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("the migration ends with %v, want %q", err, says)
		}
		if after := read[string](t, database, stateOfTheFill); after != before {
			t.Errorf("the refused migration left\n%s\nwant\n%s", after, before)
		}
	})
	t.Run("a database that does not name the file which made comments of the messages", func(t *testing.T) {
		t.Parallel()
		database := released(t, "release_one_rows.sql")
		run(t, database, `update release_pass_receipts set completed_at = '2026-12-31'`)
		run(t, database, `delete from schema_migrations where version = 20261230200110`)
		if holds := read[bool](t, database, `select exists (select from (`+strings.TrimSuffix(strings.TrimSpace(messagedrop.RefusalsSQL), ";")+`) refused)`); holds {
			t.Error("a receipt does not count")
		}
	})
	t.Run("a fill that has not begun", func(t *testing.T) {
		t.Parallel()
		database := released(t, "release_one_rows.sql")
		before := read[string](t, database, startedSteps)
		if err := database.Migrate(t.Context()); err != nil {
			t.Fatal(err)
		}
		if after := read[string](t, database, startedSteps); after != before {
			t.Errorf("the migration gives a fill that has not begun the started steps %q, want %q as before", after, before)
		}
	})
}

// TestAWalkOfTheMessagesGoesOnFromTheFirstComment: the step of the reply previews counts the blocks of the table that it
// walks. A place in the messages names other rows in the comments, so a step that has begun starts again, and a step that
// has ended stays ended.
func TestAWalkOfTheMessagesGoesOnFromTheFirstComment(t *testing.T) {
	t.Parallel()
	for done, want := range map[string]string{"null": "0 0", "now()": "7 3"} {
		database := released(t, "release_one_rows.sql")
		run(t, database, `insert into key_fills (table_name, next_block, stale, started_at, done_at) values ('messages_reply_previews', 7, 3, now(), `+done+`)
			on conflict (table_name) do update set next_block = excluded.next_block, stale = excluded.stale, started_at = excluded.started_at, done_at = excluded.done_at`)
		if err := database.Migrate(t.Context()); err != nil {
			t.Fatal(err)
		}
		if place := read[string](t, database, `select concat_ws(' ', next_block, stale) from key_fills where table_name = 'messages_reply_previews'`); place != want {
			t.Errorf("a step done at %s stands at %q after the migration, want %q", done, place, want)
		}
	}
}

func TestAStartOfTheFillIsRefusedWhileAMessageTableStands(t *testing.T) {
	t.Parallel()
	const start = `update key_fill_control set paused = false`
	for file, stopped := range map[string]bool{"release_one_rows.sql": false, "fill_in_events.sql": true} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			database := migrated(t, file)
			if got := read[bool](t, database, `select paused and (coalesce(stopped_because, '') like '%message tables%') = $1 from key_fill_control`, stopped); !got {
				t.Errorf("the fill is not held as it should be: %s", read[string](t, database, `select control::text from key_fill_control control`))
			}
			run(t, database, `update key_fill_control set stopped_because = null`)
			_, err := database.Pool.Exec(t.Context(), start)
			var refused *pgconn.PgError
			if !errors.As(err, &refused) || refused.Code != pgerrcode.RaiseException || !strings.Contains(refused.Message, "waits until the message tables are gone") {
				t.Errorf("a start of the fill ends with %v", err)
			}
		})
	}
	t.Run("without a message", func(t *testing.T) {
		t.Parallel()
		run(t, storetest.Open(t), start)
	})
}

const (
	factsOfPost = `select jsonb_build_object('facts', array[writer_project, writer_person, writer_recorded::text, writer_decides::text, writer_project_known::text, writer_origin,
		recipient_project, recipient_person, recipient_decided::text], 'home', project_key, 'owner', owner, 'parties', parties)::text from comments where id = $1`
	idOfPost = `select id::text from comments where body = $1`
)

func TestNothingButTheFillChangesWhoReadsAnOldPost(t *testing.T) {
	t.Parallel()
	database, filled := migrated(t, "release_one_rows.sql"), released(t, "fill_ended.sql")
	run(t, database, `update agent_sessions set project_key = 'MOVED' where id = 's-moved-two'`)
	waits := read[string](t, database, idOfPost, "Waits for its keys.")
	for _, body := range []string{"Waits for its keys.", "To an agent that changes its project."} {
		post := read[string](t, database, idOfPost, body)
		before := read[string](t, database, factsOfPost, post)
		for _, act := range []string{
			`insert into comment_deliveries (comment_id, target, attempt, delivery, state, session_id, requested_by)
				select id, 'session:' || direct_session_id, 9, 'btw', 'queued', direct_session_id, author from comments where id = $1`,
			`insert into comments (author, body, direct_session_id, reply_to) select jsonb_build_object('kind', 'session', 'id', direct_session_id), 'A late answer.', direct_session_id, id from comments where id = $1`,
			`update comments set writer_recorded = null where id = $1`,
			`update comments set body = body || ' ' where id = $1`,
		} {
			run(t, database, act, post)
			if after := read[string](t, database, factsOfPost, post); after != before {
				t.Errorf("%q: after %s the post has\n%s\nwant\n%s", body, strings.Fields(act)[0], after, before)
			}
		}
		if keyed := read[bool](t, database, `select project_key is not null or owner is not null from comments where id = $1`, post); keyed == (post == waits) {
			t.Errorf("%q has keys: %t", body, keyed)
		}
	}
	if err := database.FillKeys(t.Context(), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	if got, want := read[string](t, database, factsOfPost, waits), read[string](t, filled, factsOfPost, waits); got != want {
		t.Errorf("the fill gives the post that waited\n%s\nwant the keys from before its agent moved\n%s", got, want)
	}
}

const emptyMessageTables = `begin; set local session_replication_role = replica;
	delete from message_block_refs; delete from message_block_state; delete from message_blocks; delete from message_deliveries;
	delete from message_send_request_keys; delete from user_agent_thread_dismissed; delete from messages; commit`

const lateWrites = `
	insert into comments (author, body, direct_session_id, reply_to)
		select jsonb_build_object('kind', 'session', 'id', direct_session_id), 'A late answer.', direct_session_id, id from comments where body = 'Waits for its keys.';
	with sent as (insert into broadcasts (author, body, delivery) values ('{"kind":"user","id":"carol","proven":true}', 'A late broadcast.', 'btw') returning id, author, body)
		insert into comments (author, body, direct_session_id, broadcast_id) select author, body, 's-moved-two', id from sent`

func keysOfRows(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select c.relname::text,
			(select string_agg(format('t.%I::text', a.attname), ' || '' '' || ' order by a.attnum) from pg_attribute a where a.attrelid = c.oid and a.attnum = any(i.indkey)),
			string_agg(format('%L, t.%I', a.attname, a.attname), ', ' order by a.attnum)
		from pg_class c join pg_index i on i.indrelid = c.oid and i.indisprimary join pg_attribute a on a.attrelid = c.oid
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and not c.relispartition and not a.attisdropped
			and a.attname in ('project_key', 'subject_project', 'owner', 'parties', 'target_project_keys', 'target_parties', 'target_owner_required', 'copied_project_keys', 'copied_parties', 'copied_owner_required')
			and c.relname not like 'message%' and c.relname <> 'user_agent_thread_dismissed'
		group by c.oid, c.relname, i.indkey`)
	if err != nil {
		t.Fatal(err)
	}
	type keyed struct{ Table, ID, Keys string }
	tables, err := pgx.CollectRows(rows, pgx.RowToStructByPos[keyed])
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]string{}
	for _, table := range tables {
		left := "true"
		switch table.Table {
		case "comments":
			left = `t.author ->> 'id' <> 'dispatch-outbox'`
		case "events":
			left = `t.actor ->> 'id' <> 'dispatch-outbox'`
		case "embeddings", "embedding_window_states", "meaning_vectors":
			left = `t.kind <> 'message_block'`
		}
		read, err := database.Pool.Query(t.Context(), fmt.Sprintf(`select %s, jsonb_build_object(%s)::text from public.%s t where %s`, table.ID, table.Keys, pgx.Identifier{table.Table}.Sanitize(), left))
		if err != nil {
			t.Fatalf("%s: %v", table.Table, err)
		}
		var id, held string
		if _, err := pgx.ForEachRow(read, []any{&id, &held}, func() error {
			keys[table.Table+" "+id] = held
			return nil
		}); err != nil {
			t.Fatalf("%s: %v", table.Table, err)
		}
	}
	return keys
}

func TestKeysAreEqualWhereverTheFillStoodAtTheDrop(t *testing.T) {
	t.Parallel()
	want := keysOfRows(t, migrated(t, "fill_ended.sql"))
	for _, file := range []string{"release_one_rows.sql", "fill_in_events.sql"} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			database := migrated(t, file)
			for _, script := range []string{emptyMessageTables, lateWrites} {
				if err := storetest.RunScript(t.Context(), database.Pool, script); err != nil {
					t.Fatal(err)
				}
			}
			if err := database.FillKeys(t.Context(), slog.New(slog.NewTextHandler(os.Stderr, nil))); err != nil {
				t.Fatal(err)
			}
			equal := 0
			for row, got := range keysOfRows(t, database) {
				if right, shared := want[row]; shared && got != right {
					t.Errorf("%s has the keys\n%s\nwant\n%s", row, got, right)
				} else if shared {
					equal++
				}
			}
			if equal < 200 {
				t.Errorf("%d rows are equal, which is fewer than the rows hold", equal)
			}
		})
	}
}
