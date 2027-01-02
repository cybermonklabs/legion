import re
R='/legion/workspaces/cybermonklabs/legion/infra-10516.talks/packages/envoy/'
D=R+'internal/dispatch/'
C=re.compile(r'<<<<<<< HEAD\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n', re.S)
def resolve(path, picks):
    s=open(path).read(); n=[0]
    def one(m):
        pick=picks[n[0]]; n[0]+=1
        return pick(m.group(1),m.group(2)) if callable(pick) else pick
    s=C.sub(one,s)
    assert n[0]==len(picks),(path,n[0]); assert '<<<<<<<' not in s and '>>>>>>>' not in s, path
    open(path,'w').write(s)
ours=lambda a,b:a
def rep(path,a,b):
    s=open(path).read(); assert s.count(a)==1,(path,s.count(a),a); open(path,'w').write(s.replace(a,b))
resolve(D+'api/inbox/inbox_read.go',[ours])
resolve(D+'api/inbox/state.go',[ours,ours])
resolve(D+'inbox/inboxsql/agents.go',[
'''// latest of their read mark and their Clear (user_agents) and the time up to which they read the
// conversation (user_threads), and not one they have read by its id (user_agent_reply_read). The
// reads here ask that question of one root at a time rather than of every root at once. UnreadReply
// spells it for both, so the two can differ in what they cost and not in what they mean.
''',
'''// agentMarkOf is the later of the person's read mark and their Clear for one session, and null for a
// session they have neither for, also where they pinned the agent.
'''])
resolve(D+'marks/BUILD.bazel',[lambda a,b:b+a])
resolve(D+'store/table_statements.txt',[lambda a,b:a.splitlines(True)[0]+''.join(b.splitlines(True)[1:])])
resolve(R+'loadtest/lists_test.go',[lambda a,b:a+''.join(b.splitlines(True)[2:])])
T=D+'api/tests/'
resolve(T+'inbox/seen_marks_and_threads_test.go',['''	"user_threads", "user_ask_snooze", "user_document_reads", "user_issue_state", "user_agents", "user_agent_reply_read",
'''])
resolve(T+'sight/sight_conversation_replies_test.go',[lambda a,b:a.replace('"user_agent_read where"','"user_agents where"')])
resolve(T+'sight/sight_every_kind_test.go',[lambda a,b:a.splitlines(True)[0]+b.splitlines(True)[1]])
rep(T+'inbox/conversation_reads_test.go','insert into user_agent_read (login','insert into user_agents (login')
rep(D+'api/core/sightkit/own_dismiss.go','$2 is their raw actor id, and $3 is null.','$1 and $2 both hold their canonical login, and $3 is null.')
rep(D+'inbox/inboxsql/conversations.go','''// uuid[], as root_id, session_id and at. $2 is their raw actor id. It names only a conversation in which they read a later
// reply than before.''','''// uuid[], as root_id, session_id and at. $1 and $2 both hold their canonical login. It names only a conversation in which they
// read a later reply than before.''')
