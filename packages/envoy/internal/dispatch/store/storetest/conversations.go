package storetest

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ConversationsApart names each person and conversation with an agent, as "login first-post", whose dismissal in
// user_threads differs from the one in user_agent_comment_thread_dismissed, in its time or in the replies that it leaves
// out, or whose read_through covers a reply that is later than the person's time on the agent, that passed_unread_replies does not
// name and that user_agent_reply_read lacks. A dismissal without its first post is in the older table alone, and is not named.
func ConversationsApart(t testing.TB, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		with held as (
			select login, thread_id, agent_session_id, read_through, dismissed_at, uncovered, passed_unread_replies from user_threads where agent_session_id is not null
		), older as (
			select marked.login, marked.comment_id as thread_id, marked.dismissed_at, marked.uncovered from user_agent_comment_thread_dismissed marked
			join comments root on root.id = marked.comment_id
		)
		select login || ' ' || thread_id from held full join older using (login, thread_id)
		where (held.dismissed_at, held.uncovered) is distinct from (older.dismissed_at, older.uncovered)
		union
		select held.login || ' ' || held.thread_id from held
		join comments reply on reply.reply_to = held.thread_id and reply.author->>'kind' = 'session' and reply.created_at <= held.read_through
			and (reply.id = any(held.passed_unread_replies)) is not true
		left join user_agent_read agent on agent.login = held.login and agent.session_id = held.agent_session_id
		where (agent.read_through is null or reply.created_at > agent.read_through)
		  and not exists (select from user_agent_reply_read listed where listed.login = held.login and listed.reply_id = reply.id)
		order by 1`)
	if err != nil {
		t.Fatalf("storetest: compare the conversations with agents: %v", err)
	}
	apart, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("storetest: compare the conversations with agents: %v", err)
	}
	return apart
}
