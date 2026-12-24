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

var MyAgentRootsWithFacts = `
	from roots r` + MyAgentRowFacts

var (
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

const MyAgentRowColumns = `
	select r.root_id::text, agent.session_id, agent.replied_at, r.dismissed_at, agent.subject,
	       agent.reply_id::text, agent.reply_author, agent.reply_body, agent.reply_at,
	       agent.unread_count, agent.unread_reply_ids`

var MyAgentRowsSelect = MyAgentRowColumns + MyAgentRootsWithFacts
