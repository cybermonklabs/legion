//go:build testhooks

package store

import (
	"context"
	"testing"

	"github.com/jackc/pgerrcode"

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

func TestARowWrittenPastTheTriggerGetsItsLinkBeforeTheTableGoes(t *testing.T) {
	t.Parallel()
	db := openMigratedTestStore(t, migrationBefore(t, threadFollowsLastLinksVersion))
	seedFollowedComment(t, db)
	for _, statement := range []string{
		`insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			select 'FLW-1', place, case when follows then 'thread.follower_added' else 'thread.follower_removed' end, '{"kind":"user","id":"carol"}',
			       jsonb_build_object('comment_id', '7c000000-0000-4000-8000-000000000001', 'session_id', session), false, '2026-12-01Z'
			from (values (1, 'followed', true), (2, 'left', false), (3, 'left since', true), (4, 'turned', false), (5, 'followed again', true), (6, 'of another time', true)) as told (place, session, follows)`,
		`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'comment', '7c000000-0000-4000-8000-000000000001', 'followed_by', 'session', session, at::timestamptz, '{"kind":"user","id":"dave"}',
			       (select id from events where issue_key = 'FLW-1' and seq = place), follows
			from (values ('left since', '2026-12-02Z', false, 1), ('turned', '2026-12-01Z', true, 1), ('followed again', '2026-11-30Z', false, 1),
			             ('of another time', '2026-11-30Z', true, 6)) as told (session, at, follows, place)`,
		`set session_replication_role = replica;
			insert into comment_thread_follows (comment_id, session_id, follows, since) select id, session, follows, '2026-12-01Z'
				from comments, (values ('followed', true), ('left', false), ('left since', true), ('turned', false), ('followed again', true), ('of another time', true), ('unexplained', true)) as told (session, follows);
			reset session_replication_role`,
	} {
		changeRow(t, db, statement)
	}
	const newestLinks = `select string_agg(concat_ws(' ', to_id, case when asserted then 'follows' else 'left' end, who->>'id'), ', ' order by to_id) from (
		select distinct on (to_id) to_id, asserted, who from graph_tuples where from_kind = 'comment' and kind = 'followed_by' order by to_id, seq desc) newest`
	before := readText(t, db, newestLinks)

	err := db.MigrateThrough(t.Context(), threadFollowsDroppedVersion)
	requireRefused(t, err, pgerrcode.ObjectNotInPrerequisiteState, "cannot get one: 2. Nothing changed", "the last links of a table with two rows that cannot get theirs")
	if rows, links := readText(t, db, `select count(*)::text from comment_thread_follows`), readText(t, db, newestLinks); rows != "7" || links != before {
		t.Errorf("the migration that stopped left %s rows and the links %q, want all 7 and %q", rows, links, before)
	}

	changeRow(t, db, `delete from comment_thread_follows where session_id in ('of another time', 'unexplained')`)
	if err := db.MigrateThrough(t.Context(), threadFollowsDroppedVersion); err != nil {
		t.Fatal(err)
	}
	const want = "followed follows carol, followed again follows carol, left left carol, left since left dave, of another time follows dave, turned left carol"
	if got := readText(t, db, newestLinks); got != want {
		t.Errorf("once the table is gone the newest links say %q, want %q", got, want)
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
	migrateAbove(t, db, before, threadFollowsDroppedVersion)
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
