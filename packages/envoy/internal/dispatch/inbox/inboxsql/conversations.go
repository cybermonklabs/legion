package inboxsql

// ConversationMarks is the set conversation_marks: of each conversation with an agent that the person $1 marked, the first
// post, the time up to which they read it and the time at which they dismissed it. A statement reads the set once and joins
// it by a hash. A subquery for each first post compares each with each.
const ConversationMarks = `
	conversation_marks as materialized (
		select thread_id, read_through, dismissed_at from user_threads where login = $1 and agent_session_id is not null
	),`

// UnreadReply passes the row reply, which an agent wrote in a conversation of the person $1, where the person has not read
// it. It is later than agentAt, up to which they read or cleared the agent's conversations, and than conversationAt, up to
// which they read this one, and they did not read it by its id.
func UnreadReply(reply, agentAt, conversationAt string) string {
	return reply + `.created_at > coalesce(greatest(` + agentAt + `, ` + conversationAt + `), '-infinity'::timestamptz)
			  and not exists (
				select 1 from user_agent_reply_read listed
				where listed.login = $1 and listed.reply_id = ` + reply + `.id
			  )`
}
