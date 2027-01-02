# Which replies count as read after one is read by its id. A, B: the conversation's own agent and a second one; * marks the reply that the request names.
import subprocess, sys
dsn=sys.argv[1]
def q(s): return subprocess.run(['psql',dsn,'-XqAt','-v','ON_ERROR_STOP=1','-c',s],capture_output=True,text=True,check=True).stdout.strip()
for case in ('B A*','A* B','A B*','B A* B','A B A*','A* B A','B A* A'):
    q("delete from user_threads; delete from user_agent_comment_thread_dismissed; delete from user_agent_reply_read; delete from comments where reply_to is not null")
    root,login,s=q("select id||' '||login||' '||session_id from race_roots where i = 1").split()
    for n,w in enumerate(case.split()):
        who=s if w[0]=='A' else 'second'
        q(f"insert into comments (author, body, direct_session_id, reply_to, created_at) values (jsonb_build_object('kind','session','id','{who}'),'{n}{w}','{s}','{root}', now()+interval '{n} s')")
    q(f"select read_to('{login}', array['{root}'::uuid], array(select id from comments where reply_to='{root}' and body like '%*'))")
    print(case.ljust(8), q(f"select string_agg(c.body||':'||case when t.read_through>=c.created_at then 'read' else 'unread' end||case when l.reply_id is not null then '+list' else '' end,'  ' order by c.created_at) from comments c left join user_threads t on t.login='{login}' and t.thread_id='{root}' left join user_agent_reply_read l on l.login='{login}' and l.reply_id=c.id where c.reply_to='{root}'"))
