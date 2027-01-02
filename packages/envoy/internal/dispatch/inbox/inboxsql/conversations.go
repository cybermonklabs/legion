package inboxsql

import "github.com/sjawhar/envoy/internal/dispatch/access"

// ConversationMarks is the set conversation_marks: of each conversation with an agent that the person $1 marked, the first
// post, the time up to which they read it and the time at which they dismissed it. A statement reads the set once and joins
// it by a hash. A subquery for each first post compares each with each.
const ConversationMarks = `
	conversation_marks as materialized (
		select thread_id, read_through, dismissed_at from user_threads where login = $1 and agent_session_id is not null
	),`

// UnreadReply passes the row reply, which an agent wrote in a conversation of the person $1, where the person has not read
// it. It is later than agentAt, up to which they read or cleared the agent's conversations, their mark on the conversation
// does not cover it (ReplyCovered), and they did not read it by its id.
func UnreadReply(reply, agentAt, readThrough, dismissal string) string {
	return reply + `.created_at > coalesce(` + agentAt + `, '-infinity'::timestamptz)
			  and (` + ReplyCovered(reply, readThrough, dismissal) + `) is not true
			  and not exists (
				select 1 from user_agent_reply_read listed
				where listed.login = $1 and listed.reply_id = ` + reply + `.id
			  )`
}

// ReplyCovered passes the row reply where the mark of the person $1 on its conversation covers it. They read the conversation
// up to readThrough, or dismissed it at dismissal, which does not leave the reply out, and ReplyPassedUnread does not pass it.
// dismissal is also the time of one that has ended for a viewer (AgentDismissals). Without a mark, both times and the answer
// are null.
func ReplyCovered(reply, readThrough, dismissal string) string {
	return `(` + reply + `.created_at <= ` + readThrough + ` or ` + dismissal + ` is not null and not ` + ReplyLeftOut(reply) + `)
			  and not ` + ReplyPassedUnread(reply)
}

// ReplyLeftOut passes the row reply of a dismissed conversation of the person $1 where the dismissal leaves it out. It covers
// each other one: the database adds every reply that comes later to the list, or ends the dismissal.
func ReplyLeftOut(reply string) string {
	return reply + `.id in (select unnest(uncovered) from user_threads where login = $1 and uncovered is not null)`
}

// ReplyPassedUnread passes the row reply where the person $1 has not read it although they read its conversation until later. A
// dismissal that stands leaves each such reply out.
func ReplyPassedUnread(reply string) string {
	return reply + `.id in (select unnest(passed_unread_replies) from user_threads where login = $1 and passed_unread_replies is not null)`
}

// ConversationReads selects how far the person $1 has read each conversation with an agent of roots, an expression of
// uuid[], as root_id, session_id, at and passed_unread_replies. $1 and $2 both hold their canonical login. It names only a
// conversation in which they read a later reply than before, or one that ReplyPassedUnread passes. shown is true of a reply
// that the request showed, and names it as the row reply and its conversation as the row root.
//
// at is the time of the last reply that the person saw before the first one that they missed. They missed a reply that the
// request did not show, that no dismissal covers and that the list does not hold, where the conversation's own agent wrote
// it, or where it is hidden from viewer, which binds what the request may read. An older reply of a second agent that the
// request may read is passed over: the page shows it, and no write names it. So is a reply that the person may not read at
// their own sign-in. A statement of a person who sees every row names no viewer.
//
// passed_unread_replies is what stays of the list: no reply that the request showed, and none that their mark on the agent covers
// where the request showed a newer one.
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
		select root.id, root.direct_session_id as session_id, ` + agentMarkOf("root.direct_session_id") + ` as agent_at,
		       held.read_through, held.dismissed_at, held.passed_unread_replies
		from comments root
		left join user_threads held on held.login = $1 and held.thread_id = root.id
		where root.id = any(` + roots + `) and root.direct_session_id is not null and root.reply_to is null
		  and root.author->>'kind' = 'user' and lower(root.author->>'id') = $1
	), written as (
		select root.id as root_id, reply.created_at,
		       not (` + shown + `) and ` + UnreadReply("reply", "root.agent_at", "root.read_through", "root.dismissed_at") + ` as unseen,
		       reply.author->>'id' = root.session_id` + missable + ` as missable
		from root join comments reply on reply.reply_to = root.id
		where reply.author->>'kind' = 'session'
		  and reply.created_at > coalesce(greatest(root.read_through, root.agent_at), '-infinity'::timestamptz)` + readable + `
	), walked as (
		select root_id, created_at, unseen,
		       bool_or(unseen and missable) over (partition by root_id order by created_at) as missed
		from written
	), reached as (
		select root_id, max(created_at) as at from walked where not missed and not unseen group by root_id
	), seen as (
		select root.id as root_id, array_agg(reply.id) as replies, max(reply.created_at) as newest
		from root join comments reply on reply.reply_to = root.id
		where root.passed_unread_replies is not null and reply.author->>'kind' = 'session' and ` + shown + `
		group by root.id
	)
	select root.id as root_id, root.session_id, coalesce(reached.at, root.read_through) as at, (
		select array_agg(kept.id order by kept.created_at, kept.id) from comments kept
		where kept.id = any(root.passed_unread_replies) and (kept.id = any(seen.replies)) is not true
		  and (kept.created_at <= root.agent_at and kept.created_at < seen.newest) is not true
	) as passed_unread_replies
	from root
	left join reached on reached.root_id = root.id
	left join seen on seen.root_id = root.id
	where reached.at is not null or root.passed_unread_replies && seen.replies`
}
