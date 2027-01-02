//go:build testhooks

package store

import (
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

const threadFollowsDroppedVersion = 20270102035541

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
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('FLW', 'Follows', 'alice@example.com')`,
		`insert into issues (key, project_key, number, title, created_by, rank, status) values ('FLW-1', 'FLW', 1, 'Followed', '{"kind":"user","id":"alice"}', 'U', 'todo')`,
		`insert into comments (id, issue_key, author, body) values ('7c000000-0000-4000-8000-000000000001', 'FLW-1', '{"kind":"user","id":"alice"}', 'Which day?')`,
		`insert into comment_thread_follows (comment_id, session_id, follows, since)
			select id, session, follows, '2026-12-01Z' from comments, (values ('follower', true), ('left', false)) as told (session, follows)`,
		`insert into events (issue_key, seq, type, actor, payload, notify)
			select 'FLW-1', row_number() over (order by session_id), case when follows then 'thread.follower_added' else 'thread.follower_removed' end,
			       '{"kind":"user","id":"carol"}', jsonb_build_object('comment_id', comment_id, 'session_id', session_id), false
			from comment_thread_follows`,
	} {
		changeRow(t, db, statement)
	}
	migrateAbove(t, db, before, threadFollowsDroppedVersion)
	const want = "follower true 2026-12-01 carol, left false 2026-12-01 carol"
	if got := readText(t, db, `select coalesce(string_agg(concat_ws(' ', to_id, asserted, (at at time zone 'UTC')::date, who->>'id'), ', ' order by to_id), '')
		from graph_tuples where from_kind = 'comment' and from_id = '7c000000-0000-4000-8000-000000000001' and kind = 'followed_by' and to_kind = 'session'`); got != want {
		t.Errorf("once the table is gone the links say %q, want %q", got, want)
	}
}

func TestTheTableOfThreadFollowsGoesWhileTheKeyFillRuns(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	before := migrationBefore(t, threadFollowsDroppedVersion)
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
