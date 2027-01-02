package inboxsql

import "github.com/sjawhar/envoy/internal/dispatch/access"

// The Agent half of every Inbox state, read one root at a time.
//
// An Agent row is one of the person's direct posts to an agent session holding a reply from that
// session. Those rows come from the posts themselves, since an Agent thread has no row of its own,
// so every read starts from the roots its state names and asks each root's thread what the row
// shows:
//
//   - state=unread reads the roots holding a reply the person has not read;
//   - state=inbox reads the roots they have not dismissed;
//   - state=dismissed reads the dismissal marks themselves, in the order the view answers in, cut
//     to the page, so a page costs the page. For a viewer that a row can be hidden from, the cut walks
//     the thread of each root down to its last row, for one reply that they may read.
//
// A root is a comment that starts a direct conversation (comments.direct_session_id), and a moved
// direct message's root is the comment with its id. Each read is one pass over its own roots with
// index probes per root: the person's roots (comments_direct_roots), the replies of one root's
// thread, every one stored against the root (comments_reply_to), the dismissal mark
// (user_agent_comment_thread_dismissed's primary key, or its login/dismissed_at index when the
// marks are what is read, and its index on the few that leave a reply out), the session's marks and
// the replies read by id.
//
// The definition of "a reply this login has not read in this session" is the one that the Agents
// page's New replies badge (agentStatesQuery, api/inbox/agent_states.go) and the conversation window
// read: a session's own reply under a root this person wrote to that session, newer than the
// later of their read mark (user_agent_read, keyed on the canonical login $1) and their Clear
// (user_agent_state, keyed on the raw actor id $2 - the asymmetry that statement records), and not
// one they have read by its id (user_agent_reply_read). The reads here ask that question of one root
// at a time rather than of every agent at once, and myAgentUnreadReplyTest is the one place this
// file spells it, so the two can differ in what they cost and not in what they mean.
//
// Parameters are unreadDirectRepliesArgs (api/inbox/replies.go), so the first free one is
// $4, the number of rows a page read takes (null for every row), and a Dismissed page resumes from
// $5 and $6; a count read binds neither.

// agentThreadCTE reads one root's thread: every post stored against it, which is every reply of
// its conversation. root is the expression naming that root, so the read is per root and a read
// pays for the roots it answers.
func agentThreadCTE(root string) string {
	// The read's own alias is `written`, never `c`: root is an expression of the read above this
	// one, and an alias this CTE shared with that read would shadow it - `c.reply_to = c.id`,
	// which answers no row at all.
	return `
		with thread as (
			select written.id, written.author, written.created_at, written.body
			from comments written where written.reply_to = ` + root + `
		)`
}

// MyAgentMarks is every session this person has a read mark or a Clear for: the canonical login
// keys the read mark and the raw actor id the Clear, the asymmetry that agentStatesQuery
// (api/inbox/agent_states.go) records. It is materialized and read once per
// statement rather than per root - a person has a row here per session they have ever read or
// cleared, a handful, where the roots are every direct post they ever sent.
const MyAgentMarks = `
	with marks as materialized (
		select coalesce(marked.session_id, cleared.session_id) as session_id,
		       greatest(marked.read_through, cleared.cleared_before) as at
		from (select session_id, read_through from user_agent_read where login = $1) marked
		full join (select session_id, cleared_before from user_agent_state where login = $2) cleared
		  on cleared.session_id = marked.session_id
	),`

// agentMarkOf is the later of the person's read mark and their Clear for one session, which a
// reply is unread after. A session they have neither for reads as -infinity, so every reply in it
// is unread, exactly as the full join above leaves it.
func agentMarkOf(session string) string {
	return `coalesce((select at from marks where marks.session_id = ` + session + `),
			  '-infinity'::timestamptz)`
}

// myAgentUnreadReplyTest is this file's one spelling of "a reply the person has not read": newer
// than the mark for its session, and not read by its id. reply names the reply and mark the mark,
// both as expressions, since each read asks it of a row of its own walk - and each read takes the
// mark once per root rather than once per reply, which is two index reads a reply saved.
func myAgentUnreadReplyTest(reply, mark string) string {
	return `created_at > ` + mark + `
			  and not exists (
				select 1 from user_agent_reply_read
				where user_agent_reply_read.login = $1 and user_agent_reply_read.reply_id = ` + reply + `
			  )`
}

// ReplyRead passes a reply of a person's conversation with an agent where viewer may read it. The one
// that addressed wrote, the agent that the conversation is with, is read with the conversation, so a
// statement asks access.ConversationClause or whether viewer may read that agent too. Any other is
// judged as the direct post it is. Both hold the reply back from a viewer who is not open where it stands in a project that they
// do not see. reply names the row of the reply, with its id and author.
func ReplyRead(reply, addressed, viewer string) string {
	return `case when ` + reply + `.author->>'id' = ` + addressed + ` or ` + access.EveryRowSeen(viewer) + ` then ` + access.DirectProjectClause(reply+`.id`, viewer) + `
			else ` + access.DirectPostClause(reply+`.id`, viewer) + ` end`
}

// ReplyFound passes the row reply where viewer finds it in the Inbox, under the root of the row root.
func ReplyFound(root, reply, viewer string) string {
	return `(` + access.EveryRowSeen(viewer) + ` or ` + access.ConversationClause(root, viewer) + `
			and ` + ReplyRead(reply, root+".direct_session_id", viewer) + `)`
}

// MyAgentRootFilter is what makes a comment one of the person's direct posts to a session: a post
// of theirs that starts a direct conversation, excluding a command the session took as a turn,
// whose receipt the live conversation already shows. Its first line is comments_direct_roots'
// predicate, whose key the author test reads, so the Inbox's own states read the person's roots
// through that index. row names the relation it reads the comment from, since the Dismissed view
// reads that comment by its primary key and the write recipients read the root of a session's
// write.
func MyAgentRootFilter(row string) string {
	return row + `.direct_session_id is not null and ` + row + `.reply_to is null and ` + row + `.author->>'kind' = 'user'
		  and lower(` + row + `.author->>'id') = $1
		  and ($3::text is null or ` + row + `.direct_session_id = $3::text)
		  and not (left(` + row + `.body, 1) in ('/', '!') and exists (
			select 1 from comment_deliveries delivered
			where delivered.comment_id = ` + row + `.id and delivered.accepted_as = 'user_turn'
		  ))`
}

// AgentDismissals is the relation of the dismissals of the person $1 that stand for viewer: comment_id and dismissed_at.
// One with no list in uncovered covers every reply that the conversation has. One with a list leaves those replies out, and
// stands while ReplyRead passes none of them for viewer. Whether viewer may read the conversation at all is
// access.ConversationClause, which a statement asks too. The list is compared by id and by no time: the trigger
// user_agent_comment_thread_dismissed_clear writes it, or deletes the row, in the transaction that writes a session's reply.
//
// It names the few dismissals that do not stand, by the index on those with a list, so that a read of all the others is a
// read of their index alone.
func AgentDismissals(viewer string) string {
	return `(
			select comment_id, dismissed_at from user_agent_comment_thread_dismissed
			where login = $1 and comment_id not in (` + endedAgentDismissals(viewer) + `)
		)`
}

// endedAgentDismissals selects the dismissals of the person $1 that leave out a reply which viewer may read (ReplyRead). Whether an
// open viewer may read one depends on agents alone: the one that wrote it, and those of the conversation. So one question is asked
// of all the writers (access.AskedSessions), and then one of the agents of the conversations where a writer passed. Any other viewer
// is also held to the project that the reply stands in, and is asked about one reply of each kind.
func endedAgentDismissals(viewer string) string {
	if viewer == EveryRow {
		return `
				select partial.comment_id from user_agent_comment_thread_dismissed partial
				join comments answer on answer.id = any(partial.uncovered)
				where partial.login = $1 and partial.uncovered is not null`
	}
	open := access.ViewerFlag(viewer, "open")
	itself := `(author = addressed or coalesce(` + viewer + `::jsonb->>'session' in (addressed, writer), false))`
	return `
				with listing as materialized (
					select comment_id, uncovered from user_agent_comment_thread_dismissed where login = $1 and uncovered is not null
				), begun as materialized (
					` + access.FirstPostsSQL(`select comment_id from listing`) + `
				), left_out as materialized (
					select begun.id as root_id, begun.direct_session_id as addressed, answer.id, answer.author, answer.writer, answer.project_key
					from listing join begun on begun.id = listing.comment_id cross join lateral (
						select c.id, c.author->>'id' as author, ` + access.WritingSession("c.author") + ` as writer, c.project_key
						from comments c where c.id = any(listing.uncovered)
					) answer
				), heard as materialized (
					with ` + access.AskedSessions(`select writer from left_out`, viewer) + `
					select root_id, bool_or(` + itself + `) as itself from left_out
					where ` + open + ` and (` + itself + ` or writer is null or writer in (select id from visible_session))
					group by root_id
				), heard_begun as materialized (
					select begun.* from begun where id in (select root_id from heard where not itself)
				), ` + access.AskedSessions(access.FirstPostSessions("heard_begun"), viewer) + `
				select root_id from heard where itself
				union all
				select id from heard_begun where ` + access.ConversationClauseAmongAsked("heard_begun", viewer) + `
				union all
				select root_id from left_out where ` + access.EveryRowSeen(viewer) + `
				union all
				select unnest(alike.root_ids) from (
					select (array_agg(left_out.id))[1] as id, left_out.addressed, array_agg(left_out.root_id) as root_ids
					from left_out join begun on begun.id = left_out.root_id
					where not ` + open + ` and not ` + access.EveryRowSeen(viewer) + `
					group by left_out.addressed, begun.author, left_out.author, left_out.writer, left_out.project_key
					offset 0
				) alike join comments answer on answer.id = alike.id
				where ` + ReplyRead("answer", "alike.addressed", viewer) + `
				`
}

// UncoveredReplies is the ids of the unread replies under the root r that viewer may not read, which a dismissal by viewer
// leaves out. The statement has the marks of MyAgentMarks.
func UncoveredReplies(viewer string) string {
	return `case when ` + access.EveryRowSeen(viewer) + ` then '{}'::text[] else array(` + agentThreadCTE("r.root_id") + `
			select t.id::text from thread t join comments root on root.id = r.root_id
			where t.author->>'kind' = 'session'
			  and t.` + myAgentUnreadReplyTest("t.id", agentMarkOf("root.direct_session_id")) + `
			  and (` + ReplyRead("t", "root.direct_session_id", viewer) + `) is not true
		) end`
}

// MyAgentDismissedRootSet is the person's own dismissals that stand for viewer, read once per statement as the set
// the Inbox's own two states test their roots against, and MyAgentDismissedRoot is that test.
//
// The set is read once and hashed rather than probed per root, which is the difference between
// reading the person's marks and reading one index entry for every thread they have ever
// dismissed: the probe was 66 ms of the Inbox read's 69 at 10,000 of them, and the set is one
// index-only scan of the same marks and one read of the few that leave a reply out. `not in` over a
// materialized set is what asks the planner for the hash; a correlated `not exists` leaves it free to
// loop, and with the roots estimated at one row it does.
func MyAgentDismissedRootSet(viewer string) string {
	return `
	dismissed_roots as materialized (
		select d.comment_id from ` + AgentDismissals(viewer) + ` d
	)`
}

func MyAgentDismissedRoot(root string) string {
	return root + ` in (select comment_id from dismissed_roots)`
}

// MyAgentRootAnswered passes the root of the row root where viewer may read a reply under it
// (ReplyRead), which is a root that MyAgentRowFacts has a row for. A read that cuts a page of roots
// asks it before the cut, so that a page short of its limit is the last one.
//
// Under one root, ReplyRead answers the same for every reply of one author, written by one session, in one project. So it is asked
// of one reply of each, and first of one by the agent that the conversation is with, which most roots have.
func MyAgentRootAnswered(root, viewer string) string {
	addressed := root + ".direct_session_id"
	replies := `from comments written where written.reply_to = ` + root + `.id and written.author->>'kind' = 'session'`
	if viewer == EveryRow {
		return `exists (select ` + replies + `)`
	}
	return `(exists (
			select from (select written.id, written.author ` + replies + ` and written.author->>'id' = ` + addressed + ` limit 1) own
			where ` + ReplyRead("own", addressed, viewer) + `
		) or exists (
			select from (
				select distinct on (written.author->>'id', ` + access.WritingSession("written.author") + `, written.project_key) written.id, written.author ` + replies + `
			) alike
			where ` + ReplyRead("alike", addressed, viewer) + `
		))`
}

// MyAgentRowFacts is what one root's own thread says about its row, read in one walk of it: the
// session it is in and the root's text as the subject, the newest reply the session wrote there -
// the row's reply, and the time the Inbox's order reads - and the replies the person has not
// read, how many and their ids, which a dismissal and a mark-all write by id. It is an inner
// lateral, so a root no session ever answered is no Agent row, as it was when these rows were
// read from the replies themselves.
//
// `newest` - `order by created_at desc, id desc limit 1` - and unread_reply_ids are what the
// page draws of an Agent row and what a dismissal of that row carries back
// (inboxDismissCheckAgentRoots, api/inbox/inbox_dismiss.go). That check reads them out of this same
// lateral rather than spelling the walk again, so the reply the page drew and the reply the
// check reads are one reply by construction: a second spelling that named another would refuse
// every dismissal this page's own answer asks for.
//
// A reply that viewer may not read is none of them (ReplyRead), so a root with no other is no row.
func MyAgentRowFacts(viewer string) string {
	return `
	join lateral (` + agentThreadCTE("r.root_id") + `,
		root as (
			select c.body, c.direct_session_id as session_id
			from comments c where c.id = r.root_id
		),
		mark as (
			select ` + agentMarkOf("(select session_id from root)") + ` as at
		),
		replies as (
			select t.id, t.author, t.created_at, t.body,
			       t.` + myAgentUnreadReplyTest("t.id", "(select at from mark)") + ` as unread
			from thread t where t.author->>'kind' = 'session'` + AndReplyRead("t", "(select session_id from root)", viewer) + `
		)
		select (select session_id from root) as session_id, (select body from root) as subject,
		       (select max(created_at) from replies) as replied_at,
		       (select count(*) from replies where unread)::int as unread_count,
		       coalesce((select array_agg(id::text order by created_at, id) from replies where unread),
		                '{}'::text[]) as unread_reply_ids,
		       newest.id as reply_id, newest.author as reply_author, newest.body as reply_body,
		       newest.created_at as reply_at
		from (select id, author, body, created_at from replies order by created_at desc, id desc limit 1) newest
	) agent on true`
}

// EveryRow is the viewer of a statement for a reader who sees every row. Such a statement asks no access rule.
const EveryRow = ""

// AndReplyRead is ReplyRead as one more condition of a where clause, and nothing for EveryRow.
func AndReplyRead(reply, addressed, viewer string) string {
	if viewer == EveryRow {
		return ""
	}
	return `
			  and ` + ReplyRead(reply, addressed, viewer)
}

// MyAgentRootsWithFacts is what every read over a state's roots selects from: the roots, and per
// root its own thread's facts.
func MyAgentRootsWithFacts(viewer string) string {
	return `
	from roots r` + MyAgentRowFacts(viewer)
}

// MyAgentUnreadRoots and MyAgentInboxRoots are the roots the Inbox's own two states read, one `roots`
// set per state, each carrying the root and the dismissal mark, which only the Dismissed view's rows
// have. They leave a dismissed root out before they read anything of its thread: whether a dismissal
// stands is asked once of the person's own (MyAgentDismissedRootSet), so the test is one anti-join
// rather than a walk of every thread they ever dismissed. The unread state leaves them out too, and
// may: a dismissal marks every reply in the thread read by id that the person may read then, and ends for
// each viewer who may read a reply written since (AgentDismissals), so a root whose dismissal stands holds
// nothing unread but a reply that they may not read. Of an unread root, one reply that viewer may read is
// unread (ReplyRead).
func MyAgentUnreadRoots(viewer string) string {
	return MyAgentMarks + MyAgentDismissedRootSet(viewer) + `,` + MyAgentUnreadRootSet(viewer)
}

// MyAgentUnreadRootSet and MyAgentInboxRootSet are the same sets for a statement that has the marks of
// MyAgentMarks and, once for all of its states, MyAgentDismissedRootSet.
func MyAgentUnreadRootSet(viewer string) string {
	return `
	roots as (
		select c.id as root_id, null::timestamptz as dismissed_at
		from comments c
		cross join lateral (select ` + agentMarkOf("c.direct_session_id") + ` as at) mark
		where ` + MyAgentRootFilter("c") + `
		  and not ` + MyAgentDismissedRoot("c.id") + `
		  and exists (` + agentThreadCTE("c.id") + `
			select 1 from thread t
			where t.author->>'kind' = 'session'
			  and t.` + myAgentUnreadReplyTest("t.id", "mark.at") + AndReplyRead("t", "c.direct_session_id", viewer) + `
		  )
	)`
}

// MyAgentInboxRoots is the Inbox state's set (MyAgentUnreadRoots).
func MyAgentInboxRoots(viewer string) string {
	return MyAgentMarks + MyAgentDismissedRootSet(viewer) + `,` + MyAgentInboxRootSet
}

// MyAgentInboxRootSet is the Inbox state's set for a statement of several (MyAgentUnreadRootSet).
var MyAgentInboxRootSet = `
	roots as (
		select c.id as root_id, null::timestamptz as dismissed_at
		from comments c
		where ` + MyAgentRootFilter("c") + `
		  and not ` + MyAgentDismissedRoot("c.id") + `
	)`

// MyAgentRowColumns is what a list read answers for one row. The Dismissed view needs no order of
// its own: its roots are cut in the order it answers in, and readMyReplies sorts the two kinds of
// row together whatever order each half read them in.
const MyAgentRowColumns = `
	select r.root_id::text, agent.session_id, agent.replied_at, r.dismissed_at, agent.subject,
	       agent.reply_id::text, agent.reply_author, agent.reply_body, agent.reply_at,
	       agent.unread_count, agent.unread_reply_ids`

// MyAgentRowsSelect is what a list read selects over a state's roots.
func MyAgentRowsSelect(viewer string) string {
	return MyAgentRowColumns + MyAgentRootsWithFacts(viewer)
}
