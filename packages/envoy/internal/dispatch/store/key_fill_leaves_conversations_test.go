//go:build testhooks

package store

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

// TestAConversationMovesAndTheKeyFillEndsWithNoTableOfDismissals gives both tables of dismissed conversations other names, so
// whatever still walks one of them fails. In user_threads the same conversation takes the new keys.
func TestAConversationMovesAndTheKeyFillEndsWithNoTableOfDismissals(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	facts.LoadHandWrittenRows(t, db.Pool)
	seedContentProjects(t, db)
	changeRow(t, db, messageBridgeOffForTest)
	changeRow(t, db, `insert into agent_sessions (id, project_key, placed_by_broker) values ('s1', 'SEEDA', true), ('s2', 'SEEDB', true)`)
	comment := insertReturningID(t, db, `insert into comments (author, direct_session_id, body) values ('{"kind":"user","id":"carol"}', 's1', 'A question.') returning id::text`)
	message := insertReturningID(t, db, `insert into messages (author, target, body) values ('{"kind":"user","id":"carol"}', 'session:s1', 'A question.') returning id::text`)
	changeRow(t, db, `insert into user_agent_comment_thread_dismissed (comment_id, login, dismissed_at) values ($1, 'carol', now())`, comment)
	changeRow(t, db, `insert into user_agent_thread_dismissed (message_id, login, dismissed_at) values ($1, 'carol', now())`, message)
	requireProjects := func(when, ofDismissals, ofThread string) {
		t.Helper()
		for _, row := range []struct{ table, where, want string }{
			{"user_agent_comment_thread_dismissed", "comment_id = '" + comment + "'", ofDismissals},
			{"user_agent_thread_dismissed", "message_id = '" + message + "'", ofDismissals},
			{"user_threads", "thread_id = '" + comment + "'", ofThread},
		} {
			if held := readText(t, db, `select coalesce(`+RowSecurityClasses[row.table].KeyColumn()+`, 'none') from `+row.table+` where `+row.where); held != row.want {
				t.Errorf("%s the conversation's row of %s holds the project %s, want %s", when, row.table, held, row.want)
			}
		}
	}
	requireProjects("at first", "SEEDA", "SEEDA")

	dismissals := []string{"user_agent_comment_thread_dismissed", "user_agent_thread_dismissed"}
	for _, table := range dismissals {
		changeRow(t, db, `alter table `+table+` rename to `+table+`_gone`)
	}
	for id, statement := range map[string]string{
		comment: `update comments set direct_session_id = 's2' where id = $1`,
		message: `update messages set target = 'session:s2' where id = $1`,
	} {
		if _, err := db.Pool.Exec(t.Context(), statement, id); err != nil {
			t.Errorf("the conversation goes to an agent of another project, by %s: %v", statement, err)
		}
	}
	if err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
		for _, table := range []string{"comments", "messages", "user_threads"} {
			if err := inReplicaRole(t.Context(), tx, `update `+table+` set `+strings.Join(RowSecurityClasses.KeyColumns(table), " = null, ")+` = null`); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if done, err := CopyMovedPostWriters(t.Context(), db.Pool); err != nil || !done.Whole {
		t.Fatalf("the release pass over the direct posts ends with %+v, %v, want nothing left", done, err)
	}
	fillRowSecurityKeys(t, db)
	for _, table := range dismissals {
		changeRow(t, db, `alter table `+table+`_gone rename to `+table)
	}
	requireProjects("after the move and the key fill", "SEEDA", "SEEDB")
}
