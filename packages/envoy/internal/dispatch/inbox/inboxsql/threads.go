// Package inboxsql holds the SQL fragments the Inbox's one read (package inbox) and the older reads
// of package api share: which threads are a person's and which agent conversations hold a reply for
// them. Both read through these fragments, so the two cannot drift.
package inboxsql

import (
	"github.com/sjawhar/envoy/internal/dispatch/access"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// ReplyIsNotOpenAskFor excludes the thread of an ask already listed for its recipient.
func ReplyIsNotOpenAskFor(thread, login string) string {
	return `not exists (
		select 1 from ` + askrows.Judged(askrows.ID, askrows.Open, askrows.IssueOpen, askrows.Person) + ` a
		where a.id = ` + thread + ` and a.open and a.issue_open and a.person = ` + login + `
	  )`
}

const myRepliesOwner = `
	from user_threads u
	where u.login = $1
	  and ($2::text = '' or u.issue_key = $2::text)
	  and ($3::uuid is null or u.artifact_id = $3::uuid)`

// MyRepliesOwner excludes asks the caller already sees under Waiting on You.
var MyRepliesOwner = myRepliesOwner + ` and ` + ReplyIsNotOpenAskFor("u.thread_id", "$1")

// MyRepliesUnread, MyRepliesInbox and MyRepliesDismissed are the three states of that filter,
// spelled as three statements over the one base above rather than as one bound parameter. A
// parameter defeats every partial index: `case when $n then u.dismissed_at is null else u.unread
// end` leaves the planner nothing to imply any index's predicate from, and on PostgreSQL 18
// `explain (generic_plan)` of that form reads user_threads_pkey with the state as a filter, while
// each statement below reads its own index. A prepared statement reaches a generic plan after five
// executions, so the parameter would cost every Inbox read a scan of every row of the caller's.
//
// A Reply's dismissal mark stays present until a restore or, for an ordinary dismissal, a later reply.
var (
	MyRepliesUnread    = MyRepliesOwner + ` and u.unread`
	MyRepliesInbox     = MyRepliesOwner + ` and u.replied_at is not null and u.dismissed_at is null`
	MyRepliesDismissed = myRepliesOwner + ` and u.dismissed_at is not null
	  and (` + ReplyIsNotOpenAskFor("u.thread_id", "$1") + ` or exists (
	    select 1 from user_threads kept
	    where kept.login = $1 and kept.thread_id = u.thread_id and kept.muted
	  ))`
)

// MyRepliesPageRestFor is what every state selects over the rows the cut kept. The unread count
// reads an ask's answer as a write in its thread as the ask's node holds it (askrows.AnsweredBy,
// askrows.AnsweredAt), as every read of an answer reads it. A row carries the priority its
// issue resolves to and its source beside the issue's own (refs.IssuePriorityTerms), climbed once
// for the page from the issues of its rows (`subjects`), never once per row. The subjects keep the
// issue of every row, an issue twice where two of its threads are on the page: the terms answer
// one row per issue whatever they start from, and a distinct here is a sort the planner may put
// over the page, which no Reply read may make (replies_plan_test.go). An ask's thread carries its
// ask's type (askrows.Type). The subject and newest write resolve against documents for
// the reader whose credential param binds.
func MyRepliesPageRestFor(param string) string {
	return `
	subjects as (
		select p.issue_key as key from page p where p.issue_key is not null
	), ` + refs.IssuePriorityTerms + `,
	message_replies as (
		select p.thread_id as root_id, m.id, m.created_at, m.author
		from page p join messages m on m.in_reply_to = p.thread_id
		where p.kind = 'message'
		union all
		select r.root_id, m.id, m.created_at, m.author
		from message_replies r join messages m on m.in_reply_to = r.id
	)
	select p.thread_id::text, p.kind,
	       case p.kind
	         when 'ask' then ` + askrows.ItemRoute + `
	         when 'comment' then case
	           when i.key is not null then '/issues/' || i.key || '/comments/' || p.thread_id::text
	           else '/projects/' || ar.project_key || '/documents/' || ar.slug || '?comment=' || p.thread_id::text
	         end
	         else '/issues/' || i.key || '/messages/' || p.thread_id::text
	       end,
	       i.key, i.title, i.status::text, ar.project_key, ar.slug, ar.name,
	       coalesce(a.question, root.body, mroot.body, ''),
	       coalesce(root.edited_at, mroot.edited_at),
	       coalesce(root.deleted_at, mroot.deleted_at), coalesce(root.deleted_by, mroot.deleted_by),
	       coalesce(p.last_reply_id, question_write.id)::text, coalesce(p.last_reply_id = a.id, false),
	       coalesce(rc.author, rm.author, question_write.author),
	       coalesce(rc.body, rm.body, question_write.question, ''),
	       coalesce(rc.deleted_at, rm.deleted_at), coalesce(rc.deleted_by, rm.deleted_by),
	       coalesce(rc.created_at, rm.created_at, p.replied_at, a.created_at, root.created_at, mroot.created_at),
	       i.priority, ` + refs.IssuePriorityColumns + `, p.project_key, p.read_through, p.unread,
	       coalesce(counted.unread_count, 0), coalesce(root.anchor, a.anchor), p.dismissed_at,
	       p.version, coalesce(a.author, root.author, mroot.author), a.ask_type,
	       ` + refs.ScopeColumnByKind(`p.kind`, `p.thread_id`, param) + `,
	       ` + refs.ScopeColumnByKind(`case
	         when p.kind = 'message' then 'message'
	         when p.kind = 'ask' and p.last_reply_id = p.thread_id then 'ask'
	         else 'comment'
	       end`, `p.last_reply_id`, param) + `, p.muted
	from page p
	-- The thread's own root and the reply the row shows, each read by its id. They are laterals
	-- with an offset-0 fence rather than joins because a join leaves the planner free to hash the
	-- whole of comments and messages against the page: at a14's seed that is two scans of 203,080
	-- comments and two of 20,120 messages, 100 ms of the Inbox read's 154, to answer 1,540 rows
	-- whose ids it already holds.
	--
	-- The root's created_at is the reply's time on a row of a thread nobody else has written in,
	-- which has no reply and no replied_at: only the Dismissed view holds such a row, since a
	-- person may dismiss any thread they wrote in (PATCH /api/v2/me/marks/thread/{id} under the
	-- version GET of that mark answers), and a row's reply time is never null.
	left join lateral (
		select a.id, a.question, a.anchor, a.created_at, a.author, a.type as ask_type
		from ` + askrows.Judged(askrows.ID, askrows.Question, askrows.Anchor, askrows.CreatedAt, askrows.Author, askrows.Type) + ` a where p.kind = 'ask' and a.id = p.thread_id
		offset 0
	) a on true
	left join lateral (
		select a.id, a.author, a.question
		where p.last_reply_id is null and p.replied_at = a.created_at
	) question_write on true
	left join lateral (
		select root.body, root.anchor, root.created_at, root.edited_at, root.deleted_at, root.deleted_by, root.author
		from comments root where p.kind = 'comment' and root.id = p.thread_id
		offset 0
	) root on true
	left join lateral (
		select mroot.body, mroot.created_at, mroot.edited_at, mroot.deleted_at, mroot.deleted_by, mroot.author
		from messages mroot where p.kind = 'message' and mroot.id = p.thread_id
		offset 0
	) mroot on true
	left join lateral (
		select rc.author, rc.body, rc.created_at, rc.deleted_at, rc.deleted_by
		from comments rc where p.kind <> 'message' and rc.id = p.last_reply_id
		offset 0
	) rc on true
	left join lateral (
		select rm.author, rm.body, rm.created_at, rm.deleted_at, rm.deleted_by
		from messages rm where p.kind = 'message' and rm.id = p.last_reply_id
		offset 0
	) rm on true
	left join lateral (
		select count(*)::int as unread_count
		from (
			select a.created_at, a.author where p.kind = 'ask'
			union all
			select c.created_at, c.author from comments c
			where p.kind = 'ask' and c.ask_id = p.thread_id
			union all
			select ac.answered_at, jsonb_build_object('kind', 'user', 'id', ac.answered_by)
			from ` + askrows.Judged(askrows.ID, askrows.AnsweredAt, askrows.AnsweredBy) + ` ac
			where p.kind = 'ask' and ac.id = p.thread_id and ac.answered_by is not null
			union all
			select c.created_at, c.author from comments c
			where p.kind = 'comment' and (c.id = p.thread_id or c.reply_to = p.thread_id)
			union all
			select m.created_at, m.author from messages m
			where p.kind = 'message' and m.id = p.thread_id
			union all
			select r.created_at, r.author from message_replies r where r.root_id = p.thread_id
		) w(created_at, author)
		where w.created_at > p.read_through
		  and not (w.author->>'kind' = 'user' and user_threads_login(w.author->>'id') = $1)
	) counted on true
	left join issues i on i.key = p.issue_key
	` + refs.IssuePriorityJoin + `
	left join artifacts ar on ar.id = p.artifact_id`
}

// ThreadVisible limits a stored thread to projects the viewer can read. Use the project of the
// thread itself for reads and for read or dismissal selectors.
func ThreadVisible(project, viewer string) string {
	return access.ProjectClause(project, viewer)
}

// SeenConversations is the relation seen_conversations: those of roots, a set of a person's direct
// messages to agents' sessions, that access.MessageClause passes. None of them belongs to an issue
// (MyAgentRootFilter), so that clause is access.PartyClause of the message's parties, which this asks
// once for each set of parties: a person writes to one agent many times, and the clause reads several
// tables for each agent. roots holds every conversation that the statement asks ConversationSeen
// about: one that it lacks is answered as not seen.
func SeenConversations(roots, viewer string) string {
	return `seen_conversations as materialized (
		` + roots + `,
		held as materialized (
			select array_agg(r.root_id) as root_ids, r.parties
			from (select root_id, ` + access.MessagePartiesSQL("root_id::text") + ` as parties from roots) r
			group by r.parties
		)
		select unnest(h.root_ids) as root_id from held h where ` + access.PartyClause("h.parties", viewer) + `
	)`
}

// ConversationSeen limits a person's direct messages to an agent's session to those that the
// statement's SeenConversations holds. A viewer that sees every row reads nothing of it.
func ConversationSeen(root, viewer string) string {
	return `case when ` + access.EveryRowSeen(viewer) + ` then true
			else ` + root + ` in (select c.root_id from seen_conversations c) end`
}
