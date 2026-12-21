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
