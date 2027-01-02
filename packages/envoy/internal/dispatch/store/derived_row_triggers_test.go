//go:build testhooks

package store

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestASessionsReplyEndsADismissalThatItsWriterCannotSee: the rows that a write derives follow from
// the row that it saves, and not from what its writer can see. Nobody sees a row that has no keys yet.
func TestASessionsReplyEndsADismissalThatItsWriterCannotSee(t *testing.T) {
	t.Parallel()
	const (
		question  = "a7000000-0000-4000-8000-000000000001"
		dismissed = `select coalesce(string_agg(login, ',' order by login), '') from user_threads where dismissed_at is not null and uncovered is null`
	)
	for _, test := range []struct{ name, rights, left string }{
		{name: "the trigger runs as its owner", left: ""},
		{name: "control with the caller's rights", rights: `alter function public.user_threads_conversation_replied() security invoker`, left: "alice"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedContentProjects(t, database)
			beginKeyFills(t, database)
			contentExec(t, database, `insert into agent_sessions (id, person) values ('replier', 'carol')`)
			contentExec(t, database, `insert into comments (id, direct_session_id, author, body)
				values ($1, 'replier', '{"kind":"user","id":"alice"}', 'Which form?')`, question)
			contentExec(t, database, `insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at)
				values ('alice', $1, 'comment', 'replier', now(), now())`, question)
			if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
				return inReplicaRole(t.Context(), tx, `update user_threads set `+strings.Join(RowSecurityClasses.KeyColumns("user_threads"), " = null, ")+` = null`)
			}); err != nil {
				t.Fatal(err)
			}
			if test.rights != "" {
				changeRow(t, database, test.rights)
			}
			if err := contentIssueRequest(t.Context(), database, "SEEDA", func(tx pgx.Tx) error {
				var seen string
				if err := tx.QueryRow(t.Context(), dismissed).Scan(&seen); err != nil || seen != "" {
					return fmt.Errorf("the writer reads the dismissals of %q (%v), want none", seen, err)
				}
				_, err := tx.Exec(t.Context(), `insert into comments (direct_session_id, author, body, reply_to)
					values ('replier', '{"kind":"session","id":"replier"}', 'The first', $1)`, question)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			contentWant(t, database, dismissed, test.left)
		})
	}
}
