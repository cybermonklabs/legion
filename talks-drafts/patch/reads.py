import sys
B='/legion/workspaces/cybermonklabs/legion/infra-10516.talks/packages/envoy/internal/dispatch/'
class F:
    def __init__(s,p): s.p=B+p; s.s=open(s.p).read()
    def rep(s,a,b,n=1):
        assert s.s.count(a)==n,(s.p,s.s.count(a),a)
        s.s=s.s.replace(a,b); return s
    def cut(s,a,b,new):
        i=s.s.index(a); j=s.s.index(b,i); s.s=s.s[:i]+new+s.s[j:]; return s
    def save(s): open(s.p,'w').write(s.s)

f=F('inbox/inboxsql/agents.go')
f.rep('''// session. Those rows come from the posts themselves, since an Agent thread has no row of its own,
// so every read starts from the roots its state names and asks each root's thread what the row
// shows:
//
//   - state=unread reads the roots holding a reply the person has not read;
//   - state=inbox reads the roots they have not dismissed;
//   - state=dismissed reads the dismissal marks themselves, in the order the view answers in, cut
//     to the page, so a page costs the page.''','''// session. Those rows come from the posts themselves, since an Agent thread has a row of user_threads
// only where the person marked it, so every read starts from the roots its state names and asks each
// root's thread what the row shows:
//
//   - state=unread reads the roots holding a reply the person has not read;
//   - state=inbox reads the roots they have not dismissed;
//   - state=dismissed reads the person's dismissed rows of user_threads, in the order the view answers
//     in, cut to the page, so a page costs the page.''')
f.rep('''// thread, every one stored against the root (comments_reply_to), the dismissal mark
// (user_agent_comment_thread_dismissed's primary key, or its login/dismissed_at index when the
// marks are what is read), the session's marks and the replies read by id.
''','''// thread, every one stored against the root (comments_reply_to), the person's marks on their
// conversations (user_threads_conversations), the session's marks and the replies read by id.
''')
f.rep('''// read: a session's own reply under a root this person wrote to that session, newer than the
// later of their read mark (user_agent_read, keyed on the canonical login $1) and their Clear
// (user_agent_state, keyed on the raw actor id $2 - the asymmetry that file records), and not one
// they have read by its id (user_agent_reply_read). The reads here ask that question of one root
// at a time rather than of every root at once, and myAgentUnreadReplyTest is the one place this
// file spells it, so the two can differ in what they cost and not in what they mean.
''','''// read: a session's own reply under a root this person wrote to that session, newer than the
// latest of their read mark (user_agent_read, keyed on the canonical login $1), their Clear
// (user_agent_state, keyed on the raw actor id $2 - the asymmetry that file records) and the time up
// to which they read the conversation (user_threads), and not one they have read by its id
// (user_agent_reply_read). The reads here ask that question of one root at a time rather than of
// every root at once. UnreadReply spells it for both, so the two can differ in what they cost and
// not in what they mean.
''')
f.cut('// agentMarkOf is the later of','// ReplyRead passes a reply','''// agentMarkOf is the later of the person's read mark and their Clear for one session, and null for a
// session they have neither for.
func agentMarkOf(session string) string {
	return `(select at from marks where marks.session_id = ` + session + `)`
}

''')
f.cut('// myAgentDismissedRootSet is the person','// MyAgentRootAnswered passes','')
f.rep('''// lateral, so a root no session ever answered is no Agent row, as it was when these rows were
// read from the replies themselves.
''','''// lateral, so a root no session ever answered is no Agent row. Each set roots gives the time up to
// which the person read the conversation as read_through, null where they did not mark it.
''')
f.rep('''			       t.` + myAgentUnreadReplyTest("t.id", "(select at from mark)") + ` as unread
''','''			       ` + UnreadReply("t", "(select at from mark)", "r.read_through") + ` as unread
''')
f.cut('// MyAgentUnreadRoots and MyAgentInboxRoots are','// MyAgentRowColumns is what','''// MyAgentUnreadRoots and MyAgentInboxRoots are the roots the Inbox's own two states read, one `roots`
// set per state, each carrying the root, the time up to which the person read it and the dismissal
// mark, which only the Dismissed view's rows have. They leave a dismissed root out before they read
// anything of its thread: the mark alone says it is dismissed, because the agent's next reply ends it,
// so the test is one join with the person's own marks (ConversationMarks) rather than a walk of every
// thread they ever dismissed. The unread state leaves them out too, and may: a dismissal marks every
// reply in the thread read that the person may read then, and a reply written since ended the
// dismissal in its own transaction, so a root that is still dismissed holds nothing unread but a reply
// that they could not read when they dismissed it. Of an unread
// root, one reply that viewer may read is unread (ReplyRead). A statement that takes nothing of a root
// but its unread replies names no viewer: they are the facts' (MyAgentRowFacts), which leave the rest out.
func MyAgentUnreadRoots(viewer string) string {
	return MyAgentMarks + ConversationMarks + `
	roots as (
		select c.id as root_id, null::timestamptz as dismissed_at, held.read_through
		from comments c
		left join conversation_marks held on held.thread_id = c.id
		cross join lateral (select ` + agentMarkOf("c.direct_session_id") + ` as at) mark
		where ` + MyAgentRootFilter("c") + `
		  and held.dismissed_at is null
		  and exists (` + agentThreadCTE("c.id") + `
			select 1 from thread t
			where t.author->>'kind' = 'session'
			  and ` + UnreadReply("t", "mark.at", "held.read_through") + AndReplyRead("t", "c.direct_session_id", viewer) + `
		  )
	)`
}

// MyAgentInboxRoots is the Inbox state's set (MyAgentUnreadRoots).
var MyAgentInboxRoots = MyAgentMarks + ConversationMarks + `
	roots as (
		select c.id as root_id, null::timestamptz as dismissed_at, held.read_through
		from comments c
		left join conversation_marks held on held.thread_id = c.id
		where ` + MyAgentRootFilter("c") + `
		  and held.dismissed_at is null
	)`

''')
f.save()

f=F('api/core/unread_replies.go')
f.rep('''	` + unread + ` as (
		select direct_thread.session_id, direct_thread.root_id,
''','''	` + strings.TrimSpace(inboxsql.ConversationMarks) + `
	` + unread + ` as (
		select direct_thread.session_id, direct_thread.root_id,
''')
f.rep('''		left join direct_marks on direct_marks.session_id = direct_thread.session_id
		where direct_thread.author->>'kind' = 'session'
		  and direct_thread.created_at > coalesce(direct_marks.at, '-infinity'::timestamptz)
		  and not exists (
			select 1 from user_agent_reply_read
			where user_agent_reply_read.login = $1 and user_agent_reply_read.reply_id = direct_thread.id
		  )
	)` + found''','''		left join direct_marks on direct_marks.session_id = direct_thread.session_id
		left join conversation_marks on conversation_marks.thread_id = direct_thread.root_id
		where direct_thread.author->>'kind' = 'session'
		  and ` + inboxsql.UnreadReply("direct_thread", "direct_marks.at", "conversation_marks.read_through") + `
	)` + found''')
f.rep('strings.TrimSpace(inboxsql.ConversationMarks)','inboxsql.ConversationMarks')
f.save()

f=F('api/conversations/direct_posts.go')
f.rep('''		left join direct_marks on direct_marks.session_id = direct_roots.session_id
		where reply.author->>'kind' = 'session'
		  and reply.created_at > coalesce(direct_marks.at, '-infinity'::timestamptz)
		  and not exists (
			select 1 from user_agent_reply_read read
			where read.login = $1 and read.reply_id = reply.id
		  )` + inboxsql.AndReplyRead''','''		left join direct_marks on direct_marks.session_id = direct_roots.session_id
		left join conversation_marks on conversation_marks.thread_id = direct_roots.root_id
		where reply.author->>'kind' = 'session'
		  and ` + inboxsql.UnreadReply("reply", "direct_marks.at", "conversation_marks.read_through") + inboxsql.AndReplyRead''')
f.rep('''	unread_roots as (
		select distinct direct_roots.root_id''','''	` + inboxsql.ConversationMarks + `
	unread_roots as (
		select distinct direct_roots.root_id''')
f.save()

f=F('api/inbox/inbox_dismiss.go')
f.rep('''		select drawn.root as root_id, drawn.newest
		from unnest($3::uuid[], $4::uuid[]) as drawn(root, newest)
	)''','''		select drawn.root as root_id, drawn.newest, held.read_through
		from unnest($3::uuid[], $4::uuid[]) as drawn(root, newest)
		left join user_threads held on held.login = $1 and held.thread_id = drawn.root and held.agent_session_id is not null
	)''')
f.save()
f=F('api/apitest/inbox_dismiss.go')
f.rep('''	roots as (select $3::uuid as root_id)
''','''	roots as (
		select named.root_id, held.read_through from (select $3::uuid as root_id) named
		left join user_threads held on held.login = $1 and held.thread_id = named.root_id and held.agent_session_id is not null
	)
''')
f.save()
f=F('api/core/sightkit/own_dismiss.go')
f.rep('''		select c.id as root_id from comments c
		where c.id = $4''','''		select c.id as root_id, held.read_through from comments c
		left join user_threads held on held.login = $1 and held.thread_id = c.id and held.agent_session_id is not null
		where c.id = $4''')
f.save()

f=F('api/inbox/replies_agent.go')
f.rep('''				from comments c where c.id = d.comment_id
''','''				from comments c where c.id = d.thread_id
''')
f.rep('''		select d.comment_id as root_id, d.dismissed_at
		from user_agent_comment_thread_dismissed d
		where d.login = $1
		  and ''','''		select d.thread_id as root_id, d.dismissed_at, d.read_through
		from user_threads d
		where d.login = $1 and d.agent_session_id is not null and d.dismissed_at is not null
		  and ''')
f.rep('''(d.dismissed_at, d.comment_id) < ''','''(d.dismissed_at, d.thread_id) < ''')
f.rep('''order by d.dismissed_at desc, d.comment_id desc''','''order by d.dismissed_at desc, d.thread_id desc''')
f.rep('myAgentRootListed("d.comment_id"','myAgentRootListed("d.thread_id"')
f.save()

f=F('api/inbox/mark_reads.go')
f.rep('''		rows: `select r.comment_id::text, r.dismissed_at from user_agent_comment_thread_dismissed r
		where r.login = $1 and ($2::text is null or r.comment_id::text = $2)`,
		seen:  `exists (select 1 from comments marked where marked.id = r.comment_id and ''','''		rows: `select r.thread_id::text, r.dismissed_at from user_threads r
		where r.login = $1 and r.agent_session_id is not null and r.dismissed_at is not null and ($2::text is null or r.thread_id::text = $2)`,
		seen:  `exists (select 1 from comments marked where marked.id = r.thread_id and ''')
f.rep('''		order: ` order by r.comment_id`,''','''		order: ` order by r.thread_id`,''')
f.save()
f=F('api/inbox/replies.go')
f.rep('''		order by d.dismissed_at, d.comment_id
''','''		order by d.dismissed_at, d.thread_id
''')
f.rep('dismissedAbove("d.dismissed_at", "d.comment_id", next)','dismissedAbove("d.dismissed_at", "d.thread_id", next)')
f.rep('''		select 1 from user_agent_comment_thread_dismissed d
		where d.login = $1 and (d.dismissed_at, d.comment_id) >= ($2::text::timestamptz, $3::uuid)
''','''		select 1 from user_threads d
		where d.login = $1 and d.agent_session_id is not null and (d.dismissed_at, d.thread_id) >= ($2::text::timestamptz, $3::uuid)
''')
f.rep('myAgentRootListed("d.comment_id", "$4")','myAgentRootListed("d.thread_id", "$4")')
f.save()
