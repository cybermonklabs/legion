//go:build testhooks

package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	oldDismissalsStand      = 20270102150000
	oldDismissalsUnnamed    = "20270102150001_dismissed_conversations_in_one_table.up.sql"
	oldDismissalsGone       = 20270102150004
	seedDismissibleQuestion = `insert into comments (author, direct_session_id, body, created_at) values ('{"kind":"user","id":"carol"}', 's1', 'A question.', '2026-12-01 09:00Z') returning id::text`
)

func seedDismissibleAgent(t *testing.T, database *Store) {
	t.Helper()
	changeRow(t, database, `insert into projects (key, name, default_assignee) values ('TALKS', 'Talks', 'alice')`)
	changeRow(t, database, `insert into agent_sessions (id, project_key, placed_by_broker) values ('s1', 'TALKS', true)`)
}

func TestNothingNamesADismissedConversationsTable(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for table, want := range map[string]string{
		"user_agent_comment_thread_dismissed": "",
		"user_agent_thread_dismissed":         "",
		"user_agent_reply_read":               "user_agent_reply_read_row_security_stamp",
	} {
		if named := readText(t, database, `select coalesce(string_agg(p.proname, ' ' order by p.proname), '') from pg_proc p
			join pg_namespace n on n.oid = p.pronamespace
			where n.nspname = 'public' and position('`+table+`' in p.proname || p.prosrc || pg_get_function_arguments(p.oid)) <> 0`); named != want {
			t.Errorf("the functions that name %s are %q, want %q", table, named, want)
		}
	}
	if steps := readText(t, database, `select coalesce(string_agg(table_name, ' '), '') from key_fills where table_name like 'user\_agent%thread\_dismissed'`); steps != "" {
		t.Errorf("key_fills has a row for %s, want none", steps)
	}
}

func TestAReplyEndsADismissalWithoutTheOldTables(t *testing.T) {
	t.Parallel()
	for name, control := range map[string]bool{"this build": false, "control: the text of the function before": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			if control {
				before := openMigratedTestStore(t, oldDismissalsStand)
				text := readText(t, before, `select pg_get_functiondef('public.user_agent_comment_thread_dismissed_clear()'::regprocedure)`)
				changeRow(t, database, strings.Replace(text, "user_agent_comment_thread_dismissed_clear()", "user_threads_conversation_replied()", 1))
			}
			seedDismissibleAgent(t, database)
			root := insertReturningID(t, database, seedDismissibleQuestion)
			changeRow(t, database, `insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at)
				values ('carol', $1, 'comment', 's1', '2026-12-01 11:00Z', '2026-12-02Z')`, root)
			for _, reply := range []struct{ at, readThrough string }{
				{"2026-12-01 12:00Z", "11:00:00.000000"},
				{"2026-12-01 10:30Z", "10:29:59.999999"},
			} {
				_, err := database.Pool.Exec(t.Context(), `insert into comments (author, direct_session_id, reply_to, body, created_at)
					values ('{"kind":"session","id":"s1"}', 's1', $1, 'An answer.', $2::timestamptz)`, root, reply.at)
				if control {
					if missing := (*pgconn.PgError)(nil); !errors.As(err, &missing) || missing.Code != "42P01" {
						t.Errorf("the reply of %s ends with %v, want the missing table", reply.at, err)
					}
					return
				}
				if err != nil {
					t.Fatalf("the reply of %s: %v", reply.at, err)
				}
				contentWant(t, database, `select to_char(read_through at time zone 'UTC', 'HH24:MI:SS.US') || ', dismissed ' || coalesce(dismissed_at::text, 'no more') from user_threads`,
					reply.readThrough+", dismissed no more")
			}
		})
	}
}

// TestTheFoldRefusesADismissalThatWaitsForItsCopy runs the file that stops at a dismissal which would be lost, in a
// transaction of its own for each case.
func TestTheFoldRefusesADismissalThatWaitsForItsCopy(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, oldDismissalsStand)
	seedDismissibleAgent(t, database)
	conn := connectForTest(t, ctx, database)
	migration := readMigrationText(t, oldDismissalsUnnamed)
	message := insertReturningID(t, database, `insert into messages (author, target, body) values ('{"kind":"user","id":"carol"}', 'session:s1', 'A question.') returning id::text`)
	root := insertReturningID(t, database, seedDismissibleQuestion)
	outside := insertReturningID(t, database, `insert into comments (author, direct_session_id, body, broadcast_id) select author, direct_session_id, body, null from comments where id = '`+root+`' returning id::text`)
	const (
		noSuchPost   = "00000000-0000-4000-8000-00000000dead"
		notCopied    = "00000000-0000-4000-8000-0000000000ab"
		olderOnly    = `alter table user_agent_comment_thread_dismissed disable trigger user_threads_of_conversation_dismissal`
		threadsOnly  = `alter table user_threads disable trigger user_threads_to_conversation_dismissal`
		messagesOnly = `alter table user_agent_thread_dismissed disable trigger write_comment_dismissal_of_message`
		ofMessage    = `insert into user_agent_thread_dismissed (login, message_id, dismissed_at) values ('carol', '%s', '2026-12-02Z')`
		ofComment    = `insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at) values ('carol', '%s', '2026-12-02Z')`
		ofThread     = `insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at) values ('carol', '%s', 'comment', 's1', '2026-12-01Z', '2026-12-02Z')`
		aMessage     = `insert into messages (id, author, target, body) values ('` + notCopied + `', '{"kind":"user","id":"carol"}', 'session:s1', 'Another question.')`
		halfCopied   = `update moved_posts_copy set done = false, step = 'messages'`
		differ       = "dismissed conversations differ"
		waits        = "Run dispatch migrate of the release before this one"
	)
	for _, test := range []struct {
		name       string
		statements []string
		want       string
	}{
		{"no dismissal, and a copy that is half done", []string{halfCopied}, ""},
		{"a dismissal that a copy which is half done has not reached", []string{halfCopied, messageBridgeOffForTest, messagesOnly, aMessage, fmt.Sprintf(ofMessage, notCopied)}, waits},
		{"the message's dismissal, and a copy that is done", []string{fmt.Sprintf(ofMessage, message)}, ""},
		{"the message's dismissal, which the person took back later", []string{fmt.Sprintf(ofMessage, message), `update user_threads set dismissed_at = null`}, ""},
		{"a dismissal of a message that is not there", []string{messagesOnly, fmt.Sprintf(ofMessage, noSuchPost)}, "name no conversation with an agent"},
		{"equal dismissals", []string{fmt.Sprintf(ofComment, root), fmt.Sprintf(ofThread, outside)}, ""},
		{"a dismissal in the older table alone", []string{olderOnly, fmt.Sprintf(ofComment, root)}, differ},
		{"a dismissal of a post that is not there", []string{fmt.Sprintf(ofComment, noSuchPost)}, differ},
		{"a dismissal in user_threads alone", []string{threadsOnly, fmt.Sprintf(ofThread, root)}, differ},
		{"another time", []string{fmt.Sprintf(ofComment, root), threadsOnly, `update user_threads set dismissed_at = '2026-12-03Z'`}, differ},
		{"another reply left out", []string{fmt.Sprintf(ofComment, root), threadsOnly, `update user_threads set uncovered = array[gen_random_uuid()]`}, differ},
	} {
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, statement := range test.statements {
			if _, err := tx.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %s: %v", test.name, statement, err)
			}
		}
		_, err = tx.Exec(ctx, migration)
		if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
			t.Errorf("with %s the migration ends with %v, want %q", test.name, err, test.want)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

// TestTheKeyFillEndsWithoutTheDismissedConversations: the key fill of the release before is about to begin its first batch on
// the two tables of marks that stand when the two older ones go, and ends. Then a restore opens every step again, and the fill
// of this release ends too. In the control key_fills keeps the row of a table that is gone.
func TestTheKeyFillEndsWithoutTheDismissedConversations(t *testing.T) {
	t.Parallel()
	filled := map[string]int64{"user_agent_reply_read": 0, "user_threads": 1}
	tables := slices.Sorted(maps.Keys(filled))
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, migrationBefore(t, oldDismissalsStand))
	seedDismissibleAgent(t, database)
	root := insertReturningID(t, database, seedDismissibleQuestion)
	changeRow(t, database, `insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at) values ('carol', $1, '2026-12-02Z')`, root)
	changeRow(t, database, `insert into user_agent_reply_read (login, session_id, reply_id) values ('carol', 's1', $1)`, root)
	if err := database.NameKeyFillSteps(ctx); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `update key_fills set started_at = now(), done_at = now() where table_name <> all($1)`, tables)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		for _, table := range tables {
			if err := inReplicaRole(ctx, tx, `update `+table+` set `+strings.Join(RowSecurityClasses.KeyColumns(table), " = null, ")+` = null`); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	earlier := leftThrough(RowSecurityClasses, dismissedConversationsLeave)
	fill := holdKeyFillOf(t, database, earlier, slices.DeleteFunc(earlier.keyFills(), func(fill keyFill) bool { return !slices.Contains(tables, fill.table) }))
	if err := database.MigrateThrough(context.WithoutCancel(ctx), oldDismissalsGone); err != nil {
		t.Fatal(err)
	}
	fill.release()
	if err := testwait.Receive(t, "the key fill of the release before to end", fill.ended); err != nil {
		t.Errorf("the key fill of the release before ends with %v", err)
	}
	for _, table := range tables {
		if record := readKeyFill(t, database, table); !record.done || record.filled != filled[table] {
			t.Errorf("the step of %s is %+v, want it done with %d rows filled", table, record, filled[table])
		}
	}

	copyMovedPostWriters(t, database, 0)
	fillAfterARestore := func(want ...string) {
		t.Helper()
		changeRow(t, database, `update key_fills set started_at = null, done_at = null, next_block = 0 where table_name <> $1`, MovedPostWritersStep)
		if err := database.fillKeys(ctx, discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
			t.Fatalf("fill the keys: %v", err)
		}
		if left, err := keyFillsLeft(ctx, database.Pool); err != nil || !slices.Equal(left, want) {
			t.Errorf("after the fill %q is left (%v), want %q", left, err, want)
		}
	}
	fillAfterARestore()
	changeRow(t, database, `insert into key_fills (table_name) values ('user_agent_thread_dismissed')`)
	fillAfterARestore("the key fill of user_agent_thread_dismissed, a step of another release, has not ended")
}
