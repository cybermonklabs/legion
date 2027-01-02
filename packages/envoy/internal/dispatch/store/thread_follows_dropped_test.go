//go:build testhooks

package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

const (
	threadFollowsLastLinksVersion = 20270102035540
	threadFollowsDroppedVersion   = 20270102035541
)

func seedFollowedComment(t *testing.T, db *Store) {
	t.Helper()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('FLW', 'Follows', 'alice@example.com')`,
		`insert into issues (key, project_key, number, title, created_by, rank, status) values ('FLW-1', 'FLW', 1, 'Followed', '{"kind":"user","id":"alice"}', 'U', 'todo')`,
		`insert into comments (id, issue_key, author, body) values ('7c000000-0000-4000-8000-000000000001', 'FLW-1', '{"kind":"user","id":"alice"}', 'Which day?')`,
	} {
		changeRow(t, db, statement)
	}
}

func TestNothingOfTheDatabaseNamesTheTableOfThreadFollows(t *testing.T) {
	t.Parallel()
	before := openMigratedTestStore(t, migrationBefore(t, threadFollowsDroppedVersion))
	for name, want := range map[string]struct {
		store *Store
		named bool
	}{"before the migration": {before, true}, "now": {openTestStore(t), false}} {
		named := readText(t, want.store, `select coalesce(string_agg(found.name, ', ' order by found.name), '') from (
			select 'relation ' || c.relname from pg_class c join pg_namespace n on n.oid = c.relnamespace
			 where n.nspname = 'public' and c.relname like '%comment\_thread\_follow%'
			union all
			select 'function ' || p.proname from pg_proc p join pg_namespace n on n.oid = p.pronamespace
			 where n.nspname = 'public' and position('comment_thread_follow' in p.proname || p.prosrc || pg_get_function_arguments(p.oid)) <> 0
		) found (name)`)
		if (named != "") != want.named {
			t.Errorf("%s the database names the table in %q, want such a name: %t", name, named, want.named)
		}
	}
}

// An upgrade that passes over releases makes the links and drops the table in one run of the migrations.
func TestAFollowStoredInTheTableAloneOutlivesIt(t *testing.T) {
	t.Parallel()
	before := migrationBefore(t, 20270101041500)
	db := openMigratedTestStore(t, before)
	seedFollowedComment(t, db)
	for _, statement := range []string{
		`insert into comment_thread_follows (comment_id, session_id, follows, since)
			select id, session, follows, '2026-12-01Z' from comments, (values ('follower', true), ('left', false)) as told (session, follows)`,
		`insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			select 'FLW-1', row_number() over (order by session_id), case when follows then 'thread.follower_added' else 'thread.follower_removed' end,
			       '{"kind":"user","id":"carol"}', jsonb_build_object('comment_id', comment_id, 'session_id', session_id), false, since
			from comment_thread_follows`,
	} {
		changeRow(t, db, statement)
	}
	migrateAbove(t, db, before, threadFollowsDroppedVersion)
	const want = "follower true 2026-12-01 carol, left false 2026-12-01 carol"
	if got := readText(t, db, `select coalesce(string_agg(concat_ws(' ', to_id, asserted::text, (at at time zone 'UTC')::date, who->>'id'), ', ' order by to_id), '')
		from graph_tuples where from_kind = 'comment' and from_id = '7c000000-0000-4000-8000-000000000001' and kind = 'followed_by' and to_kind = 'session'`); got != want {
		t.Errorf("once the table is gone the links say %q, want %q", got, want)
	}
}

func TestEachRowWrittenPastTheTriggerGetsItsLinkBeforeTheTableGoes(t *testing.T) {
	t.Parallel()
	const thread = "7c000000-0000-4000-8000-000000000001"
	rows := []struct {
		session       string
		follows       bool
		event         string
		linked, wrote string
		before, after string
		newest        string
	}{
		{session: "followed", follows: true, event: "added", before: "", after: "explicit", newest: "follows 2026-12-01 carol"},
		{session: "left", event: "removed", before: "", after: "", newest: "left 2026-12-01 carol"},
		{session: "left since", follows: true, event: "added", linked: "left 2026-12-02", before: "", after: "", newest: "left 2026-12-02 dave"},
		{session: "turned", event: "removed", linked: "follows 2026-12-01", before: "explicit", after: "", newest: "left 2026-12-01 carol"},
		{session: "followed again", follows: true, event: "added", linked: "left 2026-11-30", before: "", after: "explicit", newest: "follows 2026-12-01 carol"},
		{session: "its event is linked", follows: true, event: "added", linked: "follows 2026-11-30", before: "explicit", after: "explicit", newest: "follows 2026-12-01 dispatch-thread-follows"},
		{session: "its event says left", follows: true, event: "removed", before: "", after: "explicit", newest: "follows 2026-12-01 dispatch-thread-follows"},
		{session: "no event", follows: true, before: "", after: "explicit", newest: "follows 2026-12-01 dispatch-thread-follows"},
		{session: "follows and wrote", follows: true, wrote: "2026-12-03", before: "writer", after: "explicit", newest: "follows 2026-12-01 dispatch-thread-follows"},
		{session: "left and wrote", wrote: "2026-12-03", before: "writer", after: "writer", newest: "left 2026-12-01 dispatch-thread-follows"},
		{session: "wrote and left", wrote: "2026-11-30", before: "writer", after: "", newest: "left 2026-12-01 dispatch-thread-follows"},
		{session: strings.Repeat("a", 1025), wrote: "2026-11-30", before: "writer", after: "", newest: "left 2026-12-01 dispatch-thread-follows"},
	}
	db := openMigratedTestStore(t, migrationBefore(t, threadFollowsLastLinksVersion))
	seedFollowedComment(t, db)
	changeRow(t, db, `alter table comment_thread_follows disable trigger comment_thread_follows_link`)
	for index, row := range rows {
		if row.event != "" {
			changeRow(t, db, `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
				values ('FLW-1', $1, 'thread.follower_' || $2, '{"kind":"user","id":"carol"}', jsonb_build_object('comment_id', $3::text, 'session_id', $4::text), false, '2026-12-01Z')`,
				index+1, row.event, thread, row.session)
		}
		if state, at, found := strings.Cut(row.linked, " "); found {
			changeRow(t, db, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
				select 'comment', $1, 'followed_by', 'session', $2, ($3 || 'Z')::timestamptz, '{"kind":"user","id":"dave"}', case when $4 = 'follows' then id else 0 end, $4 = 'follows' from events where issue_key = 'FLW-1' and seq = $5`,
				thread, row.session, at, state, index+1)
		}
		if row.wrote != "" {
			changeRow(t, db, `insert into comments (issue_key, author, body, reply_to, created_at)
				values ('FLW-1', jsonb_build_object('kind', 'session', 'id', $1::text), 'Friday.', $2, ($3 || 'Z')::timestamptz)`, row.session, thread, row.wrote)
		}
		changeRow(t, db, `insert into comment_thread_follows (comment_id, session_id, follows, since) values ($1, $2, $3, '2026-12-01Z')`, thread, row.session, row.follows)
	}
	const posts = "'{" + thread + "}'::uuid[]"
	requireListed := func(when, session, want string) {
		t.Helper()
		var how string
		if err := db.Pool.QueryRow(t.Context(), `select coalesce((select reached.how from (`+recipients.Recipients(posts)+`) reached (post, session_id, how)
			where reached.session_id = $1 and reached.session_id not in (select session_id from (`+recipients.Leaves(posts)+`) gone (post, session_id))), '')`, session).Scan(&how); err != nil {
			t.Fatal(err)
		}
		if how != want {
			t.Errorf("%s a server lists the session %.20q as %q, want %q", when, session, how, want)
		}
	}
	for _, row := range rows {
		requireListed("before the upgrade", row.session, row.before)
	}
	if err := db.MigrateThrough(t.Context(), threadFollowsDroppedVersion); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		requireListed("after the upgrade", row.session, row.after)
		var newest string
		var node bool
		var fromTheRow int
		if err := db.Pool.QueryRow(t.Context(), `
			select concat_ws(' ', case when asserted then 'follows' else 'left' end, (at at time zone 'UTC')::date, who->>'id'),
			       exists (select from graph_nodes where kind = 'session' and id = $1),
			       (select count(*) from graph_tuples made
			         where made.who = '{"kind":"system","id":"dispatch-thread-follows"}' and made.source_event = 0 and made.at = '2026-12-01Z' and (made.to_id = $1
			           or made.from_kind = 'session' and made.from_id = $1 and made.asserted and (made.kind, made.to_kind, made.to_id) in (('state', 'value', 'live'), ('visibility', 'value', 'project'))))
			  from graph_tuples where from_kind = 'comment' and kind = 'followed_by' and to_id = $1 order by seq desc limit 1`, row.session).Scan(&newest, &node, &fromTheRow); err != nil {
			t.Fatalf("read the newest link of the session %.20q: %v", row.session, err)
		}
		byDispatch := strings.HasSuffix(row.newest, "dispatch-thread-follows")
		fits, want := len(row.session) <= 1024, 0
		switch {
		case byDispatch && fits:
			want = 3
		case byDispatch:
			want = 1
		}
		if newest != row.newest || node != (fits && (byDispatch || strings.HasSuffix(row.newest, "carol"))) || fromTheRow != want {
			t.Errorf("the newest link of the session %.20q says %q, it has a node: %t, and %d links were made from its row alone; want %q, a node where its id fits one, and %d", row.session, newest, node, fromTheRow, row.newest, want)
		}
	}
}

func TestALeaveThatCommitsWhileTheLastLinksAreMadeStaysTheNewest(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := openMigratedTestStore(t, migrationBefore(t, threadFollowsLastLinksVersion))
	seedFollowedComment(t, db)
	for _, statement := range []string{
		`insert into events (issue_key, seq, type, actor, payload, notify, created_at) values ('FLW-1', 1, 'thread.follower_added', '{"kind":"user","id":"carol"}',
			'{"comment_id": "7c000000-0000-4000-8000-000000000001", "session_id": "leaver"}', false, '2026-12-01Z')`,
		`set session_replication_role = replica;
			insert into comment_thread_follows (comment_id, session_id, follows, since) select id, 'leaver', true, '2026-12-01Z' from comments;
			reset session_replication_role`,
	} {
		changeRow(t, db, statement)
	}
	leave, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer leave.Rollback(context.Background())
	for _, statement := range []string{
		`update issues set last_seq = 2 where key = 'FLW-1'`,
		`insert into events (issue_key, seq, type, actor, payload, notify, created_at) values ('FLW-1', 2, 'thread.follower_removed', '{"kind":"user","id":"dave"}',
			'{"comment_id": "7c000000-0000-4000-8000-000000000001", "session_id": "leaver"}', false, '2026-12-02Z')`,
		`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'comment', '7c000000-0000-4000-8000-000000000001', 'followed_by', 'session', 'leaver', created_at, actor, id, false from events where issue_key = 'FLW-1' and seq = 2`,
	} {
		if _, err := leave.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}

	migrated := make(chan error, 1)
	go func() { migrated <- db.MigrateThrough(ctx, threadFollowsLastLinksVersion) }()
	testwait.Until(t, "the migration to wait for the issue that the leave holds, or to end (the sessions that wait for a lock)", func() (int, bool) {
		var waiting int
		if err := db.Pool.QueryRow(ctx, lockwaittest.CountWaiting).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting > 0 || len(migrated) > 0
	})
	if err := leave.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the migration", migrated); err != nil {
		t.Fatal(err)
	}
	if newest := readText(t, db, `select concat_ws(' ', case when asserted then 'follows' else 'left' end, who->>'id') from graph_tuples where kind = 'followed_by' and to_id = 'leaver' order by seq desc limit 1`); newest != "left dave" {
		t.Errorf("the newest link of the session that left while the migration ran says %q, want %q", newest, "left dave")
	}
}

func TestTheTableOfThreadFollowsStaysWhileAFunctionNamesIt(t *testing.T) {
	t.Parallel()
	db := openMigratedTestStore(t, migrationBefore(t, threadFollowsDroppedVersion))
	changeRow(t, db, `create function public.walks_thread_follows() returns void language plpgsql as $$ begin perform from public.comment_thread_follows; end $$`)
	err := db.MigrateThrough(t.Context(), threadFollowsDroppedVersion)
	requireRefused(t, err, pgerrcode.ObjectNotInPrerequisiteState, "comment_thread_follows: walks_thread_follows(). Nothing was dropped", "the drop of a table that a function names")
	if held := readText(t, db, `select (to_regclass('public.comment_thread_follows') is not null)::text`); held != "true" {
		t.Error("the migration that stopped dropped the table")
	}
}

func TestTheTableOfThreadFollowsGoesWhileTheKeyFillRuns(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	before := migrationBefore(t, threadFollowsLastLinksVersion)
	db := openMigratedTestStore(t, before)
	seedContentProjects(t, db)
	fill := holdKeyFillOf(t, db, RowSecurityClasses, rowSecurityKeyFills())
	changeRow(t, db, `update key_fill_control set waits_for = E'a migration\na row of comment_thread_follows, (4,5) {}, a reason\na row of comments, (1,2) {}, a reason'`)
	migrateAbove(t, db, before, threadFollowsDroppedVersion)
	if got, want := readText(t, db, `select waits_for from key_fill_control`), "a migration\na row of comments, (1,2) {}, a reason"; got != want {
		t.Errorf("once the table is gone the key fill waits for %q, want %q", got, want)
	}
	fill.release()
	if err := testwait.Receive(t, "the key fill", fill.ended); err != nil {
		t.Errorf("the key fill beside the drop ends with %v", err)
	}
	for _, when := range []struct{ name, statement string }{
		{"beside the drop", ""},
		{"behind a restore", `update key_fills set next_block = 0, stale = 0, done_at = null`},
	} {
		if when.statement != "" {
			changeRow(t, db, when.statement)
			fillRowSecurityKeys(t, db)
		}
		if left, err := keyFillsLeft(ctx, db.Pool); err != nil || len(left) != 0 {
			t.Errorf("%s the key fill leaves %q (%v), want nothing", when.name, left, err)
		}
	}
}
