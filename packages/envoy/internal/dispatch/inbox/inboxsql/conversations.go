package inboxsql

import "github.com/sjawhar/envoy/internal/dispatch/access"

// ConversationMarks is the set conversation_marks: of each conversation with an agent that the person $1 marked, the first
// post, the time up to which they read it and the time at which they dismissed it. A statement reads the set once and joins
// it by a hash. A subquery for each first post compares each with each.
var ConversationMarks = conversationMarks(`is not null`)

// ConversationMarksWith is ConversationMarks for the conversations with one agent, an expression of its session.
func ConversationMarksWith(agent string) string { return conversationMarks(`= ` + agent) }

func conversationMarks(agent string) string {
	return `
	conversation_marks as materialized (
		select thread_id, read_through, dismissed_at from user_threads where login = $1 and agent_session_id ` + agent + `
	),`
}

// OwnConversation passes the row of a comment that begins a conversation of login, a canonical one, with an agent. Its first
// terms are the predicate of the index comments_direct_roots, whose key the last one reads.
func OwnConversation(row, login string) string {
	return row + `.direct_session_id is not null and ` + row + `.reply_to is null and ` + row + `.author->>'kind' = 'user'
		  and lower(` + row + `.author->>'id') = ` + login
}

// UnreadReply passes the row reply, which an agent wrote in a conversation of the person $1, where the person has not read
// it. It is later than agentAt, up to which they read or cleared the agent's conversations, and than conversationAt, up to
// which they read this one, and no dismissal covers it. dismissal is the time of the person's dismissal of the conversation,
// also of one that has ended for a viewer (AgentDismissals).
func UnreadReply(reply, agentAt, conversationAt, dismissal string) string {
	return reply + `.created_at > coalesce(greatest(` + agentAt + `, ` + conversationAt + `), '-infinity'::timestamptz)
			  and ` + notCovered(reply, dismissal)
}

// ReplyLeftOut passes the row reply of a dismissed conversation of the person $1 where the dismissal leaves it out. It covers
// each other one: the database adds every reply that comes later to the list, or ends the dismissal.
func ReplyLeftOut(reply string) string {
	return reply + `.id in (select unnest(uncovered) from user_threads where login = $1 and uncovered is not null)`
}

func notCovered(reply, dismissal string) string {
	return `(` + dismissal + ` is null or ` + ReplyLeftOut(reply) + `)`
}

// ConversationReads selects how far the person $1 has read each conversation with an agent of roots, an expression of
// uuid[], as root_id, session_id and at. $1 and $2 both hold their canonical login. It names only a conversation in which
// they read a later reply than before. shown is true of a reply that the request showed, and names it as the row reply and
// its conversation as the row root.
//
// at is the time of the last reply that the person saw before the first one that they missed. They missed a reply that the
// request did not show and that no dismissal covers, where the conversation's own agent wrote it, or where it is hidden from
// viewer, which binds what the request may read. An older reply of a second agent that the request may read is passed over:
// the page shows it, and no write names it. So is a reply that the person may not read at their own sign-in. A statement of a
// person who sees every row names no viewer.
//
// The caller holds the first posts, in a statement before this one: a reply that is stored while it waits for them is missed.
func ConversationReads(roots, shown, viewer string) string {
	viewers, readable, missable := "", "", ""
	if viewer != "" {
		viewers = `
	person as materialized (select ` + access.RecordedPersonSQL("$1::text") + ` as arg),
	request as materialized (select ` + viewer + ` as arg),`
		readable = `
		  and ` + ReplyRead("reply", "root.session_id", "(select arg from person)")
		missable = ` or not ` + ReplyRead("reply", "root.session_id", "(select arg from request)")
	}
	return MyAgentMarks + viewers + `
	root as (
		select root.id, root.direct_session_id as session_id,
		       greatest(held.read_through, ` + agentMarkOf("root.direct_session_id") + `) as read_through, held.dismissed_at
		from comments root
		left join user_threads held on held.login = $1 and held.thread_id = root.id
		where root.id = any(` + roots + `) and ` + OwnConversation("root", "$1") + `
	), written as (
		select root.id as root_id, root.session_id, reply.created_at,
		       not (` + shown + `) and ` + notCovered("reply", "root.dismissed_at") + ` as unseen,
		       reply.author->>'id' = root.session_id` + missable + ` as missable
		from root join comments reply on reply.reply_to = root.id
		where reply.author->>'kind' = 'session'
		  and reply.created_at > coalesce(root.read_through, '-infinity'::timestamptz)` + readable + `
	), walked as (
		select root_id, session_id, created_at, unseen,
		       bool_or(unseen and missable) over (partition by root_id order by created_at) as missed
		from written
	)
	select root_id, session_id, max(created_at) as at from walked
	where not missed and not unseen
	group by root_id, session_id`
}
