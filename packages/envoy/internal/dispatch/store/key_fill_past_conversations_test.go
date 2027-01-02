//go:build testhooks

package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	conversationsVersion     = 20270102112002
	conversationsLastVersion = 20270102112005
)

// TestTheFillOfTheReleaseBeforeEndsPastConversations: the key fill of the release before walks the tables of marks while the
// migrations move the dismissed conversations. Its guard refuses a batch that changes more than the keys of the rows that it
// walks, and a trigger of ours that ran for a key would change a row of the other table. Each step stands open here, one that an
// earlier migration ended too, so that the fill meets the triggers of every table.
func TestTheFillOfTheReleaseBeforeEndsPastConversations(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, migrationBefore(t, conversationsVersion))
	seedContentProjects(t, database)
	changeRow(t, database, messageBridgeOffForTest)
	changeRow(t, database, `insert into agent_sessions (id, project_key, placed_by_broker) values ('s1', 'SEEDA', true)`)
	post := func(statement string, args ...any) string {
		return insertReturningID(t, database, statement+` returning id::text`, args...)
	}
	const first = `insert into comments (author, direct_session_id, body) values ('{"kind":"user","id":"carol"}', 's1', 'A question.')`
	const answer = `insert into comments (author, direct_session_id, reply_to, body) values ('{"kind":"session","id":"s1"}', 's1', $1, 'An answer.')`
	older, newer := post(first), post(first)
	read := post(answer, older)
	message := post(`insert into messages (author, target, body) values ('{"kind":"user","id":"carol"}', 'session:s1', 'A question.')`)
	post(`insert into comments (issue_key, author, body) values ('KEYCASE-1', '{"kind":"user","id":"carol"}', 'On the issue.')`)
	changeRow(t, database, `insert into user_agent_comment_thread_dismissed (comment_id, login, dismissed_at) values ($1, 'carol', now())`, older)
	changeRow(t, database, `insert into user_agent_thread_dismissed (message_id, login, dismissed_at) values ($1, 'carol', now())`, message)
	changeRow(t, database, `insert into user_agent_reply_read (login, session_id, reply_id) values ('carol', 's1', $1)`, read)

	tables := []string{"user_agent_comment_thread_dismissed", "user_agent_reply_read", "user_agent_thread_dismissed", "user_threads"}
	unkey := func(tables ...string) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			for _, table := range tables {
				if err := inReplicaRole(ctx, tx, `update public.`+table+` set `+strings.Join(RowSecurityClasses.KeyColumns(table), " = null, ")+` = null`); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.NameKeyFillSteps(ctx); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `update key_fills set started_at = now(), done_at = now() where table_name <> all($1)`, tables)
	changeRow(t, database, `update key_fills set started_at = null, done_at = null where table_name = any($1)`, tables)
	unkey(tables...)
	earlier := leftThrough(RowSecurityClasses, "")
	fill := holdKeyFillOf(t, database, earlier, slices.DeleteFunc(earlier.keyFills(), func(fill keyFill) bool { return !slices.Contains(tables, fill.table) }))

	if err := database.MigrateThrough(ctx, conversationsLastVersion); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at)
		select 'carol', id, 'comment', direct_session_id, created_at, now() from comments where id = $1`, newer)
	unkey("user_threads", "user_agent_comment_thread_dismissed")
	contentWant(t, database, `select count(*)::text from user_threads where agent_session_id is not null and subject_project is null and owner is null`, "3")
	fill.release()
	if err := testwait.Receive(t, "the key fill of the release before to end", fill.ended); err != nil {
		t.Errorf("the key fill of the release before ends with %v", err)
	}
	contentWant(t, database, `select coalesce(stopped_because, 'no stop') from key_fill_control`, "no stop")
	for _, table := range tables {
		if record := readKeyFill(t, database, table); !record.done || record.filled == 0 {
			t.Errorf("the step of %s is %+v, want it done with its rows filled", table, record)
		}
	}
	contentWant(t, database, `select count(*)::text from user_threads where subject_project is null and owner is null`, "0")
}
