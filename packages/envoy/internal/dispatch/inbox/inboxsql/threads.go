// Package inboxsql holds the SQL fragments the Inbox's one read (package inbox) and the older reads
// of package api share: which threads are a person's and which agent conversations hold a reply for
// them. Both read through these fragments, so the two cannot drift.
package inboxsql

import (
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/checkins"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReplyIsNotOpenAskFor leaves out the thread of an open ask on an open issue that waits on login.
func ReplyIsNotOpenAskFor(thread, login string) string {
	return `not exists (
		select 1 from ` + askrows.Judged(askrows.ID, askrows.Open, askrows.IssueOpen, askrows.Person) + ` a
		where a.id = ` + thread + ` and a.open and a.issue_open and a.person = ` + login + `
	  )`
}

var myRepliesNotOpenAsk = `
	  and ` + ReplyIsNotOpenAskFor("u.thread_id", "$1")

// MyRepliesOwner is the filter every Reply read shares: the caller's rows ($1, their canonical
// login), narrowed to one issue ($2, empty for any) or one project document ($3, null for any),
// less an open ask the Inbox already lists in Waiting on you, whose row there shows its reply
// (api/inbox/inbox.go). What that leaves out is an open ask on an open issue that waits on the caller,
// which askrows.Person decides: the explicit recipient, the assignee of its issue
// when no recipient is named, and its project's default assignee while the issue holds nobody.
// The issue is reached by a left join, deliberately, and so are the ask's own document and
// their project, so an ask on a project document is tested too: it waits on its explicit
// recipient, else on that project's default, and either way it is that person's Inbox row
// and not their Reply row. An ask on another person's issue is a Reply row here the same way. A
// close withdraws its issue's open asks, so an open ask on a closed issue is one a close by an
// older release left during a roll; it stays too.
//
// The ask is excluded by a test keyed on the thread's own id rather than by two left joins over
// the row's kind and issue, so every column this filter reads of user_threads is one the state's
// own index holds and the read above it can answer from that index alone (myRepliesPage). An ask's
// thread id is the ask's own id, which is what makes the id enough to key the test on. The ask is
// open as the Inbox picks it (askrows.Open: its row's state and its node's), so the two lists leave
// out and list the same asks.
//
// It and the statements built on it are vars, not consts, because askrows.Open builds its read of
// the ask's node from graphstore.CurrentTupleRead.
var MyRepliesOwner = myRepliesOwnerRows + myRepliesNotOpenAsk

const myRepliesOwnerRows = `
	from user_threads u
	where u.login = $1
	  and ($2::text = '' or u.issue_key = $2::text)
	  and ($3::uuid is null or u.artifact_id = $3::uuid)`

// MyRepliesUnread, MyRepliesInbox and MyRepliesDismissed are the three states of that filter,
// spelled as three statements over the one base above rather than as one bound parameter. A
// parameter defeats every partial index: `case when $n then u.dismissed_at is null else u.unread
// end` leaves the planner nothing to imply any index's predicate from, and on PostgreSQL 18
// `explain (generic_plan)` of that form reads user_threads_pkey with the state as a filter, while
// each statement below reads its own index. A prepared statement reaches a generic plan after five
// executions, so the parameter would cost every Inbox read a scan of every row of the caller's.
//
// "Dismissed" is exactly `dismissed_at is not null`: user_threads_record clears the mark when
// somebody else writes again, unless the row is muted, so no read compares the two marks. A muted
// thread stays in Dismissed even while it is an open ask that waits on the caller, so that the
// caller can restore it; the mute is read from the row by its key only for such an ask, so the
// state's index still answers the other rows alone.
var (
	MyRepliesUnread    = MyRepliesOwner + ` and u.unread`
	MyRepliesInbox     = MyRepliesOwner + ` and u.replied_at is not null and u.dismissed_at is null`
	MyRepliesDismissed = myRepliesOwnerRows + ` and u.dismissed_at is not null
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
// ask's type (askrows.Type), and every thread its newest write by an agent session that is not
// deleted (agent_write), which is where a check-in's report stands. The viewer judges the
// newest agent write's sight, and param binds the credential for named documents and references.
func MyRepliesPageRestFor(param, viewer string) string {
	return `
	subjects as (
		select p.issue_key as key from page p where p.issue_key is not null
	), ` + refs.IssuePriorityTerms + `
	select p.thread_id::text, p.kind,
	       case p.kind
	         when 'ask' then ` + askrows.ItemRoute + `
	         when 'comment' then case
	           when i.key is not null then '/issues/' || i.key || '/comments/' || p.thread_id::text
	           else '/projects/' || ar.project_key || '/documents/' || ar.slug || '?comment=' || p.thread_id::text
	         end
	       end,
	       i.key, i.title, i.status::text, ar.project_key, ar.slug, ar.name,
	       coalesce(a.question, root.body, ''),
	       root.edited_at, root.deleted_at, root.deleted_by,
	       coalesce(p.last_reply_id, question_write.id)::text, coalesce(p.last_reply_id = a.id, false),
	       coalesce(rc.author, question_write.author),
	       coalesce(rc.body, question_write.question, ''),
	       rc.deleted_at, rc.deleted_by,
	       coalesce(rc.created_at, p.replied_at, a.created_at, root.created_at),
	       i.priority, ` + refs.IssuePriorityColumns + `, p.project_key, p.read_through, p.unread,
	       coalesce(counted.unread_count, 0), coalesce(root.anchor, a.anchor), p.dismissed_at,
	       p.version, coalesce(a.author, root.author), a.ask_type,
	       ` + refs.ScopeColumnByKind(`p.kind`, `p.thread_id`, param) + `,
	       ` + refs.ScopeColumnByKind(`case
	         when p.kind = 'ask' and p.last_reply_id = p.thread_id then 'ask'
	         else 'comment'
	       end`, `p.last_reply_id`, param) + `, p.muted,
	       agent_key.id::text, agent_key.kind, agent_write.author, agent_write.body, agent_write.created_at,
	       ` + refs.ScopeColumnByKind(`agent_key.kind`, `agent_key.id`, param) + `
	from page p
	-- The thread's own root and the reply the row shows, each read by its id. They are laterals
	-- with an offset-0 fence rather than joins because a join leaves the planner free to hash the
	-- whole of comments against the page: at a14's seed that is two scans of 203,080 comments, to
	-- answer 1,540 rows whose ids it already holds.
	--
	-- The root's created_at is the reply's time on a row with no replied_at, since a row's reply
	-- time is never null. Such a row is the reader's own row of a thread nobody else has written in,
	-- which the Dismissed view lists (a person may dismiss any thread they wrote in) and the
	-- Check-ins filter lists (it keeps a check-in's thread before its agent posts).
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
		select rc.author, rc.body, rc.created_at, rc.deleted_at, rc.deleted_by
		from comments rc where rc.id = p.last_reply_id
		offset 0
	) rc on true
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
		) w(created_at, author)
		where w.created_at > p.read_through
		  and not (w.author->>'kind' = 'user' and user_threads_login(w.author->>'id') = $1)
	) counted on true
	-- The newest write of a session is the greatest key of its time, kind and id, not an order by:
	-- a sort here would be one more sort in the page read, which no Reply read makes.
	left join lateral (
		select max(to_char(w.created_at at time zone 'UTC', 'YYYYMMDDHH24MISSUS') || w.kind || w.id::text) as newest
		from (
			select a.id, 'ask' as kind, a.author, a.created_at
			where p.kind = 'ask' and a.id is not null and ` + refs.VisibleKind("ask", "a.id::text", param) + `
			  and exists (select 1 from ` + askrows.Seen(viewer, askrows.ID) + ` seen where seen.id = a.id)
			union all
			select c.id, 'comment', c.author, c.created_at from comments c
			where p.kind = 'ask' and c.ask_id = p.thread_id and c.deleted_at is null
			  and ` + replyCommentSight("c", viewer, param) + `
			union all
			select c.id, 'comment', c.author, c.created_at from comments c
			where p.kind = 'comment' and (c.id = p.thread_id or c.reply_to = p.thread_id) and c.deleted_at is null
			  and ` + replyCommentSight("c", viewer, param) + `
		) w
		where w.author->>'kind' = 'session'
	) agent_newest on true
	left join lateral (
		select right(agent_newest.newest, 36)::uuid as id, substr(agent_newest.newest, 21, length(agent_newest.newest) - 56) as kind
		where agent_newest.newest is not null
	) agent_key on true
	left join lateral (
		select a.author, a.question as body, a.created_at where agent_key.kind = 'ask'
		union all
		select c.author, c.body, c.created_at from comments c where agent_key.kind = 'comment' and c.id = agent_key.id
	) agent_write on true
	left join issues i on i.key = p.issue_key
	` + refs.IssuePriorityJoin + `
	left join artifacts ar on ar.id = p.artifact_id`
}

func replyCommentSight(alias, viewer, credential string) string {
	return access.PostClause(alias, viewer) + ` and ` + refs.VisibleKind("comment", alias+`.id::text`, credential)
}

// MyCheckInRows are the caller's ($1) rows of the threads that have a check-in that is not
// removed, narrowed to one issue ($2, empty for any) or one project document ($3, null for any), each
// with the columns of user_threads that MyRepliesPageRestFor's page reads. Every state of the row is
// kept: a dismissed row stays, since only a removal takes a thread out of the Check-ins filter, and
// so does a row with no reply, since a silent agent must stay in the list. The read starts from the
// check-ins, which are few, and reads the caller's row of each by its key.
var MyCheckInRows = `
	select u.thread_id, u.kind, u.replied_at, u.dismissed_at, u.last_reply_id, u.issue_key, u.artifact_id,
	       u.read_through, u.project_key, u.unread, u.version, u.muted
	from public.check_ins ci
	join public.user_threads u on u.login = $1 and u.thread_id = ci.thread_id
	where ci.state <> 'removed'
	  and ` + store.ProjectThreadPartSQL("u") + `
	  and ($2::text = '' or u.issue_key = $2::text)
	  and ($3::uuid is null or u.artifact_id = $3::uuid)`

// A comment may use a plain or emphasized colon label, or an ATX heading.
const reportPartLabel = `(?:finished|doing|blocked(?:[[:blank:]]+[^:\r\n]+)?|from[[:blank:]]+you|tasks|task[[:blank:]]+[^:\r\n]+)`

const reportPartHeading = `(?:^|[\r\n])(?:` +
	`[[:blank:]]*` + reportPartLabel + `[[:blank:]]*:|` +
	`(?:[[:blank:]]{0,3}#{1,6}[[:blank:]]+|[[:blank:]]*)(\*\*|__|\*|_)[[:blank:]]*` + reportPartLabel +
	`[[:blank:]]*(?::[[:blank:]]*\1(?![*_])|\1(?![*_])[[:blank:]]*:)|` +
	`[[:blank:]]{0,3}#{1,6}[[:blank:]]+` + reportPartLabel +
	`(?:[[:blank:]]*:|(?:[[:blank:]]+#+)?[[:blank:]]*(?:[\r\n]|$)))`

// CheckInCandidateLimit is the capacity of each candidate class in a batch.
// Once a class reaches the limit, its unseen candidates may precede the remaining
// candidates of the other class.
const CheckInCandidateLimit = 8

func checkInCandidates(thread, viewer, credential, before string) string {
	limit := strconv.Itoa(CheckInCandidateLimit)
	return `array(
		with candidates as materialized (
			select c.id, ` + refs.StatusCommentBodySQL("c.body", "c.author", viewer) + ` as body,
			       c.created_at, c.check_in_id is not null as recorded
			from public.comments c
			where (c.id = ` + thread + ` or c.reply_to = ` + thread + `) and c.deleted_at is null
			  and c.author->>'kind' <> 'user'
			  and c.body ~* '` + reportPartHeading + `'
			  and ` + replyCommentSight("c", viewer, credential) + before + `
		)
		select jsonb_build_object('id', c.id, 'body', c.body, 'recorded', c.recorded)
		from (
			(select * from candidates where recorded order by created_at desc, id desc limit ` + limit + `)
			union all
			(select * from candidates where not recorded order by created_at desc, id desc limit ` + limit + `)
		) c
		order by c.created_at desc, c.id desc
	       )`
}

// PageCheckIns reads the standing and first report candidates of each thread's live check-in
// ($1, uuid[]). The viewer ($2) and acting credential ($3) decide sight. It keeps up to eight
// marked and eight unmarked comments with form headings, ordered by posting time and id.
// An edit can keep the mark on a plain reply, so both kinds need headings. The thread key comes last.
var PageCheckIns = `
	select ` + checkins.RowColumns + `, ` + checkins.SilentSinceSQL + `,
	       ` + checkInCandidates("ci.thread_id", "$2", "$3", "") + ` as report_candidates,
	       ci.thread_id::text as thread_key
	` + checkins.RowFrom + `
	where ci.thread_id = any($1) and ci.state <> 'removed'`

// MoreCheckInCandidates continues each thread ($1, uuid[]) before its cursor comment
// ($2, uuid[]) in the same snapshot. Viewer ($3) and acting credential ($4) match PageCheckIns.
var MoreCheckInCandidates = `
	select pending.thread_id::text,
	       ` + checkInCandidates("pending.thread_id", "$3", "$4", `
			  and (c.created_at, c.id) < (cursor.created_at, cursor.id)`) + ` as report_candidates
	from unnest($1::uuid[], $2::uuid[]) as pending(thread_id, cursor_id)
	join public.comments cursor on cursor.id = pending.cursor_id`

// ThreadVisible limits a stored thread to projects the viewer can read. Use the project of the
// thread itself for reads and for read or dismissal selectors.
func ThreadVisible(project, viewer string) string {
	return access.ProjectClause(project, viewer)
}

// SeenConversations is the relation seen_conversations: those of roots, a set of a person's direct
// posts to agents' sessions, that access.ConversationClause passes. None of them belongs to an issue
// (MyAgentRootFilter), so that clause is access.PartyClause of the conversation's parties, which this asks
// once for each set of parties: a person writes to one agent many times, and the clause reads several
// tables for each agent. roots holds every conversation that the statement asks ConversationSeen
// about: one that it lacks is answered as not seen.
func SeenConversations(roots, viewer string) string {
	return `seen_conversations as materialized (
		` + roots + `,
		held as materialized (
			select array_agg(r.root_id) as root_ids, r.parties
			from (select root_id, ` + access.ConversationPartiesSQL("root_id") + ` as parties from roots) r
			group by r.parties
		)
		select unnest(h.root_ids) as root_id from held h where ` + access.PartyClause("h.parties", viewer) + `
	)`
}

// ConversationSeen limits a person's direct posts to an agent's session to those that the
// statement's SeenConversations holds. A viewer that sees every row reads nothing of it.
func ConversationSeen(root, viewer string) string {
	return `case when ` + access.EveryRowSeen(viewer) + ` then true
			else ` + root + ` in (select c.root_id from seen_conversations c) end`
}
