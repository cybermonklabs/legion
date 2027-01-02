//go:build testhooks

package store

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestAConversationMovesAndTheKeyFillEndsWithNoTableOfDismissals: where a conversation goes to an agent of another project,
// the row of a person's marks on it takes the new keys, and so it does from the key fill.
func TestAConversationMovesAndTheKeyFillEndsWithNoTableOfDismissals(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	seedContentProjects(t, db)
	changeRow(t, db, `insert into agent_sessions (id, project_key, placed_by_broker) values ('s1', 'SEEDA', true), ('s2', 'SEEDB', true)`)
	root := insertReturningID(t, db, `insert into comments (author, direct_session_id, body) values ('{"kind":"user","id":"carol"}', 's1', 'A question.') returning id::text`)
	changeRow(t, db, `insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at)
		select 'carol', id, 'comment', direct_session_id, created_at, now() from comments where id = $1`, root)
	const project = `select coalesce(subject_project, 'none') from user_threads`
	contentWant(t, db, project, "SEEDA")
	changeRow(t, db, `update comments set direct_session_id = 's2' where id = $1`, root)
	contentWant(t, db, project, "SEEDB")

	if err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
		for _, table := range []string{"comments", "user_threads"} {
			if err := inReplicaRole(t.Context(), tx, `update `+table+` set `+strings.Join(RowSecurityClasses.KeyColumns(table), " = null, ")+` = null`); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	contentWant(t, db, project, "none")
	if done, err := CopyMovedPostWriters(t.Context(), db.Pool); err != nil || !done.Whole {
		t.Fatalf("the release pass over the direct posts ends with %+v, %v, want nothing left", done, err)
	}
	fillRowSecurityKeys(t, db)
	contentWant(t, db, project, "SEEDB")
}
