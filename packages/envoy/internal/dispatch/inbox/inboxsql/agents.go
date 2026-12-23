package inboxsql

func agentThreadCTE(root string) string {
	return `
		with recursive thread as (
			select written.id, written.author, written.created_at, written.body
			from messages written where written.in_reply_to = ` + root + `
			union all
			select written.id, written.author, written.created_at, written.body
			from messages written join thread on written.in_reply_to = thread.id
		)`
}

func agentSessionOf(target string) string {
	return `substr(` + target + `, length('session:') + 1)`
}

// MyAgentMarks is every session this person has a read mark or a Clear for, which is
// unreadDirectRepliesCTE's own direct_marks: the canonical login keys the read mark and the raw
// actor id the Clear, the asymmetry that file records. It is materialized and read once per
// statement rather than per root - a person has a row here per session they have ever read or
// cleared, a handful, where the roots are every direct message they ever sent.
const MyAgentMarks = `
	with marks as materialized (
		select coalesce(marked.session_id, cleared.session_id) as session_id,
		       greatest(marked.read_through, cleared.cleared_before) as at
		from (select session_id, read_through from user_agent_read where login = $1) marked
		full join (select session_id, cleared_before from user_agent_state where login = $2) cleared
		  on cleared.session_id = marked.session_id
	),`

func agentMarkOf(session string) string {
	return `coalesce((select at from marks where marks.session_id = ` + session + `),
			  '-infinity'::timestamptz)`
}

func myAgentUnreadReplyTest(reply, mark string) string {
	return `created_at > ` + mark + `
			  and not exists (
				select 1 from user_agent_reply_read
				where user_agent_reply_read.login = $1 and user_agent_reply_read.reply_id = ` + reply + `
			  )`
}

// MyAgentRootFilter identifies a person's direct message to a session, excluding a command the
// session took as a turn: its receipt is already shown in the live conversation. row names the
// relation read by each Inbox state and its recipient snapshot.
func MyAgentRootFilter(row string) string {
	return row + `.issue_key is null and ` + row + `.in_reply_to is null
		  and ` + row + `.target like 'session:%'
		  and ` + row + `.author->>'kind' = 'user' and lower(` + row + `.author->>'id') = $1
		  and ($3::text is null or ` + row + `.target = 'session:' || $3::text)
		  and not (left(` + row + `.body, 1) in ('/', '!') and exists (
			select 1 from message_deliveries delivered
			where delivered.message_id = ` + row + `.id and delivered.accepted_as = 'user_turn'
		  ))`
}

const myAgentDismissedRootSet = `
	dismissed_roots as materialized (
		select message_id from user_agent_thread_dismissed where login = $1
	),`

func MyAgentDismissedRoot(root string) string {
	return root + ` in (select message_id from dismissed_roots)`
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
// (inboxDismissCheckAgentRoots, api/inbox_dismiss.go). That check reads them out of this same
// lateral rather than spelling the walk again, so the reply the page drew and the reply the
// check reads are one reply by construction: a second spelling that named another would refuse
// every dismissal this page's own answer asks for.
var MyAgentRowFacts = `
	join lateral (` + agentThreadCTE("r.root_id") + `,
		root as (
			select m.body, ` + agentSessionOf("m.target") + ` as session_id
			from messages m where m.id = r.root_id
		),
		mark as (
			select ` + agentMarkOf("(select session_id from root)") + ` as at
		),
		replies as (
			select t.id, t.author, t.created_at, t.body,
			       t.` + myAgentUnreadReplyTest("t.id", "(select at from mark)") + ` as unread
			from thread t where t.author->>'kind' = 'session'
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

// MyAgentRootsWithFacts is what every read over a state's roots selects from: the roots, and per
// root its own thread's facts.
var MyAgentRootsWithFacts = `
	from roots r` + MyAgentRowFacts

// The roots the Inbox's own two states read, one `roots` set per state, each carrying the root and
// the dismissal mark, which only the Dismissed view's rows have.
var (
	// The Inbox's own two states leave a dismissed root out before they read anything of its
	// thread: the mark alone says it is dismissed (MyAgentDismissedRoot), so the test is one
	// anti-join against the person's own marks rather than a walk of every thread they ever
	// dismissed. The unread state leaves them out too, and may: a dismissal marks every reply in
	// the thread read by id, and a reply written since cleared the mark in its own transaction, so
	// a root that still carries one holds nothing unread.
	MyAgentUnreadRoots = MyAgentMarks + myAgentDismissedRootSet + `
	roots as (
		select m.id as root_id, null::timestamptz as dismissed_at
		from messages m
		cross join lateral (select ` + agentMarkOf(agentSessionOf("m.target")) + ` as at) mark
		where ` + MyAgentRootFilter("m") + `
		  and not ` + MyAgentDismissedRoot("m.id") + `
		  and exists (` + agentThreadCTE("m.id") + `
			select 1 from thread t
			where t.author->>'kind' = 'session'
			  and t.` + myAgentUnreadReplyTest("t.id", "mark.at") + `
		  )
	)`
	MyAgentInboxRoots = MyAgentMarks + myAgentDismissedRootSet + `
	roots as (
		select m.id as root_id, null::timestamptz as dismissed_at
		from messages m
		where ` + MyAgentRootFilter("m") + `
		  and not ` + MyAgentDismissedRoot("m.id") + `
	)`
)

// MyAgentRowColumns is what a list read answers for one row. The Dismissed view needs no order of
// its own: its roots are cut in the order it answers in, and readMyReplies sorts the two kinds of
// row together whatever order each half read them in.
const MyAgentRowColumns = `
	select r.root_id::text, agent.session_id, agent.replied_at, r.dismissed_at, agent.subject,
	       agent.reply_id::text, agent.reply_author, agent.reply_body, agent.reply_at,
	       agent.unread_count, agent.unread_reply_ids`

// MyAgentRowsSelect is what a list read selects over a state's roots.
var MyAgentRowsSelect = MyAgentRowColumns + MyAgentRootsWithFacts
