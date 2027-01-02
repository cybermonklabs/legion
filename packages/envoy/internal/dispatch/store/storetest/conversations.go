package storetest

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RepliesRead names, in the order of their ids, the replies of agents that the person has read by the time of their
// conversation.
func RepliesRead(t testing.TB, database *store.Store, login string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select reply.id::text from user_threads held
		join comments reply on reply.reply_to = held.thread_id and reply.author->>'kind' = 'session' and reply.created_at <= held.read_through
		where held.login = $1 and held.agent_session_id is not null order by 1`, login)
	if err != nil {
		t.Fatalf("storetest: read the replies that %s has read: %v", login, err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("storetest: read the replies that %s has read: %v", login, err)
	}
	return read
}
