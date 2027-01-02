package store_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const keepMuteVersion = 20270102091505

const (
	newerMute = `
		insert into user_threads as held (login, thread_id, kind, agent_session_id, read_through, dismissed_at, muted)
		select $1, root.id, 'comment', root.direct_session_id, root.created_at, least($2::text::timestamptz, now()), true
		from comments root where root.id = any($3::uuid[]) and root.direct_session_id is not null order by root.id
		on conflict (login, thread_id) do update set dismissed_at = coalesce(held.dismissed_at, excluded.dismissed_at), muted = true
		  where held.agent_session_id is not null and not held.muted`
	newerUnmute = `
		update user_threads set muted = false
		where login = $1 and thread_id = any($3::uuid[]) and agent_session_id is not null and muted and $2::text is null`
)

func mutedHeld(t *testing.T, database *store.Store, login, root string) string {
	t.Helper()
	return queryOne[string](t, t.Context(), database, "the mute of "+root, `
		select format('read to %s, dismissed %s, in the list %s, muted %s, older %s',
			coalesce((select to_char(read_through at time zone 'UTC', 'HH24') from user_threads where login = $1 and thread_id = $2), '-'),
			coalesce((select to_char(dismissed_at at time zone 'UTC', 'DD') from user_threads where login = $1 and thread_id = $2), '-'),
			coalesce((select string_agg(to_char(reply.created_at at time zone 'UTC', 'HH24'), ' ' order by reply.created_at)
				from user_agent_reply_read listed join comments reply on reply.id = listed.reply_id
				where listed.login = $1 and listed.session_id = 's1' and reply.reply_to = $2), '-'),
			coalesce((select muted::text from user_threads where login = $1 and thread_id = $2), '-'),
			coalesce((select to_char(dismissed_at at time zone 'UTC', 'DD') from user_agent_comment_thread_dismissed where login = $1 and comment_id = $2), '-'))`,
		login, root)
}

type muteStep struct {
	name, login, root string
	do                func(login, root string)
	want              string
}

func muteSteps(t *testing.T, database *store.Store, roots map[string]string, steps []muteStep) {
	t.Helper()
	for _, step := range steps {
		login := step.login
		if login == "" {
			login = "alice"
		}
		step.do(login, roots[step.root])
		if held := mutedHeld(t, database, login, roots[step.root]); held != step.want {
			t.Errorf("after %s in the %s conversation, %s holds %s, want %s", step.name, step.root, login, held, step.want)
		}
		if apart := storetest.ConversationsApart(t, database); len(apart) != 0 {
			t.Errorf("after %s in the %s conversation, the two sides differ for %q", step.name, step.root, apart)
		}
	}
}

func muteWrites(t *testing.T, database *store.Store) (write func(statement string, at any) func(login, root string), reply func(at string) func(login, root string), mirrored func(at string) func(login, root string)) {
	write = func(statement string, at any) func(login, root string) {
		return func(login, root string) { writeConversation(t, database, statement, login, at, []string{root}) }
	}
	reply = func(at string) func(login, root string) {
		return func(_, root string) { replyAt(t, database, root, at) }
	}
	mirrored = func(at string) func(login, root string) {
		return func(_, root string) {
			ctx := t.Context()
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, `set local dispatch.mirroring = 'on'`); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, replyOfTheAgent, root, at); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	return write, reply, mirrored
}

func mutedConversations(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	seedConversationAgent(t, database)
	roots := map[string]string{}
	for _, name := range []string{"first", "second", "third"} {
		root := firstPostOf(t, database, "alice")
		for _, hour := range []string{"10", "11"} {
			replyAt(t, database, root, "2026-12-01 "+hour+":00Z")
		}
		roots[name] = root
	}
	return roots
}

func TestAMutedConversationStaysDismissedAndReadWhileItsAgentReplies(t *testing.T) {
	t.Parallel()
	database := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
	roots := mutedConversations(t, database)
	write, reply, mirrored := muteWrites(t, database)
	muteSteps(t, database, roots, []muteStep{
		{"the newer build reads", "", "first", write(newerReadThrough, "2026-12-01 10:00Z"), "read to 10, dismissed -, in the list 10, muted false, older -"},
		{"the newer build mutes", "", "first", write(newerMute, "2026-12-02Z"), "read to 10, dismissed 02, in the list 10, muted true, older 02"},
		{"the older build dismisses for bob", "bob", "first", write(olderDismiss, "2026-12-02Z"), "read to 09, dismissed 02, in the list -, muted false, older 02"},
		{"the agent replies", "", "first", reply("2026-12-01 12:00Z"), "read to 12, dismissed 02, in the list 10 11 12, muted true, older 02"},
		{"the same reply for bob", "bob", "first", func(string, string) {}, "read to 09, dismissed -, in the list -, muted false, older -"},
		{"the agent replies late", "", "first", reply("2026-12-01 09:30Z"), "read to 12, dismissed 02, in the list 09 10 11 12, muted true, older 02"},
		{"the bridge copies a reply", "", "first", mirrored("2026-12-01 13:00Z"), "read to 13, dismissed 02, in the list 09 10 11 12 13, muted true, older 02"},
		{"the older build dismisses later", "", "first", write(olderDismiss, "2026-12-03Z"), "read to 13, dismissed 02, in the list 09 10 11 12 13, muted true, older 02"},
		{"the newer build dismisses later", "", "first", write(newerDismiss, "2026-12-04Z"), "read to 13, dismissed 02, in the list 09 10 11 12 13, muted true, older 02"},
		{"the older build restores up to an earlier time", "", "first", write(olderRestore, "2026-12-01Z"), "read to 13, dismissed 02, in the list 09 10 11 12 13, muted true, older 02"},
		{"the older build restores", "", "first", write(olderRestore, nil), "read to 13, dismissed -, in the list 09 10 11 12 13, muted false, older -"},
		{"the agent replies after the mute ends", "", "first", reply("2026-12-01 14:00Z"), "read to 13, dismissed -, in the list 09 10 11 12 13, muted false, older -"},
		{"the newer build mutes a conversation without a row", "", "second", write(newerMute, "2026-12-02Z"), "read to 09, dismissed 02, in the list -, muted true, older 02"},
		{"the agent replies", "", "second", reply("2026-12-01 12:00Z"), "read to 12, dismissed 02, in the list 10 11 12, muted true, older 02"},
		{"the newer build restores", "", "second", write(newerRestore, nil), "read to 12, dismissed -, in the list 10 11 12, muted false, older -"},
		{"the agent replies after the restore", "", "second", reply("2026-12-01 11:30Z"), "read to 11, dismissed -, in the list 10 11 12, muted false, older -"},
		{"the older build dismisses", "", "third", write(olderDismiss, "2026-12-02Z"), "read to 09, dismissed 02, in the list -, muted false, older 02"},
		{"the newer build mutes it", "", "third", write(newerMute, "2026-12-05Z"), "read to 09, dismissed 02, in the list -, muted true, older 02"},
		{"the newer build unmutes it", "", "third", write(newerUnmute, nil), "read to 09, dismissed 02, in the list -, muted false, older 02"},
		{"the agent replies", "", "third", reply("2026-12-01 12:00Z"), "read to 09, dismissed -, in the list -, muted false, older -"},
	})
}

// TestBeforeTheMuteRuleAReplyEndsAMutedConversation is the control: the same writes on the migrations before
// keepMuteVersion end the mute at the agent's reply, and the checks above see it.
func TestBeforeTheMuteRuleAReplyEndsAMutedConversation(t *testing.T) {
	t.Parallel()
	database := store.OpenMigratedTestStoreForTest(t, storetest.MigrationBefore(t, keepMuteVersion))
	roots := mutedConversations(t, database)
	write, reply, _ := muteWrites(t, database)
	steps := []muteStep{
		{"the newer build reads", "", "first", write(newerReadThrough, "2026-12-01 10:00Z"), "read to 10, dismissed -, in the list 10, muted false, older -"},
		{"the newer build mutes", "", "first", write(newerMute, "2026-12-02Z"), "read to 10, dismissed 02, in the list 10, muted true, older 02"},
		{"the agent replies", "", "first", reply("2026-12-01 12:00Z"), "read to 10, dismissed -, in the list 10, muted false, older -"},
		{"the newer build mutes again", "", "first", write(newerMute, "2026-12-03Z"), "read to 10, dismissed 03, in the list 10, muted true, older 03"},
		{"the agent replies late", "", "first", reply("2026-12-01 09:30Z"), "read to 09, dismissed -, in the list 10, muted false, older -"},
	}
	muteSteps(t, database, roots, steps)
	if err := database.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	muteSteps(t, database, roots, []muteStep{
		{"the migration", "", "first", func(string, string) {}, "read to 09, dismissed -, in the list 10, muted false, older -"},
		{"the newer build mutes after it", "", "first", write(newerMute, "2026-12-04Z"), "read to 09, dismissed 04, in the list 10, muted true, older 04"},
		{"the agent replies after it", "", "first", reply("2026-12-01 12:30Z"), "read to 12, dismissed 04, in the list 09 10 11 12 12, muted true, older 04"},
	})
}
