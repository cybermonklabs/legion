package store

import (
	"slices"
	"testing"
)

func TestLegacySessionAndMessageWritesStoreTheirKeys(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, latestVersion)
	keyExec(t, ctx, database.Pool, "seed one placed session and one unplaced session",
		`insert into projects (key, name, default_assignee) values ('PUB', 'Public', 'alice')`,
		`insert into agent_sessions (id, project_key) values ('ses_key_placed', 'PUB'), ('ses_key_free', null)`)

	check := func(t *testing.T, table, where, field string, want []string) {
		t.Helper()
		// Reading the whole row lets the old schema reach the key assertion.
		keys := []string{"(to_jsonb(stored)->>'project_key')", "(to_jsonb(stored)->>'owner')", "(to_jsonb(stored)->>'" + field + "')"}
		got := readKeys(t, ctx, database.Pool, table+" stored", where, keys)
		if !slices.Equal(got, want) {
			t.Errorf("%s stored (project_key, owner, %s) = %q, want %q", table, field, got, want)
		}
	}
	for _, row := range []struct {
		name, session string
		message, pin  []string
	}{
		{"placed", "ses_key_placed", []string{"PUB", keyNull, keyNull}, []string{"PUB", keyNull, keyNull}},
		{"unplaced", "ses_key_free",
			[]string{keyNull, "person:alice", `["person:alice", "session:ses_key_free"]`},
			[]string{keyNull, "session:ses_key_free", `["session:ses_key_free"]`}},
	} {
		t.Run("messages/"+row.name, func(t *testing.T) {
			id := insertReturningID(t, database, `insert into messages (author, body, target)
				values ('{"kind":"user","id":"alice"}', 'Status?', $1) returning id::text`, "session:"+row.session)
			check(t, "messages", "id = '"+id+"'", "parties", row.message)
		})
		t.Run("user_agent_pin/"+row.name, func(t *testing.T) {
			if _, err := database.Pool.Exec(ctx, `
				insert into user_agent_pin (login, session_id, pinned_at) values ('alice', $1, now())
				on conflict (login, session_id) do update set pinned_at = excluded.pinned_at`, row.session); err != nil {
				t.Fatalf("pin %s: %v", row.session, err)
			}
			check(t, "user_agent_pin", "login = 'alice' and session_id = '"+row.session+"'", "parties", row.pin)
		})
	}

	t.Run("broadcast_copies", func(t *testing.T) {
		keyExec(t, ctx, database.Pool, "seed the sender and more copy targets",
			`insert into projects (key, name, default_assignee) values ('SEND', 'Sender', 'alice'), ('PRIV', 'Private', 'alice')`,
			`insert into agent_sessions (id, project_key) values
				('ses_key_sender', 'SEND'), ('ses_key_second_pub', 'PUB'), ('ses_key_priv', 'PRIV')`)
		const id = "'61680000-0000-4000-8000-000000000601'"
		// A placed sender makes the copy's message key differ from its target's key.
		const author = `'{"kind":"session","id":"ses_key_sender"}'`
		if err := inTransaction(database,
			`insert into broadcasts (id, author, body, delivery) values (`+id+`, `+author+`, 'Status?', 'btw')`,
			`insert into messages (author, body, target, broadcast_id, broadcast_position)
				select `+author+`::jsonb, 'Status?', target, `+id+`::uuid, position from (values
					('session:ses_key_placed', 0), ('session:ses_key_second_pub', 1),
					('session:ses_key_priv', 2), ('session:ses_key_free', 3)) as copies(target, position)`,
		)(ctx); err != nil {
			t.Fatalf("write the broadcast and its copies: %v", err)
		}
		check(t, "broadcasts", "id = "+id, "target_project_keys", []string{"SEND", keyNull, `["PRIV", "PUB"]`})
	})
}

// Restoring a lookup in session_owners makes Mallory a party to all three rows.
func TestAnUnstampedDirectMessageAndItsCopiesDoNotFollowALaterPersonTie(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, latestVersion)
	keyExec(t, ctx, database.Pool, "write the older message, event and expiry",
		`insert into agent_sessions (id) values ('ses_late_tie')`,
		`insert into messages (id, author, body, target)
			values ('61680000-0000-4000-8000-000000000602', '{"kind":"user","id":"alice"}', 'Status?', 'session:ses_late_tie')`,
		`insert into events (seq, type, actor, payload, notify)
			values (1, 'message.created', '{"kind":"user","id":"alice"}', '{"message_id":"61680000-0000-4000-8000-000000000602"}', false)`,
		`insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at)
			select id, 'reviewer', 1, 1, 'late-tie', now(), now() from events where payload->>'message_id' = '61680000-0000-4000-8000-000000000602'`)
	check := func() {
		t.Helper()
		want := []string{keyNull, "person:alice", "{person:alice,session:ses_late_tie}"}
		keys := []string{"project_key", "owner", "parties"}
		for _, row := range []struct {
			table, where string
			columns      []string
		}{
			{"messages", "id = '61680000-0000-4000-8000-000000000602'", keys},
			{"events", "payload->>'message_id' = '61680000-0000-4000-8000-000000000602'", eventSubject},
			{"outbox_role_copy_expiries", "dedupe_key = 'late-tie'", keys},
		} {
			if got := readKeys(t, ctx, database.Pool, row.table, row.where, row.columns); !slices.Equal(got, want) {
				t.Errorf("%s keys = %v, want %v", row.table, got, want)
			}
		}
	}
	check()
	keyExec(t, ctx, database.Pool, "tie the target name later",
		`insert into session_owners (session_id, login) values ('ses_late_tie', 'mallory')`)
	check()
	if err := FillKeys(ctx, database, keyTestLog); err != nil {
		t.Fatal(err)
	}
	check()
	keyExec(t, ctx, database.Pool, "re-key the older rows through a placement and removal of that placement",
		`insert into projects (key, name, default_assignee) values ('PRIV', 'Private', 'alice')`,
		`update agent_sessions set project_key = 'PRIV' where id = 'ses_late_tie'`,
		`update agent_sessions set project_key = null where id = 'ses_late_tie'`)
	check()
}

func sessionMessageSeeds() []keySeed {
	const message = "'61680000-0000-4000-8000-000000000603'"
	const group = "'61680000-0000-4000-8000-000000000604'"
	const broadcast = "'61680000-0000-4000-8000-000000000605'"
	const actor = `'{"kind":"user","id":"alice"}'`
	keys := []string{"project_key", "owner", "parties"}
	project := []string{"PUB", keyNull, keyNull}
	free := []string{keyNull, "session:ses_seed_keys", "{session:ses_seed_keys}"}
	var seeds []keySeed
	for _, row := range []struct{ table, insert, update string }{
		{"session_owners", `insert into session_owners (session_id, login) values ('ses_seed_keys', 'alice')`, `first_at = now()`},
		{"session_titles", `insert into session_titles (session_id, title, titled_at) values ('ses_seed_keys', 'seed', now())`, `title = 'updated'`},
		{"user_agent_pin", `insert into user_agent_pin (session_id, login, pinned_at) values ('ses_seed_keys', 'alice', now())`, `pinned_at = now()`},
		{"user_agent_read", `insert into user_agent_read (session_id, login, read_through) values ('ses_seed_keys', 'alice', now())`, `read_through = now()`},
		{"user_agent_reply_read", `insert into user_agent_reply_read (session_id, login, reply_id) values ('ses_seed_keys', 'alice', ` + message + `)`, `login = 'bob'`},
		{"user_agent_state", `insert into user_agent_state (session_id, login, cleared_before) values ('ses_seed_keys', 'alice', now())`, `cleared_before = now()`},
		{"delivery_session_group_members", `insert into delivery_session_group_members (session_id, group_id) values ('ses_seed_keys', ` + group + `)`, `group_id = group_id`},
	} {
		const where = `session_id = 'ses_seed_keys'`
		seeds = append(seeds, keySeed{table: row.table, keys: keys, want: free, insert: row.insert, where: where,
			update: `update ` + row.table + ` set ` + row.update + ` where ` + where, unmoved: true})
	}
	seeds[0].insert = `with session_seed as (insert into agent_sessions (id) values ('ses_seed_keys')),
		group_seed as (insert into delivery_session_groups (id, name, created_by, updated_by)
		  values (` + group + `, '6k group', ` + actor + `, ` + actor + `))
		` + seeds[0].insert
	seeds = append(seeds, keySeed{
		table: "messages", keys: keys, want: project, where: `id = ` + message,
		insert: `insert into messages (id, issue_key, author, body) values (` + message + `, 'PUB-1', ` + actor + `, 'Seed issue message')`,
		update: `update messages set body = 'Old writer edit' where id = ` + message,
		children: []keyChild{{
			table: "message_deliveries", where: `message_id = ` + message + ` and attempt = 2`, keys: keys, want: project,
			statements: []string{`insert into message_deliveries (message_id, attempt, delivery, session_id, state)
				values (` + message + `, 2, 'btw', 'ses_seed_keys', 'queued')`},
		}},
	})
	for _, row := range []struct{ table, where, insert, update string }{
		{"message_blocks", `message_id = ` + message + ` and block_id = 'explicit'`,
			`insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
				values (` + message + `, 'explicit', '6k-block', 0, 'paragraph', 'seed', 'Seed', now(), now())`, `position = 1`},
		{"message_block_state", `message_id = ` + message,
			`insert into message_block_state (message_id) values (` + message + `) on conflict do nothing`, `owed_at = now()`},
		{"message_block_refs", `message_id = ` + message + ` and block_id = 'explicit'`,
			`insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id, kind)
			  values (` + message + `, 'explicit', '6k-block', 'issue', 'PRIV-1', 'link')`, `source_seq = 1`},
		{"message_deliveries", `message_id = ` + message + ` and attempt = 1`,
			`insert into message_deliveries (message_id, attempt, delivery, session_id, state)
			  values (` + message + `, 1, 'btw', 'ses_seed_keys', 'queued')`, `state = 'sent'`},
		{"message_send_request_keys", `message_id = ` + message,
			`insert into message_send_request_keys (message_id, send_request_key) values (` + message + `, '6k-request')`, `send_request_key = '6k-edited'`},
		{"user_agent_thread_dismissed", `message_id = ` + message,
			`insert into user_agent_thread_dismissed (message_id, login, dismissed_at) values (` + message + `, 'alice', now())`, `dismissed_at = now()`},
		{"kept_delivery_expiries", `post_id = ` + message,
			`insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id) values ('6k', 'reviewer', 'message', ` + message + `)`, `forward_unconfirmed = true`},
		{"post_body_history", `message_id = ` + message + ` and body = 'Seed history'`,
			`insert into post_body_history (message_id, body, edited_by) values (` + message + `, 'Seed history', ` + actor + `)`, `edited_at = now()`},
	} {
		key, want := keys, project
		if row.table == "message_block_refs" {
			key = []string{"project_key", "owner", "parties", "target_project_key"}
			want = []string{"PUB", keyNull, keyNull, "PRIV"}
		}
		seeds = append(seeds, keySeed{table: row.table, keys: key, want: want, insert: row.insert, where: row.where,
			update: `update ` + row.table + ` set ` + row.update + ` where ` + row.where})
	}
	return append(seeds, keySeed{
		table: "broadcasts", keys: keys, want: []string{keyNull, "person:alice", "{person:alice}"}, where: `id = ` + broadcast,
		insert: `insert into broadcasts (id, author, body, delivery) values (` + broadcast + `, ` + actor + `, 'Seed broadcast', 'btw')`,
		update: `update broadcasts set body = 'Old writer broadcast' where id = ` + broadcast, unmoved: true,
	})
}
