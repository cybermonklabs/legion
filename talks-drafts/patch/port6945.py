# port6945.py <packages/envoy/internal/dispatch>: resolves the merge of a join that holds #6945 into talks.
import re, sys, os
root = sys.argv[1]
def edit(path, *steps):
    p = os.path.join(root, path); s = open(p).read()
    for old, new in steps:
        n = len(old.findall(s)) if hasattr(old, 'pattern') else s.count(old)
        assert n == 1, (path, n, str(old)[:90])
        s = old.sub(lambda m: new, s) if hasattr(old, 'pattern') else s.replace(old, new)
    assert '<<<<<<<' not in s and '>>>>>>>' not in s, path
    open(p, 'w').write(s)
conflict = re.compile(r'<<<<<<< [^\n]*\n.*?>>>>>>> [^\n]*\n', re.S)

edit('api/inbox/mark_reads.go',
  (conflict, '\treturn marks, total, nil\n'),
  ('''		id: "r.comment_id", idType: "uuid", columns: "dismissed_at",
		from: `from user_agent_comment_thread_dismissed r where r.login = $1`,
''', '''		id: "r.thread_id", idType: "uuid", columns: "dismissed_at",
		from: `from user_threads r where r.login = $1 and r.agent_session_id is not null and r.dismissed_at is not null`,
'''))

edit('api/inbox/agent_states.go',
  ('''where login = $1 and reply_id = any(array(select id from reply)))`
''', '''where login = $1 and reply_id = any(array(select id from reply)))
		  and not exists (select from user_threads held where held.login = $1 and held.thread_id = reply.root_id
			and held.agent_session_id is not null and held.read_through >= reply.created_at offset 0)`
'''),
  ('select reply.direct_session_id as session_id, reply.reply_to as root_id, reply.id, reply.author from comments reply',
   'select reply.direct_session_id as session_id, reply.reply_to as root_id, reply.id, reply.author, reply.created_at from comments reply'),
  ('select page.session_id, reply.root_id, reply.id, reply.author from page', 'select page.session_id, reply.root_id, reply.id, reply.author, reply.created_at from page'),
  ('select reply.reply_to as root_id, reply.id, reply.author from comments reply', 'select reply.reply_to as root_id, reply.id, reply.author, reply.created_at from comments reply'))

edit('inbox/inboxsql/agents.go', (conflict, '''// latest of their read mark and their Clear (user_agents) and the time up to which they read the
// conversation (user_threads), and not one they have read by its id (user_agent_reply_read). The
// reads here ask that question of one root at a time, and the badge asks it of every agent at once,
// so the two can differ in what they cost and not in what they mean. UnreadReply spells it for the
// reads here and for the window.
'''))

edit('api/tests/inbox/marks_page_test.go',
  (conflict, '''		`insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at) values
			('alice', '`+laterMessage+`', 'comment', 'ses-a', '2026-01-01T00:00:00Z', '2026-01-05T00:00:00Z'),
			('alice', '`+message+`', 'comment', 'ses-aa', '2026-01-01T00:00:00Z', '2026-01-06T00:00:00Z'),
			('alice', '`+readMessage+`', 'comment', 'ses-a', '2026-01-01T00:00:00Z', null),
			('bob', '`+message+`', 'comment', 'ses-aa', '2026-01-01T00:00:00Z', now())`)
	storetest.SeedWithoutTriggers(t, database,
		`insert into comments (id, direct_session_id, author, body) values ('`+message+`', 'ses-aa', '{"kind":"user","id":"alice"}', 'Ready?')`,
		`insert into comments (direct_session_id, author, body, reply_to) values ('ses-aa', '{"kind":"session","id":"ses-aa"}', 'Yes.', '`+message+`')`)
'''),
  ('''		document, later, deleted  = ''', '''		document, later, deleted           = '''),
  ('''		ask, laterAsk, snoozedAsk = ''', '''		ask, laterAsk, snoozedAsk          = '''),
  ('''		message, laterMessage     = "0000000f-0000-4000-8000-00000000000a", "0000000f-0000-4000-8000-00000000000b"
''', '''		message, laterMessage, readMessage = "0000000f-0000-4000-8000-00000000000a", "0000000f-0000-4000-8000-00000000000b", "0000000f-0000-4000-8000-00000000000c"
'''),
  ("`insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at) select login, md5('message ' || n)::uuid, now()`+marks",
   "`insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at) select login, md5('message ' || n)::uuid, 'comment', 'agent ' || n, now(), now()`+marks"),
  ('"message": {"user_agent_comment_thread_dismissed"}', '"message": {"user_threads"}'))

edit('api/tests/inbox/agent_states_test.go',
  ("`insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at) select '`+seenReader+`', id, now() from comments where reply_to is null`",
   "`insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at)\n\t\t\tselect '`+seenReader+`', id, 'comment', direct_session_id, '2026-01-01', now() from comments where reply_to is null`"),
  ('recorder.Matching("user_agent_comment_thread_dismissed", "visible_session")', 'recorder.Matching("r.dismissed_at is not null", "visible_session")'))
print('resolved; delete api/core/unread_replies.go too')
