package storetest

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// LetThreadRowsLackAPart lets a row of user_threads in database stand without a project, and without a read_through on a
// comment or a message too, which the migrated schema refuses.
func LetThreadRowsLackAPart(t testing.TB, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `alter table user_threads drop constraint user_threads_snooze_alone, drop constraint user_threads_snoozed_kind,
		alter column project_key drop not null`); err != nil {
		t.Fatalf("storetest: let the rows of user_threads lack a part: %v", err)
	}
}

func plantThreadRow(t testing.TB, database *store.Store, what, login, thread, insert string, args ...any) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), `delete from user_threads where login = $1 and thread_id = $2`, login, thread); err != nil {
			return err
		}
		planted, err := tx.Exec(t.Context(), insert, append([]any{login, thread}, args...)...)
		if err == nil && planted.RowsAffected() != 1 {
			err = fmt.Errorf("inserted %d rows, want 1", planted.RowsAffected())
		}
		return err
	}); err != nil {
		t.Fatalf("storetest: plant %s of %s on thread %s: %v", what, login, thread, err)
	}
}

// PlantSnoozeAlone gives login a row on thread, an ask, a comment or a message by kind, that gives no part in it. The row
// replaces the one that login holds there, and keeps the time of its snooze. Where none stands, the time has passed, so the
// row hides no question.
func PlantSnoozeAlone(t testing.TB, database *store.Store, login, kind, thread string) {
	t.Helper()
	var until *time.Time
	if err := database.Pool.QueryRow(t.Context(), `
		select (select snoozed_until from user_threads where login = $1 and thread_id = $2)`, login, thread).Scan(&until); err != nil {
		t.Fatalf("storetest: read the snooze of %s on thread %s: %v", login, thread, err)
	}
	plantThreadRow(t, database, "a snooze alone", login, thread, `
		insert into user_threads (login, thread_id, kind, project_key, issue_key, artifact_id, snoozed_until)
		select $1, root.id, root.kind, coalesce(i.project_key, a.project_key), root.issue_key, root.artifact_id,
		       coalesce($4::timestamptz, now() - interval '1 day')
		from (
			select 'ask' as kind, id, issue_key, artifact_id from asks
			union all select 'comment', id, issue_key, artifact_id from comments
			union all select 'message', id, issue_key, null from messages
		) root
		left join issues i on i.key = root.issue_key
		left join artifacts a on a.id = root.artifact_id
		where root.id = $2 and root.kind = $3`, kind, until)
}

// ConversationMark is how far a person read and dismissed a conversation with an agent, and its last reply.
type ConversationMark struct {
	ReadThrough            time.Time
	RepliedAt, DismissedAt *time.Time
	LastReply              *string
}

// PlantConversation gives login a row, without a project, for the conversation with an agent that the message root starts.
// The row replaces the one that login holds there.
func PlantConversation(t testing.TB, database *store.Store, login, root string, mark ConversationMark) {
	t.Helper()
	plantThreadRow(t, database, "a conversation", login, root, `
		insert into user_threads (login, thread_id, kind, read_through, replied_at, last_reply_id, dismissed_at)
		values ($1, $2, 'message', $3, $4, $5, $6)`, mark.ReadThrough, mark.RepliedAt, mark.LastReply, mark.DismissedAt)
}

// ThreadRowsOf are the rows of user_threads that login holds, each whole as JSON, in the order of their threads.
func ThreadRowsOf(t testing.TB, database *store.Store, login string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select to_jsonb(u)::text from user_threads u where u.login = $1 order by u.thread_id`, login)
	if err != nil {
		t.Fatalf("storetest: read the thread rows of %s: %v", login, err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("storetest: read the thread rows of %s: %v", login, err)
	}
	return held
}
