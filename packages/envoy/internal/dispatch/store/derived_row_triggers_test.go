package store

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestASessionsReplyEndsADismissalThatItsWriterCannotSee: the rows that a write derives follow from
// the row that it saves, and not from what its writer can see.
func TestASessionsReplyEndsADismissalThatItsWriterCannotSee(t *testing.T) {
	t.Parallel()
	const (
		question  = "a7000000-0000-4000-8000-000000000001"
		dismissed = `select coalesce(string_agg(login, ',' order by login), '') from user_agent_thread_dismissed`
	)
	for _, test := range []struct{ name, rights, left string }{
		{name: "the trigger runs as its owner", left: ""},
		{name: "control with the caller's rights", rights: `alter function public.user_agent_thread_dismissed_clear() security invoker`, left: "alice"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			messagesAlone(t, database)
			seedContentProjects(t, database)
			beginKeyFills(t, database)
			contentExec(t, database, `insert into session_history_complete (complete_from) values ('-infinity')`)
			contentExec(t, database, `insert into agent_sessions (id, person) values ('replier', 'carol')`)
			contentExec(t, database, `insert into messages (id, target, author, body)
				values ($1, '{"kind":"session","id":"replier"}', '{"kind":"user","id":"alice"}', 'Which form?')`, question)
			contentExec(t, database, `insert into user_agent_thread_dismissed (login, message_id, dismissed_at) values ('alice', $1, now())`, question)
			if test.rights != "" {
				changeRow(t, database, test.rights)
			}
			if err := contentIssueRequest(t.Context(), database, "SEEDA", func(tx pgx.Tx) error {
				var seen string
				if err := tx.QueryRow(t.Context(), dismissed).Scan(&seen); err != nil || seen != "" {
					return fmt.Errorf("the writer reads the dismissals of %q (%v), want none", seen, err)
				}
				_, err := tx.Exec(t.Context(), `insert into messages (target, author, body, in_reply_to)
					values ('{"kind":"session","id":"replier"}', '{"kind":"session","id":"replier"}', 'The first', $1)`, question)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			contentWant(t, database, dismissed, test.left)
		})
	}
}
