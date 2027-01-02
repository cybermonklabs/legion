package store_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const (
	conversationsVersion     = 20270102112002
	conversationsLastVersion = 20270102112005
)

func writeConversation(t *testing.T, database *store.Store, statement string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func seedConversationAgent(t *testing.T, database *store.Store) {
	t.Helper()
	writeConversation(t, database, `insert into projects (key, name, default_assignee) values ('TALKS', 'Talks', 'alice')`)
	writeConversation(t, database, `insert into agent_sessions (id, project_key, placed_by_broker) values ('s1', 'TALKS', true)`)
}

func firstPostOf(t *testing.T, database *store.Store, login string) string {
	t.Helper()
	return queryOne[string](t, t.Context(), database, "the first post of "+login, `insert into comments (direct_session_id, author, body, created_at)
		values ('s1', jsonb_build_object('kind', 'user', 'id', $1::text), 'A question.', '2026-12-01 09:00Z') returning id::text`, login)
}

const replyOfTheAgent = `insert into comments (direct_session_id, author, body, reply_to, created_at)
	values ('s1', '{"kind":"session","id":"s1"}', 'An answer.', $1, $2::timestamptz) returning id::text`

func replyAt(t *testing.T, database *store.Store, root, at string) string {
	t.Helper()
	return queryOne[string](t, t.Context(), database, "the reply of "+at, replyOfTheAgent, root, at)
}

func TestDismissedConversationsMoveIntoThreads(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := store.OpenMigratedTestStoreForTest(t, storetest.MigrationBefore(t, conversationsVersion))
	facts.LoadHandWrittenRows(t, database.Pool)
	seedConversationAgent(t, database)
	writeConversation(t, database, `insert into issues (key, project_key, number, title, created_by, rank)
		values ('TALKS-1', 'TALKS', 1, 'One', '{"kind":"user","id":"alice"}', 'U')`)
	writeConversation(t, database, `insert into comments (issue_key, author, body) values ('TALKS-1', '{"kind":"user","id":"alice"}', 'On the issue.')`)
	for _, dismissed := range []struct{ login, root, at string }{
		{"alice", firstPostOf(t, database, "alice"), "2026-12-02Z"},
		{"alice", firstPostOf(t, database, "alice"), "2026-12-03Z"},
		{"bob", firstPostOf(t, database, "bob"), "2026-12-04Z"},
		{"bob", "00000000-0000-4000-8000-00000000dead", "2026-12-05Z"},
	} {
		writeConversation(t, database, `insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at) values ($1, $2, $3)`,
			dismissed.login, dismissed.root, dismissed.at)
	}
	writeConversation(t, database, `update user_agent_comment_thread_dismissed set uncovered = array[comment_id, gen_random_uuid()] where login = 'bob'`)
	older := queryOne[[]string](t, ctx, database, "the older rows", `select array_agg(to_jsonb(d)::text order by d.comment_id) from user_agent_comment_thread_dismissed d`)
	threads := queryOne[[]string](t, ctx, database, "the threads", `select array_agg((to_jsonb(u) || '{"agent_session_id":null,"uncovered":null}')::text order by u.thread_id) from user_threads u`)
	if err := storetest.MigrateThrough(ctx, database, conversationsLastVersion); err != nil {
		t.Fatal(err)
	}

	want := queryOne[[]string](t, ctx, database, "the rows that the older ones make", `
		select array_agg(to_jsonb(jsonb_populate_record(null::user_threads, (to_jsonb(d) - 'comment_id' - 'project_key') || jsonb_build_object(
			'thread_id', d.comment_id, 'subject_project', d.project_key, 'kind', 'comment', 'agent_session_id', root.direct_session_id,
			'read_through', root.created_at, 'unread', false, 'muted', false, 'version', 0)))::text order by d.comment_id)
		from user_agent_comment_thread_dismissed d join comments root on root.id = d.comment_id`)
	held := queryOne[[]string](t, ctx, database, "the conversations", `select array_agg(to_jsonb(u)::text order by u.thread_id) from user_threads u where u.agent_session_id is not null`)
	if len(want) != 3 || !slices.Equal(held, want) {
		t.Errorf("user_threads holds the conversations\n%s\nwant the three whose first post is there\n%s", strings.Join(held, "\n"), strings.Join(want, "\n"))
	}
	if after := queryOne[[]string](t, ctx, database, "the older rows", `select array_agg(to_jsonb(d)::text order by d.comment_id) from user_agent_comment_thread_dismissed d`); !slices.Equal(after, older) {
		t.Errorf("the older table holds\n%s\nwant it as it was\n%s", strings.Join(after, "\n"), strings.Join(older, "\n"))
	}
	if after := queryOne[[]string](t, ctx, database, "the threads", `select array_agg(to_jsonb(u)::text order by u.thread_id) from user_threads u where u.agent_session_id is null`); !slices.Equal(after, threads) {
		t.Errorf("the threads of issues are\n%s\nwant them as they were\n%s", strings.Join(after, "\n"), strings.Join(threads, "\n"))
	}
	if apart := storetest.ConversationsApart(t, database); len(apart) != 0 {
		t.Errorf("after the migrations the two sides differ for %q", apart)
	}
}

func TestACopyThatChangesADismissalStopsTheMigration(t *testing.T) {
	t.Parallel()
	database := store.OpenMigratedTestStoreForTest(t, storetest.MigrationBefore(t, conversationsVersion))
	facts.LoadHandWrittenRows(t, database.Pool)
	seedConversationAgent(t, database)
	writeConversation(t, database, `insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at) values ('alice', $1, '2026-12-02Z')`,
		firstPostOf(t, database, "alice"))
	writeConversation(t, database, `create function an_hour_later() returns trigger language plpgsql as $$
		begin new.dismissed_at := new.dismissed_at + interval '1 hour'; return new; end $$`)
	writeConversation(t, database, `create trigger an_hour_later before insert on user_threads for each row execute function an_hour_later()`)

	err := storetest.MigrateThrough(t.Context(), database, conversationsLastVersion)
	if err == nil || !strings.Contains(err.Error(), "1 dismissed conversations differ") {
		t.Errorf("the migration ends with %v, want it stopped by the one dismissal that the copy changes", err)
	}
	if kept := queryOne[bool](t, t.Context(), database, "the older row", `select dismissed_at = '2026-12-02Z' from user_agent_comment_thread_dismissed`); !kept {
		t.Error("the older table lost the time of the dismissal")
	}
}

const (
	olderDismiss = `
		insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at)
		select $1, named.root, least($2::text::timestamptz, now())
		from unnest($3::uuid[]) with ordinality as named(root, position)
		order by named.position
		on conflict (comment_id, login) do update
		  set dismissed_at = excluded.dismissed_at
		  where user_agent_comment_thread_dismissed.dismissed_at < excluded.dismissed_at`
	olderRestore = `
		delete from user_agent_comment_thread_dismissed
		where login = $1 and comment_id = any($3::uuid[])
		  and dismissed_at <= coalesce($2::text::timestamptz, 'infinity')`
	olderReadReply = `
		insert into user_agent_reply_read (login, session_id, reply_id)
		select $1, 's1', wanted.reply_id
		from (select id as reply_id from comments where reply_to = any($3::uuid[]) and created_at = $2::text::timestamptz) wanted
		on conflict do nothing`
	olderLeaveOut = `
		update user_agent_comment_thread_dismissed
		set uncovered = array(select id from comments where reply_to = comment_id and created_at = $2::text::timestamptz)
		where login = $1 and comment_id = any($3::uuid[])`

	newerReadThrough = `
		insert into user_threads as held (login, thread_id, kind, agent_session_id, read_through)
		select $1, reads.root_id, 'comment', 's1', $2::text::timestamptz from unnest($3::uuid[]) reads(root_id) order by reads.root_id
		on conflict (login, thread_id) do update set read_through = excluded.read_through where held.read_through < excluded.read_through`
	newerDismiss = `
		insert into user_threads as held (login, thread_id, kind, agent_session_id, read_through, dismissed_at)
		select $1, root.id, 'comment', root.direct_session_id, root.created_at, least($2::text::timestamptz, now())
		from comments root where root.id = any($3::uuid[]) and root.direct_session_id is not null order by root.id
		on conflict (login, thread_id) do update set dismissed_at = excluded.dismissed_at
		  where held.dismissed_at is null or held.dismissed_at < excluded.dismissed_at`
	newerRestore = `
		update user_threads set dismissed_at = null, uncovered = null
		where login = $1 and thread_id = any($3::uuid[]) and agent_session_id is not null
		  and dismissed_at <= coalesce($2::text::timestamptz, 'infinity')`
	newerLeaveOut = `
		update user_threads
		set uncovered = array(select id from comments where reply_to = thread_id and created_at = $2::text::timestamptz)
		where login = $1 and thread_id = any($3::uuid[]) and agent_session_id is not null`
)

func conversationHeld(t *testing.T, database *store.Store, root string) string {
	t.Helper()
	return queryOne[string](t, t.Context(), database, "the conversation "+root, `
		select format('read to %s, dismissed %s, in the list %s%s',
			coalesce((select to_char(read_through at time zone 'UTC', 'HH24') from user_threads where login = 'alice' and thread_id = $1), '-'),
			coalesce((select to_char(dismissed_at at time zone 'UTC', 'DD') from user_threads where login = 'alice' and thread_id = $1), '-'),
			coalesce((select string_agg(to_char(reply.created_at at time zone 'UTC', 'HH24'), ' ' order by reply.created_at)
				from user_agent_reply_read listed join comments reply on reply.id = listed.reply_id
				where listed.login = 'alice' and listed.session_id = 's1' and reply.reply_to = $1), '-'),
			(select ', without ' || string_agg(to_char(reply.created_at at time zone 'UTC', 'HH24'), ' ' order by reply.created_at)
				from user_threads held join comments reply on reply.id = any(held.uncovered) where held.login = 'alice' and held.thread_id = $1))`, root)
}

func TestEachWriteOfAConversationReachesTheOtherSide(t *testing.T) {
	t.Parallel()
	database := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
	facts.LoadHandWrittenRows(t, database.Pool)
	seedConversationAgent(t, database)
	conversation := func() string {
		root := firstPostOf(t, database, "alice")
		for _, hour := range []string{"10", "11", "12"} {
			replyAt(t, database, root, "2026-12-01 "+hour+":00Z")
		}
		return root
	}
	write := func(statement, root string, at any) {
		writeConversation(t, database, statement, "alice", at, []string{root})
	}
	roots := map[string]string{"first": conversation(), "second": conversation(), "third": conversation()}
	for _, step := range []struct {
		name, statement, root string
		at                    any
		want                  string
	}{
		{"the older build dismisses", olderDismiss, "first", "2026-12-02Z", "read to 09, dismissed 02, in the list -"},
		{"the older build dismisses later", olderDismiss, "first", "2026-12-03Z", "read to 09, dismissed 03, in the list -"},
		{"the older build dismisses up to an earlier time", olderDismiss, "first", "2026-12-02Z", "read to 09, dismissed 03, in the list -"},
		{"the older build restores up to an earlier time", olderRestore, "first", "2026-12-02Z", "read to 09, dismissed 03, in the list -"},
		{"the older build restores", olderRestore, "first", nil, "read to 09, dismissed -, in the list -"},
		{"the older build marks a reply as read", olderReadReply, "first", "2026-12-01 10:00Z", "read to 09, dismissed -, in the list 10"},
		{"the newer build reads", newerReadThrough, "first", "2026-12-01 11:00Z", "read to 11, dismissed -, in the list 10 11"},
		{"the newer build reads up to an earlier time", newerReadThrough, "first", "2026-12-01 10:00Z", "read to 11, dismissed -, in the list 10 11"},
		{"the newer build dismisses", newerDismiss, "first", "2026-12-04Z", "read to 11, dismissed 04, in the list 10 11"},
		{"the newer build dismisses up to an earlier time", newerDismiss, "first", "2026-12-03Z", "read to 11, dismissed 04, in the list 10 11"},
		{"the newer build restores up to an earlier time", newerRestore, "first", "2026-12-03Z", "read to 11, dismissed 04, in the list 10 11"},
		{"the newer build restores", newerRestore, "first", nil, "read to 11, dismissed -, in the list 10 11"},
		{"the newer build dismisses a conversation without a row", newerDismiss, "second", "2026-12-04Z", "read to 09, dismissed 04, in the list -"},
		{"the older build restores it", olderRestore, "second", nil, "read to 09, dismissed -, in the list -"},
		{"the newer build reads a conversation without a row", newerReadThrough, "third", "2026-12-01 12:00Z", "read to 12, dismissed -, in the list 10 11 12"},
		{"the older build dismisses it", olderDismiss, "third", "2026-12-05Z", "read to 12, dismissed 05, in the list 10 11 12"},
		{"the older build leaves a reply out", olderLeaveOut, "third", "2026-12-01 10:00Z", "read to 12, dismissed 05, in the list 10 11 12, without 10"},
		{"the newer build leaves another out", newerLeaveOut, "third", "2026-12-01 11:00Z", "read to 12, dismissed 05, in the list 10 11 12, without 11"},
		{"the newer build restores it", newerRestore, "third", nil, "read to 12, dismissed -, in the list 10 11 12"},
		{"the newer build dismisses it again", newerDismiss, "third", "2026-12-06Z", "read to 12, dismissed 06, in the list 10 11 12"},
		{"the agent replies", "", "third", "2026-12-01 13:00Z", "read to 12, dismissed -, in the list 10 11 12"},
	} {
		if step.statement == "" {
			replyAt(t, database, roots[step.root], step.at.(string))
		} else {
			write(step.statement, roots[step.root], step.at)
		}
		if held := conversationHeld(t, database, roots[step.root]); held != step.want {
			t.Errorf("after %s in the %s conversation, it is %s, want %s", step.name, step.root, held, step.want)
		}
		if apart := storetest.ConversationsApart(t, database); len(apart) != 0 {
			t.Errorf("after %s in the %s conversation, the two sides differ for %q", step.name, step.root, apart)
		}
	}

	var want []string
	for _, control := range []struct {
		table, trigger, before, statement, at string
	}{
		{"user_agent_comment_thread_dismissed", "user_threads_of_conversation_dismissal", "", olderDismiss, "2026-12-02Z"},
		{"user_agent_comment_thread_dismissed", "user_threads_of_conversation_dismissal", olderDismiss, olderLeaveOut, "2026-12-01 10:00Z"},
		{"user_threads", "user_threads_to_conversation_dismissal", "", newerDismiss, "2026-12-02Z"},
		{"user_threads", "user_threads_to_conversation_dismissal", newerDismiss, newerLeaveOut, "2026-12-01 10:00Z"},
		{"user_threads", "user_threads_to_reply_read_insert", "", newerReadThrough, "2026-12-01 11:00Z"},
		{"user_threads", "user_threads_to_reply_read_update", newerDismiss, newerReadThrough, "2026-12-01 11:00Z"},
	} {
		root := conversation()
		if control.before != "" {
			write(control.before, root, "2026-12-02Z")
		}
		writeConversation(t, database, fmt.Sprintf(`alter table %s disable trigger %s`, control.table, control.trigger))
		write(control.statement, root, control.at)
		writeConversation(t, database, fmt.Sprintf(`alter table %s enable trigger %s`, control.table, control.trigger))
		want = append(want, "alice "+root)
		slices.Sort(want)
		if apart := storetest.ConversationsApart(t, database); !slices.Equal(apart, want) {
			t.Errorf("after a write without the trigger %s the two sides differ for %q, want %q", control.trigger, apart, want)
		}
	}
}

func TestAReadReplyOfASecondAgentStaysReadOnBothBuilds(t *testing.T) {
	t.Parallel()
	const (
		olderReadOfTheSecond = `insert into user_agent_reply_read (login, session_id, reply_id) values ('alice', 's2', $1) on conflict do nothing`
		olderReadAgent       = `insert into user_agent_read (login, session_id, read_through) values ('alice', 's2', $1)
			on conflict (login, session_id) do update set read_through = greatest(user_agent_read.read_through, excluded.read_through)`
		olderPrune = `
			delete from user_agent_reply_read r
			using comments m
			where r.login = 'alice' and r.session_id = 's2' and m.id = r.reply_id
			  and m.created_at <= (select read_through from user_agent_read where login = 'alice' and session_id = 's2')`
	)
	database := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
	facts.LoadHandWrittenRows(t, database.Pool)
	seedConversationAgent(t, database)
	writeConversation(t, database, `insert into agent_sessions (id, project_key, placed_by_broker) values ('s2', 'TALKS', true)`)
	root := firstPostOf(t, database, "alice")
	second := queryOne[string](t, t.Context(), database, "the reply of the second agent", `insert into comments (direct_session_id, author, body, reply_to, created_at)
		values ('s1', '{"kind":"session","id":"s2"}', 'Another answer.', $1, '2026-12-01 10:00Z') returning id::text`, root)
	replyAt(t, database, root, "2026-12-01 11:00Z")

	writeConversation(t, database, olderReadOfTheSecond, second)
	writeConversation(t, database, newerReadThrough, "alice", "2026-12-01 11:00Z", []string{root})
	writeConversation(t, database, olderReadAgent, "2026-12-01 12:00Z")
	writeConversation(t, database, olderPrune)
	if apart := storetest.ConversationsApart(t, database); len(apart) != 0 {
		t.Errorf("after the older build's read of the second agent, the two sides differ for %q", apart)
	}
	replyAt(t, database, root, "2026-12-01 09:30Z")
	if held, want := conversationHeld(t, database, root), "read to 09, dismissed -, in the list 10 11"; held != want {
		t.Errorf("after a reply that is stored late, the conversation is %s, want %s", held, want)
	}
}

func TestALateReplyMovesTheTimeBack(t *testing.T) {
	t.Parallel()
	for name, late := range map[string]struct {
		before, at, dismissed string
		unread                bool
	}{
		"between two that were read":                {at: "2026-12-01 10:30Z", dismissed: "-", unread: true},
		"at the time of the last that was read":     {at: "2026-12-01 12:00Z", dismissed: "-", unread: true},
		"made by the bridge, which keeps dismissal": {before: `set local dispatch.mirroring = 'on'`, at: "2026-12-01 10:30Z", dismissed: "02", unread: true},
		"control: no trigger moves the time": {
			before: `alter table comments disable trigger user_agent_comment_thread_dismissed_clear`, at: "2026-12-01 10:30Z", dismissed: "02",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
			facts.LoadHandWrittenRows(t, database.Pool)
			seedConversationAgent(t, database)
			root := firstPostOf(t, database, "alice")
			for _, hour := range []string{"10", "11", "12"} {
				replyAt(t, database, root, "2026-12-01 "+hour+":00Z")
			}
			writeConversation(t, database, newerReadThrough, "alice", "2026-12-01 12:00Z", []string{root})
			writeConversation(t, database, newerDismiss, "alice", "2026-12-02Z", []string{root})

			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if late.before != "" {
				if _, err := tx.Exec(ctx, late.before); err != nil {
					t.Fatal(err)
				}
			}
			var reply string
			if err := tx.QueryRow(ctx, replyOfTheAgent, root, late.at).Scan(&reply); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}

			want := []string{}
			if late.unread {
				want = []string{reply}
			}
			if unread := queryOne[[]string](t, ctx, database, "the unread replies", `
				select coalesce(array_agg(reply.id::text), '{}') from comments reply join user_threads held on held.thread_id = reply.reply_to and held.login = 'alice'
				where reply.reply_to = $1 and reply.created_at > held.read_through
				  and not exists (select from user_agent_reply_read listed where listed.login = 'alice' and listed.reply_id = reply.id)`, root); !slices.Equal(unread, want) {
				t.Errorf("the unread replies are %q, want %q", unread, want)
			}
			if dismissed := queryOne[string](t, ctx, database, "the dismissal",
				`select coalesce(to_char(dismissed_at at time zone 'UTC', 'DD'), '-') from user_threads where thread_id = $1`, root); dismissed != late.dismissed {
				t.Errorf("the conversation is dismissed on %s, want %s", dismissed, late.dismissed)
			}
			if apart := storetest.ConversationsApart(t, database); len(apart) != 0 && late.unread {
				t.Errorf("the two sides differ for %q", apart)
			}
		})
	}
}
