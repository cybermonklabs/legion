import sys,subprocess,re,os,json
U=sys.argv[1]
root="root.direct_session_id is not null and root.reply_to is null and root.author->>'kind' = 'user' and lower(root.author->>'id') = $1"
reply=f"""select reply.direct_session_id as session_id, reply.reply_to as root_id, reply.id, reply.author, reply.created_at from comments reply
 where reply.author->>'kind' = 'session' and reply.reply_to = any(array(select root.id from comments root where {root} and root.direct_session_id = any(array(select distinct direct_session_id from comments root where {root}))))"""
left="reply.id in (select unnest(uncovered) from user_threads where login = $1 and uncovered is not null)"
listed="reply.id not in (select reply_id from user_agent_reply_read where login = $1 and reply_id = any(array(select id from reply)))"
F={}
F['none']=f"with reply as materialized ({reply}) select session_id, root_id, id, author from reply where {listed}"
F['now']=f"with reply as materialized ({reply}) select session_id, root_id, id, author from reply where {listed} and not exists (select from user_threads held where held.login=$1 and held.thread_id=reply.root_id and held.agent_session_id is not null and (held.read_through >= reply.created_at or held.dismissed_at is not null and not {left}) offset 0)"
keep=f"(held.read_through >= reply.created_at) is not true and (held.dismissed_at is null or {left})"
F['full']=f"""with reply as materialized ({reply}), held as (select asked.root_id, mark.read_through, mark.dismissed_at from (select distinct root_id from reply) asked
 cross join lateral (select held.read_through, held.dismissed_at from user_threads held where held.login=$1 and held.thread_id=asked.root_id and held.agent_session_id is not null offset 0) mark)
 select reply.session_id, reply.root_id, reply.id, reply.author from reply full join held on held.root_id = reply.root_id where {listed} and {keep}"""
def run(sql):
    p=subprocess.run(['psql',U,'-XAtq','-v','ON_ERROR_STOP=1'],input=sql,capture_output=True,text=True)
    if p.returncode: print(p.stderr[:600]); sys.exit(1)
    return p.stdout
import statistics as st
for who in ('long','many','big','quiet'):
    for name,f in F.items():
        for mode in ('force_generic_plan',):
            pre=f"set plan_cache_mode={mode}; prepare q(text) as {f};"
            ex=f"explain (analyze, timing off, format json) execute q('{who}');"
            out=run(pre+ex*15)
            dec=json.JSONDecoder(); i=0; T=[]; last=None
            while i<len(out):
                while i<len(out) and out[i].isspace(): i+=1
                if i>=len(out): break
                v,i=dec.raw_decode(out,i); T.append(v[0]['Execution Time']); last=v[0]['Plan']
            loops=0; kinds=[]
            def walk(n,p=''):
                global loops
                if n.get('Relation Name')=='user_threads' and n.get('Alias')=='held': loops+=n['Actual Loops']
                if 'Join' in n['Node Type'] or n['Node Type']=='Nested Loop': kinds.append(n['Node Type']+' '+n.get('Join Type',''))
                if n['Node Type']=='Memoize': kinds.append(f"Memoize hits {n.get('Cache Hits')} misses {n.get('Cache Misses')}")
                if n.get('CTE Name')=='reply' : kinds.append(f"est {n['Plan Rows']} got {n['Actual Rows']}")
                for c in n.get('Plans',[]): walk(c)
            walk(last)
            print(f"{who:6}{name:8}{mode[6:13]:8} {st.median(T):8.2f} ms  rows {last['Actual Rows']} looks {loops} {min(T):.2f} {kinds[:4]}")
