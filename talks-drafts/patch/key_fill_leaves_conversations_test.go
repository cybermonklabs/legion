//go:build testhooks

package store

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestAConversationMovesAndTheKeyFillEndsWithNoTableOfDismissals gives both tables of dismissed conversations other names, so
// whatever still walks one of them fails. In user_threads the same conversations take the new keys.
func TestAConversationMovesAndTheKeyFillEndsWithNoTableOfDismissals(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	seedContentProjects(t, db)
	changeRow(t, db, messageBridgeOffForTest)
	changeRow(t, db, `insert into agent_sessions (id, project_key, placed_by_broker) values ('s1', 'SEEDA', true)`)
	comment := insertReturningID(t, db, `insert into comments (author, direct_session_id, body) values ('{"kind":"user","id":"carol"}', 's1', 'A question.') returning id::text`)
	message := insertReturningID(t, db, `insert into messages (author, target, body) values ('{"kind":"user","id":"carol"}', 'session:s1', 'A question.') returning id::text`)
	changeRow(t, db, `insert into user_agent_comment_thread_dismissed (comment_id, login, dismissed_at) values ($1, 'carol', now())`, comment)
	changeRow(t, db, `insert into user_agent_thread_dismissed (message_id, login, dismissed_at) values ($1, 'carol', now())`, message)
	requireKeys := func(when string, want map[string]string) {
		t.Helper()
		for table, projects := range want {
			if held := readText(t, db, `select coalesce(string_agg(array_to_string(target_project_keys, ' ', 'none'), ', '), 'no row') from `+table); held != projects {
				t.Errorf("%s %s holds the projects %q, want %q", when, table, held, projects)
			}
		}
	}
	dismissals := []string{"user_agent_comment_thread_dismissed", "user_agent_thread_dismissed"}
	requireKeys("at first", map[string]string{dismissals[0]: "SEEDA", dismissals[1]: "SEEDA", "user_threads": "SEEDA"})

	for _, table := range dismissals {
		changeRow(t, db, `alter table `+table+` rename to `+table+`_gone`)
	}
	for what, statement := range map[string]string{
		"the agent changes its project": `update agent_sessions set project_key = 'SEEDB' where id = 's1'`,
		"the comment is saved":          `update comments set body = 'Said anew.' where direct_session_id = 's1'`,
		"the message is saved":          `update messages set body = 'Said anew.' where target = 'session:s1'`,
	} {
		if _, err := db.Pool.Exec(t.Context(), statement); err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	requireKeys("after the move", map[string]string{"user_threads": "SEEDB"})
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
	fillRowSecurityKeys(t, db)
	for _, table := range dismissals {
		changeRow(t, db, `alter table `+table+`_gone rename to `+table)
	}
	requireKeys("after the key fill", map[string]string{dismissals[0]: "SEEDA", dismissals[1]: "SEEDA", "user_threads": "SEEDB"})
}
