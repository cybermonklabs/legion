package onesource_test

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

func TestAFollowWithoutItsEventStopsTheRunBeforeTheBuildThatLinksIt(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	const thread = "0197c5a4-1111-7abc-8def-0123456789ab"
	mustExec(t, conn, `set session_replication_role = replica; alter table comment_thread_follows disable trigger all;
		delete from schema_migrations where version = 20270101041500;
		insert into projects (key, name, default_assignee) values ('ONE', 'one', 'alice');
		insert into issues (key, project_key, number, title, status, created_by, rank) values ('ONE-1', 'ONE', 1, 'One', 'todo', '{"kind": "user", "id": "alice"}', 'a');
		insert into comments (id, issue_key, author, body, created_at) values ('`+thread+`', 'ONE-1', '{"kind": "user", "id": "alice"}', 'A thread.', '2026-12-01T10:00:00Z')`)
	follow := func(session string, follows bool) {
		t.Helper()
		mustExec(t, conn, `insert into comment_thread_follows (comment_id, session_id, follows, since) values ('`+thread+`', $1, $2, '2026-12-01T11:00:00Z')`, session, follows)
	}
	event := func(session, what, at string) {
		t.Helper()
		mustExec(t, conn, `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			select 'ONE-1', 1 + count(*), 'thread.follower_' || $2, '{"kind": "user", "id": "alice"}', jsonb_build_object('comment_id', '`+thread+`', 'session_id', $1::text), false, $3::timestamptz from events`, session, what, at)
	}
	some := false
	look := func() (string, error) {
		var log bytes.Buffer
		err := onesource.Followed(context.Background(), onesource.NewLog(&log, time.Now), conn.Config(), some)
		return log.String(), err
	}
	wants := func(when string, good bool, numbers string) {
		t.Helper()
		if said, err := look(); (err == nil) != good || !strings.Contains(said, numbers) {
			t.Errorf("%s: %v, %s; want %s", when, err, said, numbers)
		}
	}
	wants("a made-up copy has no follow", true, `"follows":0,"without_event":0,"opposite_event":0`)
	some = true
	wants("a copy of production has no follow", false, `"follows":0,"without_event":0,"opposite_event":0`)
	follow("stays", true)
	follow("left", false)
	event("stays", "added", "2026-12-01T10:59:59Z")
	event("left", "added", "2026-12-01T10:30:00Z")
	event("left", "removed", "2026-12-01T10:59:59Z")
	wants("each follow has its event", true, `"follows":2,"without_event":0,"opposite_event":0`)
	follow("silent", true)
	wants("a follow has no event", false, `"follows":3,"without_event":1,"opposite_event":0`)
	event("silent", "added", "2026-12-01T09:00:00Z")
	wants("its event is two hours older", false, `"follows":3,"without_event":1,"opposite_event":0`)
	event("silent", "removed", "2026-12-01T11:00:01Z")
	wants("its last event says the opposite", false, `"follows":3,"without_event":0,"opposite_event":1`)
	mustExec(t, conn, `insert into schema_migrations (version, name, checksum) values (20270101041500, '20270101041500_comment_thread_follow_links.up.sql', 'a')`)
	wants("the database has had the migration", true, `"what":"the follows of the threads are not looked at","why":"the database has had the migration that looks at them"`)
	mustExec(t, conn, `delete from schema_migrations where version = 20270101041500; drop table comment_thread_follows cascade`)
	wants("the table is gone", true, `"what":"the follows of the threads are not looked at","why":"the database no longer has their table"`)
}
